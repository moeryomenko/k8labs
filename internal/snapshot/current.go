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
func SwitchCurrent(ctx context.Context, p CurrentRequest) (result error) {
	if err := validateCurrentScope(ctx, &p); err != nil {
		return err
	}
	digest, err := hex.DecodeString(p.PlanSHA256)
	if err != nil || len(digest) != 32 {
		return fmt.Errorf("invalid plan digest")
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
	for _, n := range []string{p.Cluster, filepath.Join(p.Cluster, "snapshots"), filepath.Join(p.Cluster, "snapshots", p.ID)} {
		st, e := root.Lstat(n)
		if e != nil {
			return e
		}
		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("snapshot path is not a real directory: %s", n)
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
		return err
	}
	defer release()
	actual, err := p.ObserveOwner(ctx)
	if err != nil {
		return err
	}
	if err := p.Owner.Match(actual); err != nil {
		return err
	}
	if err := p.Fence(ctx); err != nil {
		return err
	}
	read := func() (string, error) { return readCurrentPointer(p, root) }
	before, err := read()
	if err != nil {
		return err
	}
	store := ownership.Store{Path: p.JournalPath}
	records, dirty, err := store.Read()
	if err != nil {
		return err
	}
	if dirty {
		return fmt.Errorf("current journal is dirty")
	}
	for i := range records {
		r := &records[i]
		if r.Key == p.OperationKey {
			var b struct {
				Current string `json:"current"`
			}
			if err := json.Unmarshal(r.Before, &b); err != nil {
				return err
			}
			before = b.Current
		}
	}
	b, _ := json.Marshal(struct {
		Current string `json:"current"`
	}{before})
	conditions, _ := json.Marshal(struct{ Target, Plan string }{p.ID, p.PlanSHA256})
	target := "snapshots/" + p.ID
	inspect := func(ctx context.Context) (ownership.Identity, bool, json.RawMessage, error) {
		owner, e := p.ObserveOwner(ctx)
		if e != nil {
			return owner, false, nil, e
		}
		if e := p.Owner.Match(owner); e != nil {
			return owner, false, nil, e
		}
		if e := p.VerifyInventory(ctx, p.ID); e != nil {
			return owner, false, nil, e
		}
		current, e := read()
		if e != nil {
			return owner, false, nil, e
		}
		data, _ := json.Marshal(struct {
			Current string `json:"current"`
		}{current})
		return owner, current == target, data, nil
	}
	effect := reconcile.OwnedEffect{
		Journal: store,
		Record: ownership.Record{
			Key:           p.OperationKey,
			Action:        "snapshot-current",
			Owner:         p.Owner,
			Before:        b,
			Preconditions: conditions,
		},
		Inspect: inspect,
		Apply: func(ctx context.Context, _ string) (json.RawMessage, error) {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			now, e := read()
			if e != nil {
				return nil, e
			}
			if now != before {
				return nil, fmt.Errorf("current changed since observation")
			}
			var nonce [16]byte
			if _, e = rand.Read(nonce[:]); e != nil {
				return nil, e
			}
			tmp := filepath.Join(p.Cluster, ".current-"+hex.EncodeToString(nonce[:]))
			if e := root.Symlink(target, tmp); e != nil {
				return nil, e
			}
			if e = root.Rename(tmp, filepath.Join(p.Cluster, "current")); e != nil {
				return nil, errors.Join(e, root.Remove(tmp))
			}
			d, e := root.Open(p.Cluster)
			if e != nil {
				return nil, e
			}
			e = errors.Join(d.Sync(), d.Close())
			if e != nil {
				return nil, e
			}
			return json.RawMessage(`{"switched":true}`), nil
		},
	}
	for range 2 {
		done, e := effect.Step(ctx)
		if e != nil {
			return e
		}
		if done {
			return nil
		}
	}
	return fmt.Errorf("current switch was not verified")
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
