package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func lease(context.Context) (func(), error) { return func() {}, nil }
func TestR01WaitPreventsDownstreamWrite(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	writes, waits := 0, 0

	d := Driver{Lock: lease, Observe: func(context.Context, Goal) (Observation, error) {
		if waits == 0 {
			return Observation{Selected: apiLabel}, nil
		}

		return Observation{Done: true}, nil
	}, Wait: func(context.Context, time.Duration) error { waits++; return nil }, Actions: []Action{{ID: apiLabel, Run: func(context.Context, *LabOperation) (Result, error) { return Result{RequeueAfter: time.Second}, nil }}, {ID: capiLabel, Run: func(context.Context, *LabOperation) (Result, error) { writes++; return Result{}, nil }}}}
	if err := d.Run(ctx, Up, "plan"); err != nil || writes != 0 || waits != 1 {
		t.Fatalf("err=%v writes=%d waits=%d", err, writes, waits)
	}
}

func TestR02DuplicateAndUnknown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	writes := 0

	fn := func(context.Context, *LabOperation) (Result, error) { writes++; return Result{}, nil }
	for _, actions := range [][]Action{{{ID: "a", Run: fn}, {ID: "a", Run: fn}}, {{ID: "a", Run: fn}}} {
		d := Driver{
			Lock:    lease,
			Observe: func(context.Context, Goal) (Observation, error) { return Observation{Selected: "unknown"}, nil },
			Actions: actions,
		}
		if err := d.Run(ctx, Up, "plan"); err == nil {
			t.Fatal("invalid graph accepted")
		}
	}

	if writes != 0 {
		t.Fatal("unexpected write")
	}
}

func TestR03Stall(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	calls := 0

	d := Driver{
		Lock:    lease,
		Observe: func(context.Context, Goal) (Observation, error) { return Observation{Selected: "a"}, nil },
		Actions: []Action{
			{ID: "a", Run: func(context.Context, *LabOperation) (Result, error) { calls++; return Result{}, nil }},
		},
	}
	if err := d.Run(ctx, Up, "plan"); err == nil || calls != 1 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}
}

func TestR05HostBootstrapWithoutKubeconfig(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	hostReady := false

	d := Driver{Lock: lease, Observe: func(context.Context, Goal) (Observation, error) {
		if hostReady {
			return Observation{Done: true}, nil
		}

		return Observation{Selected: "host"}, nil
	}, Actions: []Action{{ID: "host", Run: func(context.Context, *LabOperation) (Result, error) { hostReady = true; return Result{}, nil }}}}
	if err := d.Run(ctx, Up, "plan"); err != nil {
		t.Fatal(err)
	}
}

func TestR07ExplicitDown(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	stopped := false

	d := Driver{Lock: lease, Observe: func(_ context.Context, g Goal) (Observation, error) {
		if g != Down {
			return Observation{}, errors.New("wrong goal")
		}

		return Observation{
			Done:     stopped,
			Selected: "stop",
			Facts:    map[string]string{"authorized": trueText, "snapshot": "verified"},
		}, nil
	}, Actions: []Action{{ID: "stop", Run: func(_ context.Context, op *LabOperation) (Result, error) {
		if op.DeletionTimestamp != nil || op.Facts["authorized"] != trueText || op.Facts["snapshot"] != "verified" {
			return Result{}, errors.New("unsafe down")
		}

		stopped = true

		return Result{}, nil
	}}}}
	if err := d.Run(ctx, Down, "plan"); err != nil {
		t.Fatal(err)
	}
}

func TestR09CancelWaitAndFailedRecoveryStaysDirty(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	dir := t.TempDir()
	s := ownership.Store{Path: filepath.Join(dir, "journal")}

	id := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	if err := s.Begin(ownership.Record{Key: "op", Action: commandApply, Owner: id, Before: json.RawMessage(`{}`), Preconditions: json.RawMessage(`{}`)}); err != nil {
		t.Fatal(err)
	}

	d := Driver{
		Lock:    lease,
		Observe: func(context.Context, Goal) (Observation, error) { return Observation{Selected: commandWait}, nil },
		Actions: []Action{{ID: commandWait, Run: func(context.Context, *LabOperation) (Result, error) {
			cancel()
			return Result{RequeueAfter: time.Second}, nil
		}}},
	}
	if err := d.Run(ctx, Up, "plan"); !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v", err)
	}

	cleanup, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()

	if err := s.Recover(cleanup, failingRecovery{}); err == nil {
		t.Fatal("expected restore failure")
	}

	_, dirty, err := s.Read()
	if err != nil || !dirty {
		t.Fatalf("dirty=%v err=%v", dirty, err)
	}
}

