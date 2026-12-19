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
)

// RecoverCurrent restores the recorded current link under the same lease and a
// fresh fence. The journal must be dedicated to this operation. The inventory
// callback must verify every nonempty target under the fenced generation.
func RecoverCurrent(ctx context.Context, p CurrentRequest) (result error) {
	if err := validateCurrentRecoveryRequest(ctx, p); err != nil {
		return err
	}

	if err := validateRecoveryCluster(p); err != nil {
		return err
	}

	realValue, err := filepath.EvalSymlinks(p.Store)
	if err != nil {
		return err
	}

	if realValue != filepath.Clean(p.Store) {
		return fmt.Errorf("snapshot store contains symlink")
	}

	root, err := os.OpenRoot(p.Store)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, root.Close()) }()

	if err := validateRecoveryStoreDirs(root, p.Cluster); err != nil {
		return err
	}

	return recoverCurrentPointer(ctx, p, root)
}

func validateRecoveryCluster(p CurrentRequest) error {
	if p.Cluster == "" || p.Cluster == "." || p.Cluster == ".." || filepath.Base(p.Cluster) != p.Cluster {
		return fmt.Errorf("invalid cluster")
	}

	return nil
}

func validateRecoveryStoreDirs(root *os.Root, cluster string) error {
	for _, name := range []string{cluster, filepath.Join(cluster, "snapshots")} {
		st, err := root.Lstat(name)
		if err != nil {
			return err
		}

		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("invalid store directory")
		}
	}

	return nil
}

func validateCurrentRecoveryRequest(ctx context.Context, p CurrentRequest) error {
	if _, ok := ctx.Deadline(); !ok {
		return fmt.Errorf("recovery requires deadline")
	}

	if !filepath.IsAbs(p.Store) || !filepath.IsAbs(p.LeaseDir) || !filepath.IsAbs(p.JournalPath) || p.OperationKey == "" ||
		p.ObserveOwner == nil ||
		p.Fence == nil ||
		p.VerifyInventory == nil {
		return fmt.Errorf("missing recovery inputs")
	}

	return nil
}

func recoverCurrentPointer(ctx context.Context, p CurrentRequest, root *os.Root) error {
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

	store := ownership.Store{Path: p.JournalPath}

	records, _, err := store.Read()
	if err != nil {
		return err
	}

	if len(records) != 1 || records[0].Key != p.OperationKey || records[0].Action != "snapshot-current" ||
		records[0].Owner != p.Owner {
		return fmt.Errorf("recovery journal does not identify this current operation")
	}

	return store.Recover(ctx, &currentRecovery{root: root, request: p})
}

type currentRecovery struct {
	root    *os.Root
	request CurrentRequest
}

func (a *currentRecovery) Fence(ctx context.Context) error { return a.request.Fence(ctx) }
func (a *currentRecovery) read() (string, error) {
	name := filepath.Join(a.request.Cluster, "current")

	st, err := a.root.Lstat(name)
	if os.IsNotExist(err) {
		return "", nil
	}

	if err != nil {
		return "", err
	}

	if st.Mode()&os.ModeSymlink == 0 {
		return "", fmt.Errorf("current is not a symlink")
	}

	target, err := a.root.Readlink(name)
	if err != nil {
		return "", err
	}

	if err := validCurrentTarget(target); err != nil {
		return "", err
	}

	return target, nil
}

func validCurrentTarget(target string) error {
	if target == "" {
		return nil
	}

	if !strings.HasPrefix(target, "snapshots/") || filepath.Clean(target) != target || strings.Count(target, "/") != 1 {
		return fmt.Errorf("invalid current target")
	}

	if _, err := time.Parse("2006-01-02T15-04-05Z", strings.TrimPrefix(target, "snapshots/")); err != nil {
		return fmt.Errorf("invalid current target")
	}

	return nil
}

func currentBefore(r ownership.Record) (string, error) {
	var b struct {
		Current string `json:"current"`
	}
	if err := json.Unmarshal(r.Before, &b); err != nil {
		return "", err
	}

	return b.Current, validCurrentTarget(b.Current)
}

func (a *currentRecovery) Inspect(
	ctx context.Context,
	r ownership.Record,
) (resultOwner ownership.Identity, complete bool, resultObservation json.RawMessage, resultErr error) {
	owner, err := a.request.ObserveOwner(ctx)
	if err != nil {
		return owner, false, nil, err
	}

	if err := r.Owner.Match(owner); err != nil {
		return owner, false, nil, err
	}

	before, err := currentBefore(r)
	if err != nil {
		return owner, false, nil, err
	}

	if before != "" {
		id := strings.TrimPrefix(before, "snapshots/")

		st, e := a.root.Lstat(filepath.Join(a.request.Cluster, before))
		if e != nil {
			return owner, false, nil, e
		}

		if !st.IsDir() || st.Mode()&os.ModeSymlink != 0 {
			return owner, false, nil, fmt.Errorf("prior snapshot is not a real directory")
		}

		if e := a.request.VerifyInventory(ctx, id); e != nil {
			return owner, false, nil, e
		}
	}

	current, err := a.read()
	if err != nil {
		return owner, false, nil, err
	}

	observed, _ := json.Marshal(struct {
		Current string `json:"current"`
	}{current})

	return owner, current == before, observed, nil
}

func (a *currentRecovery) Restore(ctx context.Context, r ownership.Record, _ string) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	before, err := currentBefore(r)
	if err != nil {
		return err
	}

	now, err := a.read()
	if err != nil {
		return err
	}

	var pre struct{ Target, Plan string }
	if err := json.Unmarshal(r.Preconditions, &pre); err != nil {
		return err
	}

	if now != "snapshots/"+pre.Target {
		return fmt.Errorf("current changed since recorded operation")
	}

	name := filepath.Join(a.request.Cluster, "current")

	return restorePointer(a, before, name)
}

func restorePointer(a *currentRecovery, before, name string) error {
	if before == "" {
		if err := a.root.Remove(name); err != nil {
			return err
		}
	} else {
		var nonce [16]byte
		if _, err := rand.Read(nonce[:]); err != nil {
			return err
		}

		tmp := filepath.Join(a.request.Cluster, ".current-recovery-"+hex.EncodeToString(nonce[:]))
		if err := a.root.Symlink(before, tmp); err != nil {
			return err
		}

		if err := a.root.Rename(tmp, name); err != nil {
			return errors.Join(err, a.root.Remove(tmp))
		}
	}

	d, err := a.root.Open(a.request.Cluster)
	if err != nil {
		return err
	}

	return errors.Join(d.Sync(), d.Close())
}
