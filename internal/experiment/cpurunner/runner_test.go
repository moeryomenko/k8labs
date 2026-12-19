package cpurunner

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"
)

type fake struct {
	calls     []string
	fail      string
	cancel    context.CancelFunc
	cancelAt  string
	published Result
	evidence  *Evidence
}

func (f *fake) Preflight(context.Context, Request) error {
	f.calls = append(f.calls, commandPreflight)
	if f.cancelAt == commandPreflight {
		f.cancel()
	}

	if f.fail == commandPreflight {
		return errors.New("blocked")
	}

	return nil
}

func (f *fake) Reserve(context.Context, Request) (Reservation, error) {
	f.calls = append(f.calls, commandReserve)
	if f.cancelAt == commandReserve {
		f.cancel()
	}

	return Reservation{ID: "op"}, nil
}

func (f *fake) Create(_ context.Context, r Request, _ Reservation) (Target, error) {
	f.calls = append(f.calls, commandCreate)
	if f.cancelAt == commandCreate {
		f.cancel()
	}

	if f.fail == commandCreate {
		return Target{}, errors.New("lost response")
	}

	return Target{UID: "uid", Node: r.Node, CellID: r.CellID}, nil
}

func (f *fake) Measure(_ context.Context, r Request, _ Reservation, t Target) (Evidence, error) {
	f.calls = append(f.calls, commandMeasure)
	if f.cancel != nil && (f.cancelAt == "" || f.cancelAt == commandMeasure) {
		f.cancel()
	}

	uid := t.UID
	if f.fail == "identity" {
		uid = "other"
	}

	return Evidence{UID: uid, Node: r.Node, CellID: r.CellID, Payload: []byte("data")}, nil
}

func (f *fake) Cleanup(ctx context.Context, _ Request, _ Reservation) (bool, error) {
	f.calls = append(f.calls, commandCleanup)
	if f.cancelAt == commandCleanup {
		f.cancel()
	}

	if f.fail == "cleanup-timeout" {
		<-ctx.Done()
		return true, nil
	}

	if ctx.Err() != nil {
		return false, ctx.Err()
	}

	return f.fail != commandCleanup, nil
}

func TestCancellationBetweenTransitions(t *testing.T) {
	req := Request{RunID: "r", BlockID: "b", CellID: "solo-cpu-bound-fit", Node: "n"}

	for _, tc := range []struct {
		stage string
		calls []string
	}{
		{commandPreflight, []string{commandPreflight}},
		{commandReserve, []string{commandPreflight, commandReserve, commandCleanup, commandPublish}},
		{commandCreate, []string{commandPreflight, commandReserve, commandCreate, commandCleanup, commandPublish}},
		{commandMeasure, []string{commandPreflight, commandReserve, commandCreate, commandMeasure, commandCleanup, commandPublish}},
		{commandCleanup, []string{commandPreflight, commandReserve, commandCreate, commandMeasure, commandCleanup, commandPublish}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			f := &fake{cancel: cancel, cancelAt: tc.stage}

			result, err := Run(ctx, req, f)
			if err == nil || result.Status == statusComplete || f.published.Status == statusComplete || f.evidence != nil ||
				!reflect.DeepEqual(f.calls, tc.calls) {
				t.Fatalf("result=%+v published=%+v err=%v calls=%v", result, f.published, err, f.calls)
			}
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	f := &fake{fail: "cleanup-timeout"}

	result, err := run(ctx, req, f, time.Millisecond)
	if err == nil || result.Status == statusComplete || f.published.Status == statusComplete || f.evidence != nil {
		t.Fatalf("expired cleanup accepted: %+v %+v %v", result, f.published, err)
	}
}

func (f *fake) Publish(_ context.Context, _ Request, _ Reservation, r Result, e *Evidence) error {
	f.calls = append(f.calls, commandPublish)
	if f.fail == commandPublish {
		return errors.New("publication failed")
	}

	f.published = r
	f.evidence = e

	return nil
}

func TestGuardedCellLifecycle(t *testing.T) {
	req := Request{RunID: "r", BlockID: "b", CellID: "solo-cpu-bound-fit", Node: "n"}

	for _, tc := range []struct {
		name, fail      string
		cancel, success bool
		calls           []string
	}{
		{"success", "", false, true, []string{commandPreflight, commandReserve, commandCreate, commandMeasure, commandCleanup, commandPublish}},
		{commandPreflight, commandPreflight, false, false, []string{commandPreflight}},
		{"lost response", commandCreate, false, false, []string{commandPreflight, commandReserve, commandCreate, commandCleanup, commandPublish}},
		{"wrong identity", "identity", false, false, []string{commandPreflight, commandReserve, commandCreate, commandMeasure, commandCleanup, commandPublish}},
		{"cleanup unverified", commandCleanup, false, false, []string{commandPreflight, commandReserve, commandCreate, commandMeasure, commandCleanup, commandPublish}},
		{"cancelled", "", true, false, []string{commandPreflight, commandReserve, commandCreate, commandMeasure, commandCleanup, commandPublish}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			f := &fake{fail: tc.fail}
			if tc.cancel {
				f.cancel = cancel
			}

			result, err := Run(ctx, req, f)
			if (err == nil) != tc.success || (result.Status == statusComplete) != tc.success ||
				!reflect.DeepEqual(f.calls, tc.calls) {
				t.Fatalf("result=%+v err=%v calls=%v", result, err, f.calls)
			}

			if tc.success && (f.evidence == nil || result.Qualification != "unqualified") {
				t.Fatal("missing unqualified evidence")
			}

			if !tc.success && f.evidence != nil {
				t.Fatal("failed cell published evidence")
			}
		})
	}

	f := &fake{}
	if _, err := Run(context.Background(), req, f); err == nil || len(f.calls) != 0 {
		t.Fatal("accepted unbounded context")
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	f = &fake{fail: commandPublish}

	result, err := Run(ctx, req, f)
	if err == nil || result.Status == statusComplete || f.evidence != nil {
		t.Fatalf("publication failure accepted: %+v %v", result, err)
	}
}
