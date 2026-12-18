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
	f.calls = append(f.calls, "preflight")
	if f.cancelAt == "preflight" {
		f.cancel()
	}
	if f.fail == "preflight" {
		return errors.New("blocked")
	}
	return nil
}
func (f *fake) Reserve(context.Context, Request) (Reservation, error) {
	f.calls = append(f.calls, "reserve")
	if f.cancelAt == "reserve" {
		f.cancel()
	}
	return Reservation{ID: "op"}, nil
}
func (f *fake) Create(_ context.Context, r Request, _ Reservation) (Target, error) {
	f.calls = append(f.calls, "create")
	if f.cancelAt == "create" {
		f.cancel()
	}
	if f.fail == "create" {
		return Target{}, errors.New("lost response")
	}
	return Target{UID: "uid", Node: r.Node, CellID: r.CellID}, nil
}
func (f *fake) Measure(_ context.Context, r Request, _ Reservation, t Target) (Evidence, error) {
	f.calls = append(f.calls, "measure")
	if f.cancel != nil && (f.cancelAt == "" || f.cancelAt == "measure") {
		f.cancel()
	}
	uid := t.UID
	if f.fail == "identity" {
		uid = "other"
	}
	return Evidence{UID: uid, Node: r.Node, CellID: r.CellID, Payload: []byte("data")}, nil
}
func (f *fake) Cleanup(ctx context.Context, _ Request, _ Reservation) (bool, error) {
	f.calls = append(f.calls, "cleanup")
	if f.cancelAt == "cleanup" {
		f.cancel()
	}
	if f.fail == "cleanup-timeout" {
		<-ctx.Done()
		return true, nil
	}
	if ctx.Err() != nil {
		return false, ctx.Err()
	}
	return f.fail != "cleanup", nil
}

func TestCancellationBetweenTransitions(t *testing.T) {
	req := Request{RunID: "r", BlockID: "b", CellID: "solo-cpu-bound-fit", Node: "n"}
	for _, tc := range []struct {
		stage string
		calls []string
	}{
		{"preflight", []string{"preflight"}},
		{"reserve", []string{"preflight", "reserve", "cleanup", "publish"}},
		{"create", []string{"preflight", "reserve", "create", "cleanup", "publish"}},
		{"measure", []string{"preflight", "reserve", "create", "measure", "cleanup", "publish"}},
		{"cleanup", []string{"preflight", "reserve", "create", "measure", "cleanup", "publish"}},
	} {
		t.Run(tc.stage, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			f := &fake{cancel: cancel, cancelAt: tc.stage}
			result, err := Run(ctx, req, f)
			if err == nil || result.Status == "complete" || f.published.Status == "complete" || f.evidence != nil || !reflect.DeepEqual(f.calls, tc.calls) {
				t.Fatalf("result=%+v published=%+v err=%v calls=%v", result, f.published, err, f.calls)
			}
		})
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	f := &fake{fail: "cleanup-timeout"}
	result, err := run(ctx, req, f, time.Millisecond)
	if err == nil || result.Status == "complete" || f.published.Status == "complete" || f.evidence != nil {
		t.Fatalf("expired cleanup accepted: %+v %+v %v", result, f.published, err)
	}
}
func (f *fake) Publish(_ context.Context, _ Request, _ Reservation, r Result, e *Evidence) error {
	f.calls = append(f.calls, "publish")
	if f.fail == "publish" {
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
		{"success", "", false, true, []string{"preflight", "reserve", "create", "measure", "cleanup", "publish"}},
		{"preflight", "preflight", false, false, []string{"preflight"}},
		{"lost response", "create", false, false, []string{"preflight", "reserve", "create", "cleanup", "publish"}},
		{"wrong identity", "identity", false, false, []string{"preflight", "reserve", "create", "measure", "cleanup", "publish"}},
		{"cleanup unverified", "cleanup", false, false, []string{"preflight", "reserve", "create", "measure", "cleanup", "publish"}},
		{"cancelled", "", true, false, []string{"preflight", "reserve", "create", "measure", "cleanup", "publish"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			f := &fake{fail: tc.fail}
			if tc.cancel {
				f.cancel = cancel
			}
			result, err := Run(ctx, req, f)
			if (err == nil) != tc.success || (result.Status == "complete") != tc.success || !reflect.DeepEqual(f.calls, tc.calls) {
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
	f = &fake{fail: "publish"}
	result, err := Run(ctx, req, f)
	if err == nil || result.Status == "complete" || f.evidence != nil {
		t.Fatalf("publication failure accepted: %+v %v", result, err)
	}
}