type failingRecovery struct{}

func (failingRecovery) Fence(context.Context) error { return nil }

func (failingRecovery) Inspect(
	_ context.Context,
	r ownership.Record,
) (owner ownership.Identity, complete bool, observed json.RawMessage, resultErr error) {
	return r.Owner, false, json.RawMessage(`{}`), nil
}

func (failingRecovery) Restore(context.Context, ownership.Record, string) error {
	return errors.New("restore failed")
}

func TestR06InterruptedMeasurementRestoresWithoutRedispatch(t *testing.T) {
	dir := t.TempDir()
	s := ownership.Store{Path: filepath.Join(dir, "journal")}
	id := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}

	r := ownership.Record{
		Key:           fixtureLabel,
		Action:        "treatment",
		Owner:         id,
		Before:        json.RawMessage(`{"profile":"baseline"}`),
		Preconditions: json.RawMessage(`{}`),
	}
	if err := s.Begin(r); err != nil {
		t.Fatal(err)
	}

	if err := s.Advance(r.Key, ownership.Acknowledged, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}

	if err := s.Advance(r.Key, ownership.Verified, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}

	marker := filepath.Join(dir, "attempt-started")
	dispatches := 0

	if err := ownership.StartMeasurement(marker, json.RawMessage(`{"attempt":"1"}`)); err != nil {
		t.Fatal(err)
	}

	dispatches++ // The process crashes before evidence is produced.

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	adapter := &fixtureRecovery{}
	if err := s.Recover(ctx, adapter); err != nil {
		t.Fatal(err)
	}

	if err := ownership.StartMeasurement(marker, json.RawMessage(`{"attempt":"1"}`)); err == nil {
		dispatches++
	}

	if dispatches != 1 || !adapter.restored {
		t.Fatalf("dispatches=%d restored=%v", dispatches, adapter.restored)
	}
}

type fixtureRecovery struct{ restored bool }

func (*fixtureRecovery) Fence(context.Context) error { return nil }

func (f *fixtureRecovery) Inspect(
	_ context.Context,
	r ownership.Record,
) (owner ownership.Identity, complete bool, observed json.RawMessage, resultErr error) {
	return r.Owner, f.restored, json.RawMessage(`{"profile":"baseline"}`), nil
}

func (f *fixtureRecovery) Restore(context.Context, ownership.Record, string) error {
	f.restored = true
	return nil
}

func TestR07RejectsUnauthorizedOrWrongSnapshot(t *testing.T) {
	for _, tc := range []struct{ authorization, scope string }{{"false", "full"}, {trueText, "management"}} {
		t.Run(tc.authorization+tc.scope, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			writes := 0

			d := Driver{Lock: lease, Observe: func(context.Context, Goal) (Observation, error) {
				return Observation{
					Selected: "down",
					Facts:    map[string]string{"authorized": tc.authorization, "scope": tc.scope},
				}, nil
			}, Actions: []Action{{ID: "down", Run: func(_ context.Context, op *LabOperation) (Result, error) {
				if op.Facts["authorized"] != trueText || op.Facts["scope"] != "full" {
					return Result{}, errors.New("down blocked")
				}

				writes++

				return Result{}, nil
			}}}}
			if err := d.Run(ctx, Down, "plan"); err == nil || writes != 0 {
				t.Fatalf("err=%v writes=%d", err, writes)
			}
		})
	}
}

func TestR05ManagementReadinessBeforeProvider(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	phase, waits, writes := 0, 0, 0

	d := Driver{Lock: lease, Observe: func(context.Context, Goal) (Observation, error) {
		switch phase {
		case 0:
			return Observation{Selected: "kind"}, nil
		case 1:
			return Observation{Selected: apiLabel}, nil
		case 2:
			return Observation{Selected: capiLabel}, nil
		default:
			return Observation{Done: true}, nil
		}
	}, Wait: func(context.Context, time.Duration) error { waits++; phase = 2; return nil }, Actions: []Action{{ID: "kind", Run: func(context.Context, *LabOperation) (Result, error) { phase = 1; return Result{}, nil }}, {ID: apiLabel, Run: func(context.Context, *LabOperation) (Result, error) { return Result{RequeueAfter: time.Second}, nil }}, {ID: capiLabel, Run: func(context.Context, *LabOperation) (Result, error) {
		if waits != 1 {
			return Result{}, errors.New("API not ready")
		}

		writes++
		phase = 3

		return Result{}, nil
	}}}}
	if err := d.Run(ctx, Up, "plan"); err != nil || waits != 1 || writes != 1 {
		t.Fatalf("err=%v waits=%d writes=%d", err, waits, writes)
	}
}
