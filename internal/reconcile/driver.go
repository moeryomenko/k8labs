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

	graph, ids, retrySafe, err := buildActionGraph(d.Actions, &selected)
	if err != nil {
		return err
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

	state := &runState{
		driver:    d,
		goal:      goal,
		digest:    digest,
		selected:  &selected,
		ids:       ids,
		retrySafe: retrySafe,
		wait:      d.Wait,
	}
	if state.wait == nil {
		state.wait = waitTimer
	}

	return state.run(ctx, graph)
}

func buildActionGraph(
	actions []Action,
	selected *string,
) (graph r.Sequence[*LabOperation], ids, retrySafe map[string]bool, err error) {
	ids = map[string]bool{}
	retrySafe = map[string]bool{}
	graph = r.Sequence[*LabOperation]{}

	for _, a := range actions {
		if a.Measurement || a.ID == "" || a.Run == nil || ids[a.ID] {
			return nil, nil, nil, fmt.Errorf("invalid or duplicate action %q", a.ID)
		}

		ids[a.ID] = true
		retrySafe[a.ID] = a.RetrySafe
		action := a
		graph = append(
			graph,
			&r.IfThen[*LabOperation]{
				Name: "select-" + action.ID,
				If:   func(_ context.Context, op *LabOperation) bool { return *selected == action.ID },
				Then: &r.SyncReconciler[*LabOperation]{Name: action.ID, SyncWithResult: action.Run},
			},
		)
	}

	return graph, ids, retrySafe, nil
}

type runState struct {
	driver    Driver
	goal      Goal
	digest    string
	selected  *string
	ids       map[string]bool
	retrySafe map[string]bool
	wait      func(context.Context, time.Duration) error
	retries   int
	previous  *Observation
}

func (s *runState) run(ctx context.Context, graph r.Sequence[*LabOperation]) error {
	for {
		stop, err := s.step(ctx, graph)
		if err != nil {
			return err
		}

		if stop {
			return nil
		}
	}
}

func (s *runState) step(ctx context.Context, graph r.Sequence[*LabOperation]) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	obs, observed, err := s.observe(ctx)
	if err != nil {
		return false, err
	}

	if !observed {
		return false, nil
	}

	if obs.Done {
		return true, nil
	}

	if !s.ids[obs.Selected] {
		return false, fmt.Errorf("unknown selected action %q", obs.Selected)
	}

	if s.previous != nil && reflect.DeepEqual(*s.previous, obs) {
		return false, errors.New("reconciliation stalled without progress or wait")
	}

	return false, s.act(ctx, graph, obs)
}

func (s *runState) observe(ctx context.Context) (Observation, bool, error) {
	obs, err := s.driver.Observe(ctx, s.goal)
	if err != nil {
		if e := s.retry(ctx, err); e != nil {
			return Observation{}, false, e
		}

		s.previous = nil

		return Observation{}, false, nil
	}

	return obs, true, nil
}

func (s *runState) retry(ctx context.Context, err error) error {
	if s.driver.Retry == nil || !s.driver.Retry(err) || s.retries >= s.driver.MaxRetries || s.driver.RetryDelay <= 0 {
		return err
	}

	s.retries++

	return s.wait(ctx, s.driver.RetryDelay)
}

func (s *runState) act(ctx context.Context, graph r.Sequence[*LabOperation], obs Observation) error {
	facts := make(map[string]string, len(obs.Facts))
	maps.Copy(facts, obs.Facts)
	*s.selected = obs.Selected
	op := &LabOperation{Goal: s.goal, PlanDigest: s.digest, Facts: facts, Selected: obs.Selected}

	result, err := graph.Reconcile(r.WithStash(ctx), op)
	if err != nil {
		if !s.retrySafe[*s.selected] {
			return err
		}

		if e := s.retry(ctx, err); e != nil {
			return e
		}

		s.previous = nil

		return nil
	}

	s.retries = 0

	return s.handleResult(ctx, obs, result)
}

func (s *runState) handleResult(ctx context.Context, obs Observation, result Result) error {
	if result.RequeueAfter < 0 {
		return errors.New("negative requeue delay")
	}

	if result.RequeueAfter > 0 {
		if err := s.wait(ctx, result.RequeueAfter); err != nil {
			return err
		}

		s.previous = nil

		return nil
	}

	copyObs := obs
	if obs.Facts != nil {
		copyObs.Facts = make(map[string]string, len(obs.Facts))
		maps.Copy(copyObs.Facts, obs.Facts)
	}

	s.previous = &copyObs

	return nil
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
