package snapshot

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

// CurrentRequest supplies a verified owner and a fresh authoritative inventory.
// This adapter is not wired to live storage; the caller must hold exclusive
// control of the store and ensure the fence stops all writers.
type CurrentRequest struct {
	Store, LeaseDir, JournalPath, Cluster, ID, OperationKey, PlanSHA256 string
	Owner                                                               ownership.Identity
	ObserveOwner                                                        func(context.Context) (ownership.Identity, error)
	Fence                                                               func(context.Context) error
	VerifyInventory                                                     func(context.Context, string) error
}

// SwitchCurrent journals and verifies an atomic current-link update. It must
// only be called with an authoritative isolated-store adapter.
func SwitchCurrent(ctx context.Context, p CurrentRequest) error {
	return switchCurrent(ctx, p, syncCurrentDirectory)
}

func switchCurrent(ctx context.Context, p CurrentRequest, syncDirectory func(*os.Root, string) error) (result error) {
	if err := validateCurrentScope(ctx, &p); err != nil {
		return err
	}

	if err := validateCurrentPlanDigest(&p); err != nil {
		return err
	}

	root, err := openCurrentRoot(p)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, root.Close()) }()

	return switchCurrentWithRoot(ctx, &p, root, syncDirectory)
}

func validateCurrentPlanDigest(p *CurrentRequest) error {
	digest, err := hex.DecodeString(p.PlanSHA256)
	if err != nil || len(digest) != 32 {
		return fmt.Errorf("invalid plan digest")
	}

	return nil
}

func openCurrentRoot(p CurrentRequest) (*os.Root, error) {
	resolved, err := filepath.EvalSymlinks(p.Store)
	if err != nil {
		return nil, err
	}

	if resolved != filepath.Clean(p.Store) {
		return nil, fmt.Errorf("snapshot store contains symlink")
	}

	return os.OpenRoot(p.Store)
}

func validateCurrentDirectories(root *os.Root, p *CurrentRequest) error {
	for _, n := range []string{p.Cluster, filepath.Join(p.Cluster, "snapshots"), filepath.Join(p.Cluster, "snapshots", p.ID)} {
		st, err := root.Lstat(n)
		if err != nil {
			return err
		}

		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("snapshot path is not a real directory: %s", n)
		}
	}

	return nil
}

func verifyCurrentOwnerAndFence(ctx context.Context, p *CurrentRequest) error {
	actual, err := p.ObserveOwner(ctx)
	if err != nil {
		return err
	}

	if err := p.Owner.Match(actual); err != nil {
		return err
	}

	return p.Fence(ctx)
}

func readCurrentBefore(p *CurrentRequest, root *os.Root) (string, ownership.Store, error) {
	before, err := readCurrentPointer(*p, root)
	if err != nil {
		return "", ownership.Store{}, err
	}

	store := ownership.Store{Path: p.JournalPath}

	records, dirty, err := store.Read()
	if err != nil {
		return "", ownership.Store{}, err
	}

	if dirty {
		return "", ownership.Store{}, fmt.Errorf("current journal is dirty")
	}

	for i := range records {
		r := &records[i]
		if r.Key == p.OperationKey {
			var b struct {
				Current string `json:"current"`
			}
			if err := json.Unmarshal(r.Before, &b); err != nil {
				return "", ownership.Store{}, err
			}

			before = b.Current
		}
	}

	return before, store, nil
}

