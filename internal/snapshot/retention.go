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
	return runRetention(ctx, p, nil)
}

// PruneRetention moves each verified candidate out of the published tree
// before removing its contents. Current snapshots and backing dependencies
// are reconsidered under the same lease used for publication.
func PruneRetention(ctx context.Context, p RetentionRequest) ([]string, error) {
	return runRetention(ctx, p, pruneRetentionAtRoot)
}

type retentionEffect func(context.Context, RetentionRequest, *os.Root, []string) ([]string, error)

func runRetention(ctx context.Context, p RetentionRequest, apply retentionEffect) (planned []string, result error) {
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

	return planRetentionAtRoot(ctx, p, root, apply)
}

func planRetentionAtRoot(
	ctx context.Context,
	p RetentionRequest,
	root *os.Root,
	apply retentionEffect,
) (planned []string, result error) {
	if err := validateRetentionDirectories(p, root); err != nil {
		return nil, err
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

	if err := verifyRetentionOwnerAndFence(ctx, p); err != nil {
		return nil, err
	}

	pinned, err := observeRetentionPinned(ctx, p)
	if err != nil {
		return nil, err
	}

	current, err := readRetentionCurrent(root, p.Cluster)
	if err != nil {
		return nil, err
	}

	dir, err := root.OpenRoot(filepath.Join(p.Cluster, "snapshots"))
	if err != nil {
		return nil, err
	}

	defer func() { result = errors.Join(result, dir.Close()) }()

	snapshots, err := scanRetentionSnapshots(p, dir, pinned, current)
	if err != nil {
		return nil, err
	}

	planned, err = validateRetentionReferences(p, pinned, current, snapshots)
	if err != nil || apply == nil {
		return planned, err
	}

	return apply(ctx, p, root, planned)
}

func pruneRetentionAtRoot(
	ctx context.Context, p RetentionRequest, root *os.Root, planned []string,
) ([]string, error) {
	pruned := make([]string, 0, len(planned))
	for _, id := range planned {
		if err := verifyRetentionOwnerAndFence(ctx, p); err != nil {
			return pruned, err
		}

		if err := removeRetentionSnapshot(root, p.Cluster, id); err != nil {
			return pruned, err
		}

		pruned = append(pruned, id)
	}

	return pruned, nil
}

func removeRetentionSnapshot(root *os.Root, cluster, id string) (result error) {
	published := filepath.Join(cluster, "snapshots")

	work := filepath.Join(cluster, ".prune-"+id)
	if err := root.Mkdir(work, 0o700); err != nil {
		return err
	}

	source := filepath.Join(published, id)

	moved := filepath.Join(work, id)
	if err := root.Rename(source, moved); err != nil {
		return errors.Join(err, root.Remove(work))
	}

	if err := syncRetentionDir(root, published); err != nil {
		return err
	}

	if err := syncRetentionDir(root, work); err != nil {
		return err
	}

	if err := syncRetentionDir(root, cluster); err != nil {
		return err
	}

	if err := root.RemoveAll(work); err != nil {
		return err
	}

	return syncRetentionDir(root, cluster)
}

func syncRetentionDir(root *os.Root, path string) (result error) {
	dir, err := root.Open(path)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, dir.Close()) }()

	return dir.Sync()
}

func validateRetentionDirectories(p RetentionRequest, root *os.Root) error {
	for _, n := range []string{p.Cluster, filepath.Join(p.Cluster, "snapshots")} {
		st, err := root.Lstat(n)
		if err != nil {
			return err
		}

		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("invalid snapshot directory")
		}
	}

	return nil
}

func verifyRetentionOwnerAndFence(ctx context.Context, p RetentionRequest) error {
	actual, err := p.ObserveOwner(ctx)
	if err != nil {
		return err
	}

	if err := p.Owner.Match(actual); err != nil {
		return err
	}

	return p.Fence(ctx)
}

func observeRetentionPinned(ctx context.Context, p RetentionRequest) (map[string]bool, error) {
	pins, err := p.ObservePinned(ctx)
	if err != nil {
		return nil, err
	}

	pinned := map[string]bool{}
	for _, id := range pins {
		pinned[id] = true
	}

	return pinned, nil
}

func readRetentionCurrent(root *os.Root, cluster string) (string, error) {
	name := filepath.Join(cluster, "current")

	st, err := root.Lstat(name)
	if os.IsNotExist(err) {
		return "", nil
	}

	if err != nil {
		return "", err
	}

	if st.Mode()&os.ModeSymlink == 0 {
		return "", fmt.Errorf("current is not a symlink")
	}

	target, err := root.Readlink(name)
	if err != nil {
		return "", err
	}

	if err := validCurrentTarget(target); err != nil {
		return "", err
	}

	return filepath.Base(target), nil
}

