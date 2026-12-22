package snapshot

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestCurrentSwitchRequiresFenceInventoryAndReadsBack(t *testing.T) {
	root := t.TempDir()

	id := fixtureSnapshotID
	if err := os.MkdirAll(filepath.Join(root, labLabel, "snapshots", id), 0o700); err != nil {
		t.Fatal(err)
	}

	lease := filepath.Join(root, "leases")
	if err := os.Mkdir(lease, 0o700); err != nil {
		t.Fatal(err)
	}

	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	fenced := false
	checks := 0
	req := CurrentRequest{
		Store:        root,
		LeaseDir:     lease,
		JournalPath:  filepath.Join(root, journalName),
		Cluster:      labLabel,
		ID:           id,
		OperationKey: selectAction,
		PlanSHA256:   strings.Repeat("a", 64),
		Owner:        owner,
		ObserveOwner: func(context.Context) (ownership.Identity, error) { return owner, nil },
		Fence:        func(context.Context) error { fenced = true; return nil },
		VerifyInventory: func(context.Context, string) error {
			if !fenced {
				return errors.New("not fenced")
			}

			checks++

			return nil
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := SwitchCurrent(ctx, req); err != nil {
		t.Fatal(err)
	}

	target, err := os.Readlink(filepath.Join(root, labLabel, "current"))
	if err != nil || target != "snapshots/"+id || checks < 2 {
		t.Fatalf("target %q checks %d: %v", target, checks, err)
	}

	if err := SwitchCurrent(ctx, req); err != nil {
		t.Fatal(err)
	}

	records, dirty, err := (ownership.Store{Path: req.JournalPath}).Read()
	if err != nil || dirty || len(records) != 1 || records[0].State != ownership.Verified {
		t.Fatalf("journal %#v dirty %v error %v", records, dirty, err)
	}

	req.Fence = func(context.Context) error { return errors.New("fence failed") }
	if err := RecoverCurrent(ctx, req); err == nil {
		t.Fatal("failed recovery fence accepted")
	}

	_, dirty, err = (ownership.Store{Path: req.JournalPath}).Read()
	if err != nil || !dirty {
		t.Fatalf("failed recovery did not remain dirty: %v", err)
	}

	req.Fence = func(context.Context) error { return nil }
	if err := RecoverCurrent(ctx, req); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(filepath.Join(root, labLabel, "current")); !os.IsNotExist(err) {
		t.Fatalf("current not restored: %v", err)
	}

	records, dirty, err = (ownership.Store{Path: req.JournalPath}).Read()
	if err != nil || dirty || records[0].Cleanup != "verified" {
		t.Fatalf("recovery not verified: %#v %v %v", records, dirty, err)
	}
}

func TestCurrentSwitchRejectsForeignOwnerAndUnknownInventory(t *testing.T) {
	root := t.TempDir()

	id := fixtureSnapshotID
	if err := os.MkdirAll(filepath.Join(root, labLabel, "snapshots", id), 0o700); err != nil {
		t.Fatal(err)
	}

	lease := filepath.Join(root, "leases")
	if err := os.Mkdir(lease, 0o700); err != nil {
		t.Fatal(err)
	}

	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	called := false
	req := CurrentRequest{
		Store:           root,
		LeaseDir:        lease,
		JournalPath:     filepath.Join(root, journalName),
		Cluster:         labLabel,
		ID:              id,
		OperationKey:    selectAction,
		PlanSHA256:      strings.Repeat("a", 64),
		Owner:           owner,
		ObserveOwner:    func(context.Context) (ownership.Identity, error) { bad := owner; bad.Generation++; return bad, nil },
		Fence:           func(context.Context) error { called = true; return nil },
		VerifyInventory: func(context.Context, string) error { return errors.New("unknown inventory") },
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := SwitchCurrent(ctx, req); err == nil || called {
		t.Fatalf("foreign owner: %v fence %v", err, called)
	}

	req.ObserveOwner = func(context.Context) (ownership.Identity, error) { return owner, nil }
	if err := SwitchCurrent(ctx, req); err == nil {
		t.Fatal("unknown inventory accepted")
	}

	if _, err := os.Lstat(filepath.Join(root, labLabel, "current")); !os.IsNotExist(err) {
		t.Fatalf("current was changed: %v", err)
	}
}

func TestCurrentSwitchRejectsForeignCurrentLink(t *testing.T) {
	root := t.TempDir()

	id := fixtureSnapshotID
	if err := os.MkdirAll(filepath.Join(root, labLabel, "snapshots", id), 0o700); err != nil {
		t.Fatal(err)
	}

	lease := filepath.Join(root, "leases")
	if err := os.Mkdir(lease, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("../../foreign", filepath.Join(root, labLabel, "current")); err != nil {
		t.Fatal(err)
	}

	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	req := CurrentRequest{
		Store:           root,
		LeaseDir:        lease,
		JournalPath:     filepath.Join(root, journalName),
		Cluster:         labLabel,
		ID:              id,
		OperationKey:    selectAction,
		PlanSHA256:      strings.Repeat("a", 64),
		Owner:           owner,
		ObserveOwner:    func(context.Context) (ownership.Identity, error) { return owner, nil },
		Fence:           func(context.Context) error { return nil },
		VerifyInventory: func(context.Context, string) error { return nil },
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := SwitchCurrent(ctx, req); err == nil {
		t.Fatal("foreign current target accepted")
	}

	if target, err := os.Readlink(filepath.Join(root, labLabel, "current")); err != nil || target != "../../foreign" {
		t.Fatalf("current was changed: %q %v", target, err)
	}
}

func TestCurrentSwitchAndRecoveryRetryDirectorySync(t *testing.T) {
	root := t.TempDir()

	oldID, newID := fixtureSnapshotID, "2026-10-15T12-00-01Z"
	for _, id := range []string{oldID, newID} {
		if err := os.MkdirAll(filepath.Join(root, labLabel, "snapshots", id), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.Symlink("snapshots/"+oldID, filepath.Join(root, labLabel, "current")); err != nil {
		t.Fatal(err)
	}

	lease := filepath.Join(root, "leases")
	if err := os.Mkdir(lease, 0o700); err != nil {
		t.Fatal(err)
	}

	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	checked := ""
	req := CurrentRequest{
		Store:           root,
		LeaseDir:        lease,
		JournalPath:     filepath.Join(root, journalName),
		Cluster:         labLabel,
		ID:              newID,
		OperationKey:    selectAction,
		PlanSHA256:      strings.Repeat("a", 64),
		Owner:           owner,
		ObserveOwner:    func(context.Context) (ownership.Identity, error) { return owner, nil },
		Fence:           func(context.Context) error { return nil },
		VerifyInventory: func(_ context.Context, id string) error { checked = id; return nil },
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	path := filepath.Join(root, labLabel, "current")
	store := ownership.Store{Path: req.JournalPath}

	requireCurrentSyncRetries(t, path, newID, func(syncDirectory func(*os.Root, string) error) error {
		return switchCurrent(ctx, req, syncDirectory)
	})

	records, dirty, err := store.Read()
	if err != nil || dirty || len(records) != 1 || records[0].State != ownership.Intent {
		t.Fatalf("switch confirmed before sync: records %#v, dirty %v, error %v", records, dirty, err)
	}

	if err := SwitchCurrent(ctx, req); err != nil {
		t.Fatal(err)
	}

	requireCurrentSyncRetries(t, path, oldID, func(syncDirectory func(*os.Root, string) error) error {
		return recoverCurrent(ctx, req, syncDirectory)
	})

	records, dirty, err = store.Read()
	if err != nil || !dirty || len(records) != 1 || records[0].Cleanup != "intent" {
		t.Fatalf("recovery confirmed before sync: records %#v, dirty %v, error %v", records, dirty, err)
	}

	if err := RecoverCurrent(ctx, req); err != nil {
		t.Fatal(err)
	}

	records, dirty, err = store.Read()
	if err != nil || dirty || len(records) != 1 || records[0].Cleanup != "verified" || checked != oldID {
		t.Fatalf("recovery incomplete: records %#v, dirty %v, inventory %q, error %v", records, dirty, checked, err)
	}
}

func requireCurrentSyncRetries(
	t *testing.T,
	path, id string,
	run func(func(*os.Root, string) error) error,
) {
	t.Helper()

	syncErr := errors.New("injected directory sync failure")

	for range 2 {
		err := run(func(*os.Root, string) error { return syncErr })
		if !errors.Is(err, syncErr) {
			t.Fatalf("expected sync failure for %s: %v", id, err)
		}

		if target, err := os.Readlink(path); err != nil || target != "snapshots/"+id {
			t.Fatalf("expected visible link for %s: %q, %v", id, target, err)
		}
	}
}
