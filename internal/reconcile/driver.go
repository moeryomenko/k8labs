// Package reconcile runs local, guarded reconciler.io graphs without a manager.
package reconcile

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	r "reconciler.io/runtime/reconcilers"
	"reconciler.io/runtime/validation"
)

type Goal string

const (
	Up             Goal = "up"
	Down           Goal = "down"
	Shutdown       Goal = "shutdown"
	Restore        Goal = "restore"
	Recover        Goal = "recover"
	FixturePrepare Goal = "fixture-prepare"
	FixtureRestore Goal = "fixture-restore"
)

// LabOperation is an in-process object, never submitted to an API server.
type LabOperation struct {
	metav1.TypeMeta
	metav1.ObjectMeta
	Goal       Goal
	PlanDigest string
	Facts      map[string]string
	Selected   string
}

func (o *LabOperation) DeepCopyObject() runtime.Object {
	if o == nil {
		return nil
	}
	out := *o
	o.DeepCopyInto(&out.ObjectMeta)
	if o.Facts != nil {
		out.Facts = make(map[string]string, len(o.Facts))
		maps.Copy(out.Facts, o.Facts)
	}
	return &out
}

type Result = r.Result

// Observation must be built from fresh reads while the lease is held. Done is
// true only when the goal itself has been observed, not when a write succeeds.
type Observation struct {
	Done     bool
	Selected string
	Facts    map[string]string
}

// Action is only for convergent fixture and lifecycle operations. Measurements
// must execute outside reconciliation and cannot be submitted as actions.
type Action struct {
	Measurement bool
	// RetrySafe requires a durable idempotency key and postcondition inspection.
	RetrySafe bool
	ID        string
	Run       func(context.Context, *LabOperation) (Result, error)
}
type Driver struct {
	Observe func(context.Context, Goal) (Observation, error)
	Actions []Action
	// Wait may be injected by simulations; it must honor cancellation.
	Wait func(context.Context, time.Duration) error
	// Retry classifies transient errors; retries always re-observe first.
	Retry      func(error) bool
	MaxRetries int
	RetryDelay time.Duration
	// Lock acquires the required lease and returns its release function.
	Lock func(context.Context) (func(), error)
}

// Run holds the lease across observation and mutation. Callers must provide a
// deadline. Action implementations own durable intent, identity validation,
// and postcondition recording; do not attach unguarded live writers here.
func (d Driver) Run(ctx context.Context, goal Goal, digest string) error {
	if err := validateReconcileRun(&d, ctx, goal, digest); err != nil {
		return err
	}
	selected := ""
	ids := map[string]bool{}
	retrySafe := map[string]bool{}
	graph := r.Sequence[*LabOperation]{}
	for _, a := range d.Actions {
		if a.Measurement || a.ID == "" || a.Run == nil || ids[a.ID] {
			return fmt.Errorf("invalid or duplicate action %q", a.ID)
		}
		ids[a.ID] = true
		retrySafe[a.ID] = a.RetrySafe
		action := a
		graph = append(
			graph,
			&r.IfThen[*LabOperation]{
				Name: "select-" + action.ID,
				If:   func(_ context.Context, op *LabOperation) bool { return selected == action.ID },
				Then: &r.SyncReconciler[*LabOperation]{Name: action.ID, SyncWithResult: action.Run},
			},
		)
	}
	if err := graph.Validate(validation.WithRecursive(ctx)); err != nil {
		return fmt.Errorf("validate graph: %w", err)
	}
	release, err := d.Lock(ctx)
	if err != nil {
		return err
	}
	if release == nil {
		return errors.New("lease has no release function")
	}
	defer release()
	var previous *Observation
	retries := 0
	wait := d.Wait
	if wait == nil {
		wait = waitTimer
	}
	retry := func(err error) error {
		if d.Retry == nil || !d.Retry(err) || retries >= d.MaxRetries || d.RetryDelay <= 0 {
			return err
		}
		retries++
		return wait(ctx, d.RetryDelay)
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		obs, err := d.Observe(ctx, goal)
		if err != nil {
			if e := retry(err); e != nil {
				return e
			}
			previous = nil
			continue
		}
		if obs.Done {
			return nil
		}
		if !ids[obs.Selected] {
			return fmt.Errorf("unknown selected action %q", obs.Selected)
		}
		if previous != nil && reflect.DeepEqual(*previous, obs) {
			return errors.New("reconciliation stalled without progress or wait")
		}
		facts := make(map[string]string, len(obs.Facts))
		maps.Copy(facts, obs.Facts)
		selected = obs.Selected
		op := &LabOperation{Goal: goal, PlanDigest: digest, Facts: facts, Selected: obs.Selected}
		result, err := graph.Reconcile(r.WithStash(ctx), op)
		if err != nil {
			if !retrySafe[selected] {
				return err
			}
			if e := retry(err); e != nil {
				return e
			}
			previous = nil
			continue
		}
		retries = 0
		if result.RequeueAfter < 0 {
			return errors.New("negative requeue delay")
		}
		if result.RequeueAfter > 0 {
			if err := wait(ctx, result.RequeueAfter); err != nil {
				return err
			}
			previous = nil
		} else {
			copyObs := obs
			if obs.Facts != nil {
				copyObs.Facts = make(map[string]string, len(obs.Facts))
				maps.Copy(copyObs.Facts, obs.Facts)
			}
			previous = &copyObs
		}
	}
}

func validateReconcileRun(d *Driver, ctx context.Context, goal Goal, digest string) error {
	switch goal {
	case Up, Down, Shutdown, Restore, Recover, FixturePrepare, FixtureRestore:
	default:
		return fmt.Errorf("unknown goal %q", goal)
	}
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("reconciliation requires a deadline")
	}
	if digest == "" || d.Observe == nil || d.Lock == nil {
		return errors.New("missing digest, observer, or lease")
	}
	return nil
}

func waitTimer(ctx context.Context, delay time.Duration) error {
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
