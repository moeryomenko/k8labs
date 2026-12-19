package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/lab"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

// RetentionRequest requires a fenced, complete inventory of every disk that
// can reference this store. ObservePinned must fail on an incomplete or stale
// inventory and return all snapshot IDs referenced by backing chains.
type RetentionRequest struct {
	Store, LeaseDir, Cluster string
	Keep                     int
	Owner                    ownership.Identity
	ObserveOwner             func(context.Context) (ownership.Identity, error)
	Fence                    func(context.Context) error
	ObservePinned            func(context.Context) ([]string, error)
}

// PlanRetention inspects a fenced isolated store and returns candidates only;
// it never deletes or changes current. No live source is wired to this API.
func PlanRetention(ctx context.Context, p RetentionRequest) (planned []string, result error) {
	if err := validateRetentionScope(ctx, p); err != nil {
		return nil, err
	}
	resolved, err := filepath.EvalSymlinks(p.Store)
	if err != nil {
		return nil, err
	}
	if resolved != filepath.Clean(p.Store) {
		return nil, fmt.Errorf("snapshot store contains symlink")
	}
	root, err := os.OpenRoot(p.Store)
	if err != nil {
		return nil, err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	for _, n := range []string{p.Cluster, filepath.Join(p.Cluster, "snapshots")} {
		st, e := root.Lstat(n)
		if e != nil {
			return nil, e
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("invalid snapshot directory")
		}
	}
	release, err := ownership.Acquire(
		ctx,
		p.LeaseDir,
		[]ownership.Scope{
			{Level: ownership.Host, Name: p.Owner.Installation},
			{Level: ownership.Cluster, Name: p.Owner.ClusterUID},
		},
	)
	if err != nil {
		return nil, err
	}
	defer release()
	actual, err := p.ObserveOwner(ctx)
	if err != nil {
		return nil, err
	}
	if err := p.Owner.Match(actual); err != nil {
		return nil, err
	}
	if err := p.Fence(ctx); err != nil {
		return nil, err
	}
	pins, err := p.ObservePinned(ctx)
	if err != nil {
		return nil, err
	}
	pinned := map[string]bool{}
	for _, id := range pins {
		pinned[id] = true
	}
	current := ""
	name := filepath.Join(p.Cluster, "current")
	if st, e := root.Lstat(name); e == nil {
		if st.Mode()&os.ModeSymlink == 0 {
			return nil, fmt.Errorf("current is not a symlink")
		}
		target, e := root.Readlink(name)
		if e != nil {
			return nil, e
		}
		if e := validCurrentTarget(target); e != nil {
			return nil, e
		}
		current = filepath.Base(target)
	} else if !os.IsNotExist(e) {
		return nil, e
	}
	dir, err := root.OpenRoot(filepath.Join(p.Cluster, "snapshots"))
	if err != nil {
		return nil, err
	}
	defer func() { result = errors.Join(result, dir.Close()) }()
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}
	entries, err := f.ReadDir(-1)
	err = errors.Join(err, f.Close())
	if err != nil {
		return nil, err
	}
	var snapshots []lab.Snapshot
	for _, entry := range entries {
		id := entry.Name()
		if _, e := time.Parse("2006-01-02T15-04-05Z", id); e != nil {
			return nil, fmt.Errorf("unknown snapshot entry %s", id)
		}
		st, e := dir.Lstat(id)
		if e != nil {
			return nil, e
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("snapshot is not a real directory")
		}
		snap, e := dir.OpenRoot(id)
		if e != nil {
			return nil, e
		}
		file, e := snap.OpenFile("metadata.json", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if e != nil {
			return nil, errors.Join(e, snap.Close())
		}
		info, e := file.Stat()
		if e != nil || !info.Mode().IsRegular() {
			return nil, errors.Join(fmt.Errorf("invalid metadata file"), e, file.Close(), snap.Close())
		}
		raw, e := io.ReadAll(io.LimitReader(file, (4<<20)+1))
		e = errors.Join(e, file.Close())
		if e != nil || len(raw) > 4<<20 {
			return nil, errors.Join(fmt.Errorf("invalid metadata size"), e, snap.Close())
		}
		var metadata Metadata
		if e = decode(raw, &metadata); e != nil {
			return nil, errors.Join(e, snap.Close())
		}
		if metadata.SchemaVersion != 2 || metadata.ID != id || metadata.Cluster != p.Cluster ||
			metadata.Status != statusComplete {
			return nil, errors.Join(fmt.Errorf("snapshot identity or status mismatch"), snap.Close())
		}
		if e = validateNested(metadata); e != nil {
			return nil, errors.Join(e, snap.Close())
		}
		if e = verifyRoot(snap, metadata); e != nil {
			return nil, errors.Join(e, snap.Close())
		}
		if e = checkPublishedFiles(snap, metadata); e != nil {
			return nil, errors.Join(e, snap.Close())
		}
		journalFile, e := snap.OpenFile(metadata.Paths.Journal, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
		if e != nil {
			return nil, errors.Join(e, snap.Close())
		}
		journalData, e := io.ReadAll(io.LimitReader(journalFile, (4<<20)+1))
		e = errors.Join(e, journalFile.Close())
		if e != nil || len(journalData) > 4<<20 {
			return nil, errors.Join(fmt.Errorf("invalid snapshot journal"), e, snap.Close())
		}
		var journal Journal
		if e = decode(journalData, &journal); e != nil || journal.SchemaVersion != 1 || journal.Snapshot != id ||
			journal.Cluster != p.Cluster ||
			journal.Phase != statusComplete {
			return nil, errors.Join(fmt.Errorf("snapshot journal incomplete"), e, snap.Close())
		}
		item, itemErr := readSnapshotDependencies(pinned, current, id, snap, &metadata)
		if itemErr != nil {
			return nil, itemErr
		}
		snapshots = append(snapshots, item)
		delete(pinned, id)
	}
	return validateRetentionReferences(p, pinned, current, snapshots)
}

func validateRetentionScope(ctx context.Context, p RetentionRequest) error {
	if err := validateRetentionRequest(ctx, p); err != nil {
		return err
	}
	if p.Cluster == "" || p.Cluster == "." || p.Cluster == ".." || filepath.Base(p.Cluster) != p.Cluster {
		return fmt.Errorf("invalid cluster")
	}
	return nil
}

func readSnapshotDependencies(
	pinned map[string]bool,
	current, id string,
	snap *os.Root,
	metadata *Metadata,
) (lab.Snapshot, error) {
	if e := snap.Close(); e != nil {
		return lab.Snapshot{}, e
	}
	var dependencies []struct {
		Machine  string `json:"machine"`
		Overlay  string `json:"overlay"`
		Snapshot string `json:"snapshot"`
	}
	if len(metadata.Dependencies) > 0 && string(metadata.Dependencies) != "null" {
		if e := decode(metadata.Dependencies, &dependencies); e != nil {
			return lab.Snapshot{}, e
		}
	}
	item := lab.Snapshot{ID: id, Complete: true, Current: id == current, Pinned: pinned[id]}
	for _, d := range dependencies {
		if d.Machine == "" || d.Overlay == "" || d.Snapshot == "" {
			return lab.Snapshot{}, fmt.Errorf("invalid snapshot dependency")
		}
		item.Dependencies = append(item.Dependencies, d.Snapshot)
	}
	return item, nil
}

func validateRetentionReferences(
	p RetentionRequest,
	pinned map[string]bool,
	current string,
	snapshots []lab.Snapshot,
) ([]string, error) {
	if len(pinned) != 0 {
		return nil, fmt.Errorf("inventory references unknown snapshot")
	}
	if current != "" {
		found := false
		for _, s := range snapshots {
			found = found || s.Current
		}
		if !found {
			return nil, fmt.Errorf("current references unknown snapshot")
		}
	}
	return lab.Retain(snapshots, p.Keep, true)
}

func validateRetentionRequest(ctx context.Context, p RetentionRequest) error {
	if _, ok := ctx.Deadline(); !ok {
		return fmt.Errorf("retention requires deadline")
	}
	if !filepath.IsAbs(p.Store) || !filepath.IsAbs(p.LeaseDir) || p.Keep < 1 || p.ObserveOwner == nil || p.Fence == nil ||
		p.ObservePinned == nil {
		return fmt.Errorf("missing retention inputs")
	}
	return nil
}
