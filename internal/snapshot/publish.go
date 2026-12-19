package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

type PublicationRequest struct {
	Store           string
	LeaseDir        string
	JournalPath     string
	Cluster         string
	ID              string
	MetadataSHA256  string
	PlanSHA256      string
	OperationKey    string
	Owner           ownership.Identity
	ObserveOwner    func(context.Context) (ownership.Identity, error)
	VerifyInventory func(context.Context, Metadata) error
	Fence           func(context.Context) error
	DryRun          bool
}

// PublishStaged verifies and publishes one isolated staging directory. It does
// not change current, delete disks, or infer ownership. Caller owns the roots.
func PublishStaged(ctx context.Context, p PublicationRequest) error {
	return publishStaged(ctx, p, nil)
}

func publishStaged(ctx context.Context, p PublicationRequest, fault func(string) error) (result error) {
	if err := validatePublicationRequest(ctx, &p); err != nil {
		return err
	}
	if err := validatePublicationIdentity(&p); err != nil {
		return err
	}
	resolved, err := filepath.EvalSymlinks(p.Store)
	if err != nil {
		return err
	}
	if resolved != filepath.Clean(p.Store) {
		return fmt.Errorf("snapshot store contains symlink")
	}
	root, err := os.OpenRoot(p.Store)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()
	for _, name := range []string{p.Cluster, filepath.Join(p.Cluster, "staging"), filepath.Join(p.Cluster, "snapshots")} {
		info, err := root.Lstat(name)
		if err != nil {
			return err
		}
		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("snapshot path is not a real directory: %s", name)
		}
	}
	stage, err := root.OpenRoot(filepath.Join(p.Cluster, "staging"))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, stage.Close()) }()
	dest, err := root.OpenRoot(filepath.Join(p.Cluster, "snapshots"))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, dest.Close()) }()
	verify := func(r *os.Root) error { return verifyStagedSnapshot(ctx, p, r) }
	inspect := func(ctx context.Context) (identity ownership.Identity, done bool, data json.RawMessage, result error) {
		return inspectPublication(p, stage, dest, verify, ctx)
	}
	if p.DryRun {
		_, _, _, err = inspect(ctx)
		return err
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
		return err
	}
	defer release()
	owner, err := p.ObserveOwner(ctx)
	if err != nil {
		return err
	}
	if err := p.Owner.Match(owner); err != nil {
		return err
	}
	if err := p.Fence(ctx); err != nil {
		return err
	}
	records, dirty, err := (ownership.Store{Path: p.JournalPath}).Read()
	if err != nil {
		return err
	}
	if dirty {
		return fmt.Errorf("publication journal is dirty")
	}
	known := false
	for i := range records {
		record := &records[i]
		if record.Key == p.OperationKey {
			known = true
		}
	}
	if !known {
		if _, err = dest.Lstat(p.ID); err == nil {
			return fmt.Errorf("published snapshot already exists without matching intent")
		} else if !os.IsNotExist(err) {
			return err
		}
	}
	effect := makePublicationEffect(&p, fault, stage, dest, inspect)
	done, err := effect.Step(ctx)
	if err != nil {
		return err
	}
	if !done {
		done, err = effect.Step(ctx)
		if err != nil {
			return err
		}
	}
	if !done {
		return fmt.Errorf("publication not verified")
	}
	return nil
}

func makePublicationEffect(
	p *PublicationRequest,
	fault func(string) error,
	stage, dest *os.Root,
	inspect func(ctx context.Context) (identity ownership.Identity, done bool, data json.RawMessage, result error),
) reconcile.OwnedEffect {
	before, _ := json.Marshal(struct {
		Staging          string `json:"staging"`
		CurrentUntouched bool   `json:"current_untouched"`
	}{p.ID, true})
	conditions, _ := json.Marshal(struct {
		Metadata string             `json:"metadata_sha256"`
		Plan     string             `json:"plan_sha256"`
		Owner    ownership.Identity `json:"owner"`
	}{p.MetadataSHA256, p.PlanSHA256, p.Owner})
	effect := reconcile.OwnedEffect{
		Journal: ownership.Store{Path: p.JournalPath},
		Record: ownership.Record{
			Key:           p.OperationKey,
			Action:        "snapshot-publish",
			Owner:         p.Owner,
			Before:        before,
			Preconditions: conditions,
		},
		Inspect: inspect,
		Apply: func(ctx context.Context, _ string) (data json.RawMessage, result error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if fault != nil {
				if err := fault("intent"); err != nil {
					return nil, err
				}
			}
			candidate, err := stage.OpenRoot(p.ID)
			if err != nil {
				return nil, err
			}
			if err = syncSnapshot(candidate); err != nil {
				return nil, errors.Join(err, candidate.Close())
			}
			if err := candidate.Close(); err != nil {
				return nil, err
			}
			sf, err := stage.Open(".")
			if err != nil {
				return nil, err
			}
			defer func() { result = errors.Join(result, sf.Close()) }()
			df, err := dest.Open(".")
			if err != nil {
				return nil, err
			}
			defer func() { result = errors.Join(result, df.Close()) }()
			return publishStagedDirectory(p, fault, sf, df)
		},
	}
	return effect
}