func scanRetentionSnapshots(
	p RetentionRequest,
	dir *os.Root,
	pinned map[string]bool,
	current string,
) ([]lab.Snapshot, error) {
	entries, err := readRetentionEntries(dir)
	if err != nil {
		return nil, err
	}

	var snapshots []lab.Snapshot

	for _, entry := range entries {
		id := entry.Name()

		item, err := readRetentionSnapshot(p, dir, id, pinned, current)
		if err != nil {
			return nil, err
		}

		snapshots = append(snapshots, item)

		delete(pinned, id)
	}

	return snapshots, nil
}

func readRetentionEntries(dir *os.Root) ([]os.DirEntry, error) {
	f, err := dir.Open(".")
	if err != nil {
		return nil, err
	}

	entries, err := f.ReadDir(-1)

	err = errors.Join(err, f.Close())
	if err != nil {
		return nil, err
	}

	return entries, nil
}

func readRetentionSnapshot(
	p RetentionRequest,
	dir *os.Root,
	id string,
	pinned map[string]bool,
	current string,
) (lab.Snapshot, error) {
	if _, err := time.Parse("2006-01-02T15-04-05Z", id); err != nil {
		return lab.Snapshot{}, fmt.Errorf("unknown snapshot entry %s", id)
	}

	st, err := dir.Lstat(id)
	if err != nil {
		return lab.Snapshot{}, err
	}

	if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
		return lab.Snapshot{}, fmt.Errorf("snapshot is not a real directory")
	}

	snap, err := dir.OpenRoot(id)
	if err != nil {
		return lab.Snapshot{}, err
	}

	metadata, err := readRetentionSnapshotMetadata(p, snap, id)
	if err != nil {
		return lab.Snapshot{}, err
	}

	if _, err := readRetentionSnapshotJournal(p, snap, id, metadata); err != nil {
		return lab.Snapshot{}, err
	}

	return readSnapshotDependencies(pinned, current, id, snap, &metadata)
}

func readRetentionSnapshotMetadata(p RetentionRequest, snap *os.Root, id string) (Metadata, error) {
	raw, err := readRetentionMetadataDocument(snap)
	if err != nil {
		return Metadata{}, err
	}

	var metadata Metadata
	if err = decode(raw, &metadata); err != nil {
		return Metadata{}, errors.Join(err, snap.Close())
	}

	if !validRetentionMetadata(p, id, metadata) {
		return Metadata{}, errors.Join(fmt.Errorf("snapshot identity or status mismatch"), snap.Close())
	}

	if err = ValidateMetadata(metadata); err != nil {
		return Metadata{}, errors.Join(err, snap.Close())
	}

	if err = validateNested(metadata); err != nil {
		return Metadata{}, errors.Join(err, snap.Close())
	}

	if err = verifyRoot(snap, metadata); err != nil {
		return Metadata{}, errors.Join(err, snap.Close())
	}

	if err = checkPublishedFiles(snap, metadata); err != nil {
		return Metadata{}, errors.Join(err, snap.Close())
	}

	return metadata, nil
}

func readRetentionMetadataDocument(snap *os.Root) ([]byte, error) {
	file, err := snap.OpenFile("metadata.json", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, errors.Join(err, snap.Close())
	}

	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, errors.Join(fmt.Errorf("invalid metadata file"), err, file.Close(), snap.Close())
	}

	raw, err := io.ReadAll(io.LimitReader(file, (4<<20)+1))

	err = errors.Join(err, file.Close())
	if err != nil || len(raw) > 4<<20 {
		return nil, errors.Join(fmt.Errorf("invalid metadata size"), err, snap.Close())
	}

	return raw, nil
}

func validRetentionMetadata(p RetentionRequest, id string, metadata Metadata) bool {
	return metadata.SchemaVersion == 2 && metadata.ID == id && metadata.Cluster == p.Cluster &&
		metadata.Status == statusComplete
}

func readRetentionSnapshotJournal(
	p RetentionRequest,
	snap *os.Root,
	id string,
	metadata Metadata,
) (Journal, error) {
	journalFile, err := snap.OpenFile(
		metadata.Paths.Journal,
		os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK,
		0,
	)
	if err != nil {
		return Journal{}, errors.Join(err, snap.Close())
	}

	journalData, err := io.ReadAll(io.LimitReader(journalFile, (4<<20)+1))

	err = errors.Join(err, journalFile.Close())
	if err != nil || len(journalData) > 4<<20 {
		return Journal{}, errors.Join(fmt.Errorf("invalid snapshot journal"), err, snap.Close())
	}

	var journal Journal
	if err = decode(journalData, &journal); err != nil || !validRetentionJournal(p, id, journal) {
		return Journal{}, errors.Join(fmt.Errorf("snapshot journal incomplete"), err, snap.Close())
	}

	return journal, nil
}

func validRetentionJournal(p RetentionRequest, id string, journal Journal) bool {
	return journal.SchemaVersion == 1 && journal.Snapshot == id && journal.Cluster == p.Cluster &&
		journal.Phase == statusComplete && journal.LastCompleted == "completed"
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