func switchCurrentWithRoot(
	ctx context.Context,
	p *CurrentRequest,
	root *os.Root,
	syncDirectory func(*os.Root, string) error,
) error {
	if err := validateCurrentDirectories(root, p); err != nil {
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

	if err := verifyCurrentOwnerAndFence(ctx, p); err != nil {
		return err
	}

	before, store, err := readCurrentBefore(p, root)
	if err != nil {
		return err
	}

	b, _ := json.Marshal(struct {
		Current string `json:"current"`
	}{before})
	conditions, _ := json.Marshal(struct{ Target, Plan string }{p.ID, p.PlanSHA256})
	target := "snapshots/" + p.ID
	state := &currentSwitch{p: p, root: root, before: before, target: target, syncDirectory: syncDirectory}

	effect := reconcile.OwnedEffect{
		Journal: store,
		Record: ownership.Record{
			Key:           p.OperationKey,
			Action:        "snapshot-current",
			Owner:         p.Owner,
			Before:        b,
			Preconditions: conditions,
		},
		Inspect: state.inspect,
		Apply:   state.apply,
	}
	for range 2 {
		done, err := effect.Step(ctx)
		if err != nil {
			return err
		}

		if done {
			return nil
		}
	}

	return fmt.Errorf("current switch was not verified")
}

type currentSwitch struct {
	p             *CurrentRequest
	root          *os.Root
	before        string
	target        string
	syncDirectory func(*os.Root, string) error
}

func (s *currentSwitch) inspect(
	ctx context.Context,
) (owner ownership.Identity, done bool, data json.RawMessage, err error) {
	owner, err = s.p.ObserveOwner(ctx)
	if err != nil {
		return owner, false, nil, err
	}

	if err := s.p.Owner.Match(owner); err != nil {
		return owner, false, nil, err
	}

	if err := s.p.VerifyInventory(ctx, s.p.ID); err != nil {
		return owner, false, nil, err
	}

	current, readErr := readCurrentPointer(*s.p, s.root)
	if readErr != nil {
		return owner, false, nil, readErr
	}

	// A prior invocation may have renamed the link before syncing it.
	if current == s.target {
		if err := s.syncDirectory(s.root, s.p.Cluster); err != nil {
			return owner, false, nil, err
		}
	}

	data, _ = json.Marshal(struct {
		Current string `json:"current"`
	}{current})

	return owner, current == s.target, data, nil
}

func (s *currentSwitch) apply(ctx context.Context, _ string) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	now, err := readCurrentPointer(*s.p, s.root)
	if err != nil {
		return nil, err
	}

	if now != s.before {
		return nil, fmt.Errorf("current changed since observation")
	}

	var nonce [16]byte
	if _, err = rand.Read(nonce[:]); err != nil {
		return nil, err
	}

	tmp := filepath.Join(s.p.Cluster, ".current-"+hex.EncodeToString(nonce[:]))
	if err := s.root.Symlink(s.target, tmp); err != nil {
		return nil, err
	}

	if err := s.root.Rename(tmp, filepath.Join(s.p.Cluster, "current")); err != nil {
		return nil, errors.Join(err, s.root.Remove(tmp))
	}

	if err := s.syncDirectory(s.root, s.p.Cluster); err != nil {
		return nil, err
	}

	return json.RawMessage(`{"switched":true}`), nil
}

func syncCurrentDirectory(root *os.Root, name string) error {
	d, err := root.Open(name)
	if err != nil {
		return err
	}

	return errors.Join(d.Sync(), d.Close())
}

func validateCurrentScope(ctx context.Context, p *CurrentRequest) error {
	if err := validateCurrentSwitch(ctx, p); err != nil {
		return err
	}

	if p.Cluster == "" || p.Cluster == "." || p.Cluster == ".." || filepath.Base(p.Cluster) != p.Cluster {
		return fmt.Errorf("invalid cluster")
	}

	if _, err := time.Parse("2006-01-02T15-04-05Z", p.ID); err != nil {
		return fmt.Errorf("invalid snapshot id")
	}

	return nil
}

func validateCurrentSwitch(ctx context.Context, p *CurrentRequest) error {
	if _, ok := ctx.Deadline(); !ok {
		return fmt.Errorf("current switch requires deadline")
	}

	if !filepath.IsAbs(p.Store) || !filepath.IsAbs(p.LeaseDir) || !filepath.IsAbs(p.JournalPath) || p.OperationKey == "" ||
		p.ObserveOwner == nil ||
		p.Fence == nil ||
		p.VerifyInventory == nil {
		return fmt.Errorf("missing current switch inputs")
	}

	return nil
}

func readCurrentPointer(p CurrentRequest, root *os.Root) (string, error) {
	name := filepath.Join(p.Cluster, "current")

	st, e := root.Lstat(name)
	if os.IsNotExist(e) {
		return "", nil
	}

	if e != nil {
		return "", e
	}

	if st.Mode()&os.ModeSymlink == 0 {
		return "", fmt.Errorf("current is not a symlink")
	}

	v, e := root.Readlink(name)
	if e != nil {
		return "", e
	}

	if !strings.HasPrefix(v, "snapshots/") || filepath.Clean(v) != v || strings.Count(v, "/") != 1 {
		return "", fmt.Errorf("invalid current target")
	}

	if _, e = time.Parse("2006-01-02T15-04-05Z", strings.TrimPrefix(v, "snapshots/")); e != nil {
		return "", fmt.Errorf("invalid current target")
	}

	return v, nil
}
