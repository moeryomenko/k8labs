package fixture

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

type fakeProfile struct {
	state      ProfileState
	store      ownership.Store
	sets       int
	fenced     bool
	lost       bool
	foreignKey bool
	noRestart  bool
}

func (f *fakeProfile) Observe(context.Context) (ProfileState, error) { return f.state, nil }
func (f *fakeProfile) Set(_ context.Context, expected ProfileState, target, key string) error {
	if f.state != expected {
		return errors.New("stale precondition")
	}

	records, _, e := f.store.Read()
	if e != nil || len(records) == 0 {
		return errors.New("missing durable intent")
	}

	f.sets++
	f.state.Profile = target

	f.state.Version += "x"
	if !f.noRestart {
		f.state.Instance += "x"
	}

	f.state.OperationKey = key
	if f.foreignKey {
		f.state.OperationKey = foreignLabel
	}

	if f.lost {
		f.lost = false
		return errors.New("lost reply")
	}

	return nil
}
func (f *fakeProfile) Fence(context.Context) error { f.fenced = true; return nil }
func TestProfileLostReplyRestoresWithRecordedIdentity(t *testing.T) {
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	store := ownership.Store{Path: filepath.Join(t.TempDir(), "journal.json")}
	transport := &fakeProfile{
		state: ProfileState{Owner: owner, Version: "1", Instance: valueScheduler1, Profile: baselineLabel},
		store: store,
		lost:  true,
	}
	fixture := ProfileFixture{Transport: transport, Expected: owner}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if e := fixture.Prepare(ctx, store, "cell", "treatment"); e == nil {
		t.Fatal("lost reply accepted")
	}

	if transport.sets != 1 || transport.state.Profile != "treatment" {
		t.Fatal("write not issued once")
	}

	if e := store.Recover(ctx, fixture); e != nil {
		t.Fatal(e)
	}

	if !transport.fenced || transport.state.Profile != baselineLabel || transport.sets != 2 {
		t.Fatal("restoration not verified")
	}

	records, dirty, e := store.Read()
	if e != nil || dirty || len(records) != 1 || records[0].Cleanup != "verified" {
		t.Fatalf("journal: %+v %v", records, e)
	}
}

func TestProfileForeignDriftBlocksRestore(t *testing.T) {
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	store := ownership.Store{Path: filepath.Join(t.TempDir(), "journal.json")}
	f := &fakeProfile{
		state: ProfileState{Owner: owner, Version: "1", Instance: valueScheduler1, Profile: baselineLabel},
		store: store,
	}
	adapter := ProfileFixture{Transport: f, Expected: owner}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if e := adapter.Prepare(ctx, store, "cell", "treatment"); e != nil {
		t.Fatal(e)
	}

	f.state.Profile = foreignLabel
	f.state.OperationKey = otherLabel

	if e := store.Recover(ctx, adapter); e == nil {
		t.Fatal("foreign drift restored")
	}

	_, dirty, e := store.Read()
	if e != nil || !dirty || f.sets != 1 {
		t.Fatal("foreign change caused a write")
	}
}

func TestAlreadyTargetRequiresRestartWitness(t *testing.T) {
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	store := ownership.Store{Path: filepath.Join(t.TempDir(), "journal.json")}
	f := &fakeProfile{
		state: ProfileState{Owner: owner, Version: "1", Instance: valueScheduler1, Profile: "treatment"},
		store: store,
	}
	adapter := ProfileFixture{Transport: f, Expected: owner}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if e := adapter.Prepare(ctx, store, "cell", "treatment"); e == nil {
		t.Fatal("preexisting profile accepted without restart witness")
	}

	if f.sets != 0 {
		t.Fatal("unexpected write")
	}
}

func TestForeignOperationKeyRejectsReadback(t *testing.T) {
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	store := ownership.Store{Path: filepath.Join(t.TempDir(), "journal.json")}
	f := &fakeProfile{
		state:      ProfileState{Owner: owner, Version: "1", Instance: valueScheduler1, Profile: baselineLabel},
		store:      store,
		foreignKey: true,
	}
	adapter := ProfileFixture{Transport: f, Expected: owner}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if e := adapter.Prepare(ctx, store, "cell", "treatment"); e == nil {
		t.Fatal("foreign operation key accepted")
	}

	if e := store.Recover(ctx, adapter); e == nil {
		t.Fatal("foreign operation restored")
	}

	_, dirty, e := store.Read()
	if e != nil || !dirty {
		t.Fatal("dirty state lost")
	}
}

func TestProfileRequiresChangedSchedulerInstance(t *testing.T) {
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	store := ownership.Store{Path: filepath.Join(t.TempDir(), "journal.json")}
	f := &fakeProfile{
		state:     ProfileState{Owner: owner, Version: "1", Instance: valueScheduler1, Profile: baselineLabel},
		store:     store,
		noRestart: true,
	}
	adapter := ProfileFixture{Transport: f, Expected: owner}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if e := adapter.Prepare(ctx, store, "cell", "treatment"); e == nil {
		t.Fatal("unchanged scheduler instance accepted")
	}

	if e := store.Recover(ctx, adapter); e == nil {
		t.Fatal("unverified restart restored")
	}

	_, dirty, e := store.Read()
	if e != nil || !dirty {
		t.Fatal("dirty state lost")
	}
}
