package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

type UnitKind string

const (
	K8netd    UnitKind = "k8netd"
	HostAgent UnitKind = "host-agent"
)

func unitName(k UnitKind) (string, error) {
	switch k {
	case K8netd:
		return K8netdService, nil
	case HostAgent:
		return HostAgentService, nil
	default:
		return "", errors.New("unknown host unit")
	}
}

// UnitAction holds one unit-scoped journal and its explicit, freshly verified
// owner and dependency probes. Guard must block shared dependents before stop.
type UnitAction struct {
	Kind      UnitKind
	Key       string
	Expected  ownership.Identity
	Journal   ownership.Store
	Systemctl string
	Env       []string
	Run       Runner
	Owner     func(context.Context) (ownership.Identity, error)
	Read      func(context.Context) (ServiceState, error)
	Ready     func(context.Context) (bool, error)
	Guard     func(context.Context, bool) error
	Fence     func(context.Context) error
}

func (u UnitAction) inspect(ctx context.Context) (ownership.Identity, ServiceState, error) {
	var (
		zero  ownership.Identity
		state ServiceState
	)
	if u.Owner == nil || u.Read == nil {
		return zero, state, errors.New("missing host probes")
	}

	id, err := u.Owner(ctx)
	if err != nil {
		return zero, state, err
	}

	if err := u.Expected.Match(id); err != nil {
		return zero, state, err
	}

	state, err = u.Read(ctx)
	if err != nil {
		return zero, state, err
	}

	if state.LoadState != "loaded" {
		return zero, state, errors.New("unit not loaded")
	}

	switch state.ActiveState {
	case statusActive, inactiveState, statusFailed, "activating":
	default:
		return zero, state, errors.New("unknown unit state")
	}

	return id, state, nil
}

func (u UnitAction) command(ctx context.Context, start bool) error {
	unit, err := unitName(u.Kind)
	if err != nil {
		return err
	}

	if u.Run == nil || u.Guard == nil {
		return errors.New("missing host writer guard")
	}

	if err := u.Guard(ctx, start); err != nil {
		return err
	}

	verb := "stop"
	if start {
		verb = "start"
	}

	result, err := u.Run(
		ctx,
		execx.Request{Path: u.Systemctl, Args: []string{"--user", verb, "--", unit}, Env: u.Env, OutputLimit: 4096},
	)
	if err != nil {
		return err
	}

	if result.ExitCode != 0 {
		return errors.New("systemctl failed")
	}

	return nil
}

// Action can be placed in the guarded graph. An active but unready unit waits;
// it cannot fall through to a dependent action in the same pass.
func (u UnitAction) Action() reconcile.Action {
	return reconcile.Action{
		ID:        string(u.Kind),
		RetrySafe: true,
		Run:       func(ctx context.Context, _ *reconcile.LabOperation) (reconcile.Result, error) { return u.step(ctx) },
	}
}

func (u UnitAction) step(ctx context.Context) (reconcile.Result, error) {
	if _, err := unitName(u.Kind); err != nil {
		return reconcile.Result{}, err
	}

	if u.Key == "" || u.Ready == nil {
		return reconcile.Result{}, errors.New("missing host operation inputs")
	}

	_, state, err := u.inspect(ctx)
	if err != nil {
		return reconcile.Result{}, err
	}

	if state.ActiveState == statusFailed {
		return reconcile.Result{}, errors.New("unit is failed; explicit recovery required")
	}

	if state.ActiveState == "activating" {
		return reconcile.Result{RequeueAfter: time.Second}, nil
	}

	if state.ActiveState == statusActive {
		ready, e := u.Ready(ctx)
		if e != nil {
			return reconcile.Result{}, e
		}

		if !ready {
			return reconcile.Result{RequeueAfter: time.Second}, nil
		}
	}

	record := ownership.Record{
		Key:           u.Key,
		Action:        "host/" + string(u.Kind),
		Owner:         u.Expected,
		Before:        json.RawMessage(`{"state":"inactive"}`),
		Preconditions: json.RawMessage(`{"state":"active"}`),
	}

	return executeUnitEffect(&u, ctx, record)
}

func executeUnitEffect(u *UnitAction, ctx context.Context, record ownership.Record) (reconcile.Result, error) {
	effect := reconcile.OwnedEffect{
		Journal: u.Journal,
		Record:  record,
		Inspect: func(ctx context.Context) (ownership.Identity, bool, json.RawMessage, error) {
			id, state, e := u.inspect(ctx)
			if e != nil {
				return id, false, nil, e
			}

			if state.ActiveState != statusActive {
				return id, false, json.RawMessage(`{"state":"inactive"}`), nil
			}

			ready, e := u.Ready(ctx)

			return id, ready, json.RawMessage(`{"state":"active"}`), e
		},
		Apply: func(ctx context.Context, _ string) (json.RawMessage, error) {
			_, state, e := u.inspect(ctx)
			if e != nil {
				return nil, e
			}

			if state.ActiveState != inactiveState {
				return nil, errors.New("unit precondition changed")
			}

			if e := u.command(ctx, true); e != nil {
				return nil, e
			}

			return json.RawMessage(`{"started":true}`), nil
		},
	}

	done, err := effect.Step(ctx)
	if err != nil {
		return reconcile.Result{}, err
	}

	if !done {
		return reconcile.Result{RequeueAfter: time.Second}, nil
	}

	return reconcile.Result{}, nil
}

// Restore reverts only an operation recorded as starting this unit. It checks
// ownership and the caller-provided dependency guard before stopping it.
func (u UnitAction) Restore(ctx context.Context) error {
	return u.Journal.Recover(ctx, unitRecovery{u})
}

type unitRecovery struct{ u UnitAction }

func (r unitRecovery) Fence(ctx context.Context) error {
	if r.u.Fence == nil {
		return errors.New("missing host fence")
	}

	return r.u.Fence(ctx)
}

func (r unitRecovery) Inspect(
	ctx context.Context,
	rec ownership.Record,
) (owner ownership.Identity, complete bool, observed json.RawMessage, resultErr error) {
	if rec.Action != "host/"+string(r.u.Kind) || string(rec.Before) != `{"state":"inactive"}` {
		return ownership.Identity{}, false, nil, errors.New("unexpected host recovery record")
	}

	id, state, err := r.u.inspect(ctx)
	if err != nil {
		return id, false, nil, err
	}

	if state.ActiveState != statusActive && state.ActiveState != inactiveState {
		return id, false, nil, errors.New("unit transition uncertain")
	}

	active := state.ActiveState == statusActive

	return id, !active, json.RawMessage(fmt.Sprintf(`{"state":%q}`, state.ActiveState)), nil
}

func (r unitRecovery) Restore(ctx context.Context, rec ownership.Record, _ string) error {
	_, state, err := r.u.inspect(ctx)
	if err != nil {
		return err
	}

	if state.ActiveState != statusActive {
		return errors.New("unit changed during restore")
	}

	return r.u.command(ctx, false)
}