func publishStagedDirectory(p *PublicationRequest, fault func(string) error, sf, df *os.File) (json.RawMessage, error) {
	if err := unix.Renameat2(int(sf.Fd()), p.ID, int(df.Fd()), p.ID, unix.RENAME_NOREPLACE); err != nil {
		return nil, err
	}
	if fault != nil {
		if err := fault("renamed"); err != nil {
			return nil, err
		}
	}
	if err := sf.Sync(); err != nil {
		return nil, err
	}
	if err := df.Sync(); err != nil {
		return nil, err
	}
	if fault != nil {
		if err := fault("synced"); err != nil {
			return nil, err
		}
	}
	return json.RawMessage(`{"renamed":true}`), nil
}

func validatePublicationRequest(ctx context.Context, p *PublicationRequest) error {
	if _, ok := ctx.Deadline(); !ok {
		return fmt.Errorf("publication requires deadline")
	}
	if !filepath.IsAbs(p.Store) || !filepath.IsAbs(p.LeaseDir) || !filepath.IsAbs(p.JournalPath) || p.OperationKey == "" ||
		p.ObserveOwner == nil ||
		p.VerifyInventory == nil ||
		p.Fence == nil {
		return fmt.Errorf("missing publication inputs")
	}
	return nil
}

func validatePublicationIdentity(p *PublicationRequest) error {
	if p.Cluster == "" || filepath.Base(p.Cluster) != p.Cluster || p.Cluster == ".." || p.Cluster == "." {
		return fmt.Errorf("invalid cluster")
	}
	if _, err := time.Parse("2006-01-02T15-04-05Z", p.ID); err != nil {
		return fmt.Errorf("invalid snapshot id")
	}
	for _, digest := range []string{p.MetadataSHA256, p.PlanSHA256} {
		b, err := hex.DecodeString(digest)
		if err != nil || len(b) != 32 {
			return fmt.Errorf("invalid publication digest")
		}
	}
	return nil
}

func inspectPublication(
	p PublicationRequest,
	stage, dest *os.Root,
	verify func(r *os.Root) error,
	ctx context.Context,
) (identity ownership.Identity, done bool, data json.RawMessage, result error) {
	owner, err := p.ObserveOwner(ctx)
	if err != nil {
		return owner, false, nil, err
	}
	if err := p.Owner.Match(owner); err != nil {
		return owner, false, nil, err
	}
	if info, e := dest.Lstat(p.ID); e == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return owner, false, nil, fmt.Errorf("published path is not a real directory")
	} else if e != nil && !os.IsNotExist(e) {
		return owner, false, nil, e
	}
	if info, e := stage.Lstat(p.ID); e == nil && (!info.IsDir() || info.Mode()&os.ModeSymlink != 0) {
		return owner, false, nil, fmt.Errorf("staging path is not a real directory")
	} else if e != nil && !os.IsNotExist(e) {
		return owner, false, nil, e
	}
	published, err := dest.OpenRoot(p.ID)
	if err == nil {
		defer func() { result = errors.Join(result, published.Close()) }()
		if err := verify(published); err != nil {
			return owner, false, nil, err
		}
		if candidate, e := stage.OpenRoot(p.ID); e == nil {
			return owner, false, nil, errors.Join(fmt.Errorf("ambiguous staging and published paths"), candidate.Close())
		} else if !os.IsNotExist(e) {
			return owner, false, nil, e
		}
		if err := syncPublicationDirectories(p.DryRun, stage, dest); err != nil {
			return owner, false, nil, err
		}
		return owner, true, json.RawMessage(`{"published":true}`), nil
	}
	if !os.IsNotExist(err) {
		return owner, false, nil, err
	}
	candidate, err := stage.OpenRoot(p.ID)
	if err != nil {
		return owner, false, nil, err
	}
	defer func() { result = errors.Join(result, candidate.Close()) }()
	if err := verify(candidate); err != nil {
		return owner, false, nil, err
	}
	return owner, false, json.RawMessage(`{"staged":true}`), nil
}

