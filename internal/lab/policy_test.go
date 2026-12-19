package lab

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func identity() ownership.Identity {
	return ownership.Identity{Installation: labName, Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
}

func TestL01HealthyUpNoop(t *testing.T) {
	id := identity()

	d, err := Decide(Up, id, Observation{Known: true, Owner: id, Healthy: true})
	if err != nil || d != Noop {
		t.Fatalf("%s %v", d, err)
	}
}

func TestL02InspectionPreservesStaging(t *testing.T) {
	p := filepath.Join(t.TempDir(), "staging")
	if err := os.WriteFile(p, []byte("intent"), 0o600); err != nil {
		t.Fatal(err)
	}

	d, err := Decide(Inspect, identity(), Observation{Dirty: true})
	if err != nil || d != Observe {
		t.Fatal(d, err)
	}

	b, err := os.ReadFile(p)
	if err != nil || string(b) != "intent" {
		t.Fatal("staging changed", err)
	}
}

func TestL03ExactForeignOwner(t *testing.T) {
	id := identity()
	foreign := id

	foreign.Installation = secondLabName
	if _, err := Decide(Down, id, Observation{Known: true, Owner: foreign}); err == nil {
		t.Fatal("foreign owner accepted")
	}
}

func TestL04MissingDiskBlocksPublication(t *testing.T) {
	id := identity()

	disk := Disk{ID: "disk-1", Owner: id}
	if _, err := Decide(Down, id, Observation{Known: true, Owner: id, ExpectedDisks: []Disk{disk}}); err == nil {
		t.Fatal("missing disk accepted")
	}
}

func TestL05RunLeaseBlocksDown(t *testing.T) {
	dir := t.TempDir()
	scopes := []ownership.Scope{{Level: ownership.Host, Name: "h"}, {Level: ownership.Cluster, Name: "c"}}

	release, err := ownership.Acquire(context.Background(), dir, scopes)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()

	_, err = ownership.Acquire(ctx, dir, scopes)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("down lease not blocked: %v", err)
	}
}

func TestL06MissingNamedRestoreCannotCreate(t *testing.T) {
	id := identity()
	if _, err := Decide(Up, id, Observation{Known: true, Owner: id, Absent: true, NamedSnapshot: statusMissing}); err == nil {
		t.Fatal("fell back to fresh create")
	}
}

func TestL08LockInodePersists(t *testing.T) {
	dir := t.TempDir()
	scopes := []ownership.Scope{{Level: ownership.Host, Name: "h"}}

	release, err := ownership.Acquire(context.Background(), dir, scopes)
	if err != nil {
		t.Fatal(err)
	}

	names, err := os.ReadDir(dir)
	if err != nil || len(names) != 1 {
		t.Fatal(names, err)
	}

	path := filepath.Join(dir, names[0].Name())

	a, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	var (
		active  atomic.Int32
		overlap atomic.Bool
		wg      sync.WaitGroup
	)
	wg.Add(2)

	start := make(chan struct{})

	for range 2 {
		go func() {
			defer wg.Done()

			<-start

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			unlock, e := ownership.Acquire(ctx, dir, scopes)
			if e != nil {
				t.Errorf("waiter: %v", e)
				return
			}
			defer unlock()

			if active.Add(1) != 1 {
				overlap.Store(true)
			}

			time.Sleep(10 * time.Millisecond)
			active.Add(-1)
		}()
	}

	close(start)
	time.Sleep(30 * time.Millisecond)
	release()
	wg.Wait()

	if overlap.Load() {
		t.Fatal("concurrent holders")
	}

	b, err := os.Stat(path)
	if err != nil || !os.SameFile(a, b) {
		t.Fatal("lease inode replaced", err)
	}
}

func TestL09MissingSentinelNotFullRecovery(t *testing.T) {
	id := identity()

	d, err := Decide(
		Restore,
		id,
		Observation{
			Known:              true,
			Owner:              id,
			SnapshotAvailable:  true,
			SnapshotVerified:   true,
			RestoredSnapshotID: snapLabel,
			ManagementReady:    true,
			WorkloadReady:      true,
		},
	)
	if err != nil || d != Incomplete {
		t.Fatalf("%s %v", d, err)
	}
}

func TestRetentionProtectsPinsAndDependencies(t *testing.T) {
	entries := []Snapshot{
		{ID: "2026-10-15T12-00-03Z", Complete: true, Current: true, Dependencies: []string{"2026-10-15T12-00-01Z"}},
		{ID: "2026-10-15T12-00-02Z", Complete: true, Pinned: true},
		{ID: "2026-10-15T12-00-01Z", Complete: true},
	}

	removed, err := Retain(entries, 1, true)
	if err != nil || len(removed) != 0 {
		t.Fatal(removed, err)
	}

	if _, err = Retain(entries, 1, false); err == nil {
		t.Fatal("unknown inventory accepted")
	}

	entries[0].Dependencies = []string{statusMissing}
	if _, err = Retain(entries, 1, true); err == nil {
		t.Fatal("missing dependency accepted")
	}
}
