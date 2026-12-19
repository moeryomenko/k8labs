package lab

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

type fakeAdapter struct {
	o          Observation
	actions    []Decision
	denyVerify bool
	lost       bool
}

func (f *fakeAdapter) Observe(context.Context, Goal) (Observation, error) { return f.o, nil }
func (f *fakeAdapter) Intent(context.Context, Decision) (before, preconditions json.RawMessage, resultErr error) {
	return json.RawMessage(`{"old":"value"}`), json.RawMessage(`{"generation":1}`), nil
}

func (f *fakeAdapter) InspectEffect(
	_ context.Context,
	d Decision,
) (owner ownership.Identity, complete bool, observed json.RawMessage, resultErr error) {
	done := false

	switch d {
	case Publish:
		done = f.o.SnapshotPublished && f.o.SnapshotVerified
	case Release:
		done = f.o.DisksReleased
	case Create:
		done = f.o.Healthy
	}

	if f.denyVerify {
		done = false
	}

	return f.o.Owner, done, json.RawMessage(`{"observed":true}`), nil
}

func (f *fakeAdapter) ApplyEffect(_ context.Context, d Decision, key string) (json.RawMessage, error) {
	f.actions = append(f.actions, d)
	switch d {
	case Publish:
		f.o.SnapshotPublished = true
		f.o.SnapshotVerified = true
		f.o.PublishedSnapshotID = snapLabel
		f.o.PublishedOwner = f.o.Owner
		f.o.PublishedPlanDigest = strings.Repeat("a", 64)
		f.o.PublishedScope = rootDiskLabel
	case Release:
		if !f.o.SnapshotPublished || !f.o.SnapshotVerified {
			return nil, errors.New("release before publication")
		}

		f.o.DisksReleased = true
	case Create:
		f.o.Healthy = true
	}

	if f.lost {
		return nil, errors.New("lost reply")
	}

	return json.RawMessage(`{"ack":true}`), nil
}

func executorFixture(t *testing.T, a *fakeAdapter) Executor {
	t.Helper()
	dir := t.TempDir()

	locks := filepath.Join(dir, "locks")
	if err := os.Mkdir(locks, 0o700); err != nil {
		t.Fatal(err)
	}

	return Executor{
		LeaseDir:     locks,
		JournalPath:  filepath.Join(dir, "journal.json"),
		PlanDigest:   strings.Repeat("a", 64),
		OperationKey: "op",
		Owner:        identity(),
		Adapter:      a,
	}
}

func TestExecutorDownPublishesBeforeRelease(t *testing.T) {
	id := identity()
	disk := Disk{ID: diskLabel, Owner: id}
	a := &fakeAdapter{o: Observation{Known: true, Owner: id, ExpectedDisks: []Disk{disk}, ActualDisks: []Disk{disk}}}
	e := executorFixture(t, a)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := e.Run(ctx, Down); err != nil {
		t.Fatal(err)
	}

	if len(a.actions) != 2 || a.actions[0] != Publish || a.actions[1] != Release || !a.o.DisksReleased {
		t.Fatalf("%+v", a)
	}

	records, dirty, err := (ownership.Store{Path: e.JournalPath}).Read()
	if err != nil || dirty || len(records) != 2 {
		t.Fatal(records, dirty, err)
	}

	for _, r := range records {
		if r.State != ownership.Verified || string(r.Before) != `{"old":"value"}` ||
			!strings.Contains(string(r.Preconditions), e.PlanDigest) {
			t.Fatalf("invalid intent: %+v", r)
		}
	}
}

func TestExecutorBlocksUnverifiedPublishAndLostReply(t *testing.T) {
	id := identity()
	disk := Disk{ID: diskLabel, Owner: id}

	for _, tc := range []struct {
		name       string
		deny, lost bool
	}{{"unverified", true, false}, {"lost", false, true}} {
		t.Run(tc.name, func(t *testing.T) {
			a := &fakeAdapter{
				o:          Observation{Known: true, Owner: id, ExpectedDisks: []Disk{disk}, ActualDisks: []Disk{disk}},
				denyVerify: tc.deny,
				lost:       tc.lost,
			}
			e := executorFixture(t, a)

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			if err := e.Run(ctx, Down); err == nil {
				t.Fatal("uncertain effect accepted")
			}

			if len(a.actions) != 1 || a.actions[0] != Publish || a.o.DisksReleased {
				t.Fatalf("%+v", a.actions)
			}

			a.lost = false
			a.denyVerify = false

			if err := e.Run(ctx, Down); err == nil {
				t.Fatal("unfinished journal was ignored")
			}

			if len(a.actions) != 1 {
				t.Fatal("uncertain effect was replayed")
			}
		})
	}
}

func TestExecutorRejectsUnboundPublication(t *testing.T) {
	id := identity()
	disk := Disk{ID: diskLabel, Owner: id}
	a := &fakeAdapter{
		o: Observation{
			Known:               true,
			Owner:               id,
			ExpectedDisks:       []Disk{disk},
			ActualDisks:         []Disk{disk},
			SnapshotPublished:   true,
			SnapshotVerified:    true,
			PublishedSnapshotID: snapLabel,
			PublishedOwner:      id,
			PublishedPlanDigest: strings.Repeat("b", 64),
			PublishedScope:      rootDiskLabel,
		},
	}
	e := executorFixture(t, a)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := e.Run(ctx, Down); err == nil || len(a.actions) != 0 {
		t.Fatal("unbound publication admitted", err, a.actions)
	}
}

func TestExecutorNoopCannotHideUnfinishedIntent(t *testing.T) {
	id := identity()
	a := &fakeAdapter{o: Observation{Known: true, Owner: id, Absent: true}, lost: true}
	e := executorFixture(t, a)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := e.Run(ctx, Up); err == nil {
		t.Fatal("lost reply accepted")
	}

	if !a.o.Healthy {
		t.Fatal("fake effect was not applied")
	}

	a.lost = false
	if err := e.Run(ctx, Up); err == nil || len(a.actions) != 1 {
		t.Fatal("healthy no-op hid unresolved intent", err, a.actions)
	}
}

type fakeRecovery struct {
	a      *fakeAdapter
	fenced bool
}

func (r *fakeRecovery) Fence(context.Context) error { r.fenced = true; return nil }

func (r *fakeRecovery) Inspect(
	_ context.Context,
	record ownership.Record,
) (owner ownership.Identity, complete bool, observed json.RawMessage, resultErr error) {
	return r.a.o.Owner, !r.a.o.Healthy, json.RawMessage(`{"restored":true}`), nil
}

func (r *fakeRecovery) Restore(_ context.Context, record ownership.Record, key string) error {
	if !r.fenced || key != "restore/"+record.Key {
		return errors.New("not fenced or wrong key")
	}

	r.a.o.Healthy = false

	return nil
}

func TestRecoveryFencesAndRestoresLostReply(t *testing.T) {
	id := identity()
	a := &fakeAdapter{o: Observation{Known: true, Owner: id, Absent: true}, lost: true}
	e := executorFixture(t, a)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := e.Run(ctx, Up); err == nil {
		t.Fatal("lost reply accepted")
	}

	r := &fakeRecovery{a: a}
	if err := e.Recover(ctx, r); err != nil {
		t.Fatal(err)
	}

	records, dirty, err := (ownership.Store{Path: e.JournalPath}).Read()
	if err != nil || dirty || !r.fenced || a.o.Healthy || len(records) != 1 || records[0].Cleanup != "verified" {
		t.Fatal(records, dirty, err)
	}

	if len(a.actions) != 1 {
		t.Fatal("measurement or apply replayed")
	}
}
