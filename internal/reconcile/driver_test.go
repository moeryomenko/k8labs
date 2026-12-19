package reconcile

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGuardAndObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	state := 0
	writes := 0

	d := Driver{
		Lock: func(context.Context) (func(), error) { return func() {}, nil },
		Observe: func(context.Context, Goal) (Observation, error) {
			switch state {
			case 0:
				return Observation{Selected: commandWait}, nil
			case 1:
				return Observation{Selected: commandApply}, nil
			default:
				return Observation{Done: true}, nil
			}
		},
		Actions: []Action{
			{ID: commandWait, Run: func(_ context.Context, op *LabOperation) (Result, error) {
				state = 1
				op.Selected = commandApply

				return Result{}, nil
			}},
			{
				ID:  commandApply,
				Run: func(context.Context, *LabOperation) (Result, error) { writes++; state = 2; return Result{}, nil },
			},
		},
	}
	if err := d.Run(ctx, Up, "digest"); err != nil || writes != 1 {
		t.Fatalf("err=%v writes=%d", err, writes)
	}
}

func TestStallUnknownAndCancel(t *testing.T) {
	for _, tc := range []struct {
		name, selected string
		delay          time.Duration
		target         error
	}{{"stall", "a", 0, nil}, {"unknown", "other", 0, nil}, {"cancel", "a", time.Second, context.DeadlineExceeded}} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
			defer cancel()

			d := Driver{
				Lock:    func(context.Context) (func(), error) { return func() {}, nil },
				Observe: func(context.Context, Goal) (Observation, error) { return Observation{Selected: tc.selected}, nil },
				Actions: []Action{
					{
						ID:  "a",
						Run: func(context.Context, *LabOperation) (Result, error) { return Result{RequeueAfter: tc.delay}, nil },
					},
				},
			}

			err := d.Run(ctx, Up, "digest")
			if err == nil || tc.target != nil && !errors.Is(err, tc.target) {
				t.Fatalf("unexpected error: %v", err)
			}
		})
	}
}

func TestDeepCopy(t *testing.T) {
	o := &LabOperation{Facts: map[string]string{"a": "b"}}
	o.Labels = map[string]string{"x": "y"}
	cp := o.DeepCopyObject().(*LabOperation)
	cp.Facts["a"] = "c"

	cp.Labels["x"] = "z"
	if o.Facts["a"] != "b" || o.Labels["x"] != "y" {
		t.Fatal("copy shares mutable state")
	}
}

func TestTransientRetryReobservesAndIsBounded(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	transient := errors.New("temporary")
	reads, writes, waits := 0, 0, 0

	d := Driver{
		Lock: func(context.Context) (func(), error) { return func() {}, nil },
		Observe: func(context.Context, Goal) (Observation, error) {
			reads++
			return Observation{Selected: commandApply}, nil
		},
		Actions: []Action{
			{
				ID:        commandApply,
				RetrySafe: true,
				Run:       func(context.Context, *LabOperation) (Result, error) { writes++; return Result{}, transient },
			},
		},
		Retry:      func(err error) bool { return errors.Is(err, transient) },
		MaxRetries: 2,
		RetryDelay: time.Millisecond,
		Wait:       func(context.Context, time.Duration) error { waits++; return nil },
	}
	if err := d.Run(ctx, Up, "digest"); !errors.Is(err, transient) || reads != 3 || writes != 3 || waits != 2 {
		t.Fatalf("err=%v reads=%d writes=%d waits=%d", err, reads, writes, waits)
	}
}

func TestMeasurementRejected(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	called := false

	d := Driver{
		Lock:    func(context.Context) (func(), error) { return func() {}, nil },
		Observe: func(context.Context, Goal) (Observation, error) { return Observation{Selected: "burst"}, nil },
		Actions: []Action{
			{
				ID:          "burst",
				Measurement: true,
				Run:         func(context.Context, *LabOperation) (Result, error) { called = true; return Result{}, nil },
			},
		},
	}
	if err := d.Run(ctx, FixturePrepare, "digest"); err == nil || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}
