// Package reconcilecontract tests the direct reconciler.io invocation pattern.
// All effects are in-memory. No kubeconfig, cluster, CRD or manager is required.
package reconcilecontract

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	r "reconciler.io/runtime/reconcilers"
	"reconciler.io/runtime/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// operation models one local pass. A fresh value is derived on every pass.
// The immutable selected action must never be read from untrusted input.
type operation struct {
	metav1.TypeMeta
	metav1.ObjectMeta
	Selected string
	Ready    bool
}

var _ client.Object = (*operation)(nil)

func (o *operation) DeepCopyObject() runtime.Object {
	if o == nil {
		return nil
	}

	out := *o
	o.DeepCopyInto(&out.ObjectMeta)

	return &out
}

type (
	step  = r.SyncReconciler[*operation]
	graph = r.Sequence[*operation]
)

func pass(t *testing.T, g *graph, o *operation) (r.Result, error) {
	t.Helper()

	ctx := r.WithStash(t.Context())
	if err := g.Validate(validation.WithRecursive(ctx)); err != nil {
		t.Fatal(err)
	}

	return g.Reconcile(ctx, o)
}

// This characterizes upstream behavior. It intentionally lacks a guard.
func TestRequeueDoesNotStopSequence(t *testing.T) {
	second := false
	g := &graph{
		&step{Name: commandWait, SyncWithResult: func(context.Context, *operation) (r.Result, error) {
			return r.Result{RequeueAfter: time.Second}, nil
		}},
		&step{Name: "observe", Sync: func(context.Context, *operation) error {
			second = true
			return nil
		}},
	}

	result, err := pass(t, g, &operation{})
	if err != nil || !second || result.RequeueAfter != time.Second {
		t.Fatalf("unexpected sequence semantics: second=%v result=%+v err=%v", second, result, err)
	}
}

func only(name string, fn func(context.Context, *operation) (r.Result, error)) r.SubReconciler[*operation] {
	return &r.IfThen[*operation]{
		Name: "select-" + name,
		If: func(_ context.Context, op *operation) bool {
			return op.Selected == name
		},
		Then: &step{Name: name, SyncWithResult: fn},
	}
}

// "apply" represents an idempotent desired-state write. A later pass must
// observe the real state, even after an apparently successful write.
func TestOneEligibleStepPerPass(t *testing.T) {
	var calls []string

	g := &graph{
		only(commandWait, func(context.Context, *operation) (r.Result, error) {
			calls = append(calls, commandWait)
			return r.Result{RequeueAfter: time.Second}, nil
		}),
		only(commandApply, func(_ context.Context, op *operation) (r.Result, error) {
			if !op.Ready {
				return r.Result{}, errors.New("stale prerequisite")
			}

			calls = append(calls, commandApply)

			return r.Result{RequeueAfter: time.Second}, nil
		}),
	}
	for _, tc := range []struct {
		selected string
		ready    bool
		wantWait time.Duration
	}{
		{commandWait, false, time.Second},
		{commandWait, false, time.Second},
		{commandApply, true, time.Second},
		{"complete", true, 0},
	} {
		result, err := pass(t, g, &operation{Selected: tc.selected, Ready: tc.ready})
		if err != nil || result.RequeueAfter != tc.wantWait {
			t.Fatalf("pass %s: result=%+v err=%v", tc.selected, result, err)
		}
	}

	if !reflect.DeepEqual(calls, []string{commandWait, commandWait, commandApply}) {
		t.Fatalf("unexpected operations %v", calls)
	}

	if _, err := pass(t, g, &operation{Selected: commandApply}); err == nil || len(calls) != 3 {
		t.Fatalf("a stale action may not mutate: calls=%v err=%v", calls, err)
	}
}

func TestErrorStopsSequence(t *testing.T) {
	conflict := errors.New("foreign owner")

	g := &graph{
		&step{Name: "check-owner", Sync: func(context.Context, *operation) error {
			return conflict
		}},
		&step{Name: "write", Sync: func(context.Context, *operation) error {
			t.Fatal("mutation after conflict")
			return nil
		}},
	}
	if _, err := pass(t, g, &operation{}); !errors.Is(err, conflict) {
		t.Fatalf("expected ownership error, got %v", err)
	}
}

func TestDownIsExplicitIntent(t *testing.T) {
	var synced, finalized bool

	g := &graph{&step{
		Name: "snapshot-before-stop",
		Sync: func(context.Context, *operation) error {
			synced = true
			return nil
		},
		Finalize: func(context.Context, *operation) error {
			finalized = true
			return nil
		},
	}}

	_, err := pass(t, g, &operation{Selected: "down"})
	if err != nil || !synced || finalized {
		t.Fatalf("down: sync=%v finalize=%v err=%v", synced, finalized, err)
	}
}

func TestValidateNestedStepBeforeExecution(t *testing.T) {
	g := &graph{&r.IfThen[*operation]{
		If:   func(context.Context, *operation) bool { return false },
		Then: &step{Name: "missing-sync"},
	}}
	if err := g.Validate(validation.WithRecursive(t.Context())); err == nil {
		t.Fatal("expected invalid nested step to fail recursive validation")
	}
}