func syncPublicationDirectories(dryRun bool, stage, dest *os.Root) error {
	if !dryRun {
		a, e := stage.Open(".")
		if e != nil {
			return e
		}
		e = errors.Join(a.Sync(), a.Close())
		if e != nil {
			return e
		}
		b, e := dest.Open(".")
		if e != nil {
			return e
		}
		e = errors.Join(b.Sync(), b.Close())
		if e != nil {
			return e
		}
	}
	return nil
}

func verifyStagedSnapshot(ctx context.Context, p PublicationRequest, r *os.Root) error {
	f, err := r.OpenFile("metadata.json", os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	stat, err := f.Stat()
	if err != nil {
		return errors.Join(err, f.Close())
	}
	if !stat.Mode().IsRegular() {
		return errors.Join(fmt.Errorf("metadata is not a regular file"), f.Close())
	}
	b, err := io.ReadAll(io.LimitReader(f, (4<<20)+1))
	err = errors.Join(err, f.Close())
	if err != nil {
		return err
	}
	jfile, jfileErr := verifyStagedMetadata(ctx, &p, r, b)
	if jfileErr != nil {
		return jfileErr
	}
	return verifyStagedJournal(p, jfile)
}

func verifyStagedMetadata(ctx context.Context, p *PublicationRequest, r *os.Root, b []byte) (*os.File, error) {
	if len(b) > 4<<20 {
		return nil, fmt.Errorf("snapshot metadata exceeds limit")
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) != p.MetadataSHA256 {
		return nil, fmt.Errorf("metadata digest mismatch")
	}
	var m Metadata
	if err := validateStagedMetadata(p, b, &m); err != nil {
		return nil, err
	}
	if err := validateNested(m); err != nil {
		return nil, err
	}
	if err := p.VerifyInventory(ctx, m); err != nil {
		return nil, fmt.Errorf("snapshot inventory: %w", err)
	}
	if err := verifyRoot(r, m); err != nil {
		return nil, err
	}
	if err := checkPublishedFiles(r, m); err != nil {
		return nil, err
	}
	jfile, err := r.OpenFile(m.Paths.Journal, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	return jfile, nil
}

func validateStagedMetadata(p *PublicationRequest, b []byte, m *Metadata) error {
	if err := decode(b, m); err != nil {
		return err
	}
	if m.SchemaVersion != 2 || m.ID != p.ID || m.Cluster != p.Cluster || m.Status != statusComplete {
		return fmt.Errorf("snapshot identity or status mismatch")
	}
	return nil
}

func verifyStagedJournal(p PublicationRequest, jfile *os.File) error {
	jb, err := io.ReadAll(io.LimitReader(jfile, (4<<20)+1))
	err = errors.Join(err, jfile.Close())
	if err != nil {
		return err
	}
	if len(jb) > 4<<20 {
		return fmt.Errorf("snapshot journal exceeds limit")
	}
	var j Journal
	if err := decode(jb, &j); err != nil {
		return err
	}
	if j.SchemaVersion != 1 || j.Cluster != p.Cluster || j.Snapshot != p.ID || j.Phase != statusComplete {
		return fmt.Errorf("snapshot journal incomplete")
	}
	return nil
}

func checkPublishedFiles(root *os.Root, m Metadata) error {
	known := map[string]bool{"metadata.json": true}
	dirs := map[string]bool{".": true}
	for _, f := range m.Files {
		known[f.Name] = true
		for d := path.Dir(f.Name); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	return fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if !dirs[p] {
				return fmt.Errorf("unrecorded snapshot directory %s", p)
			}
			return nil
		}
		if !d.Type().IsRegular() || !known[p] {
			return fmt.Errorf("unrecorded or non-regular snapshot file %s", p)
		}
		return nil
	})
}

func syncSnapshot(root *os.Root) error {
	var dirs []string
	err := fs.WalkDir(root.FS(), ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			dirs = append(dirs, p)
			return nil
		}
		if !d.Type().IsRegular() {
			return fmt.Errorf("non-regular snapshot file")
		}
		f, err := root.Open(p)
		if err != nil {
			return err
		}
		err = f.Sync()
		closeErr := f.Close()
		if err != nil {
			return err
		}
		return closeErr
	})
	if err != nil {
		return err
	}
	sort.Slice(dirs, func(i, j int) bool { return len(dirs[i]) > len(dirs[j]) })
	for _, d := range dirs {
		if err := syncDirectory(root, d); err != nil {
			return err
		}
	}
	return nil
}

func syncDirectory(root *os.Root, d string) error {
	f, err := root.Open(d)
	if err != nil {
		return err
	}
	err = f.Sync()
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return nil
}
