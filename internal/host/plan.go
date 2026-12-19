package host

import (
	"context"
	"errors"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

// Plan selects k8netd before HostAgent from fresh probes. The driver invokes
// Observe while holding the relevant lease and runs at most one action.
type Plan struct {
	Network UnitAction
	Agent   UnitAction
}

func (p Plan) Observe(ctx context.Context, goal reconcile.Goal) (reconcile.Observation, error) {
	if goal != reconcile.Up || p.Network.Kind != K8netd || p.Agent.Kind != HostAgent {
		return reconcile.Observation{}, errors.New("invalid host goal or unit graph")
	}

	for _, u := range []*UnitAction{&p.Network, &p.Agent} {
		selected, err := observeHostUnit(ctx, u)
		if err != nil {
			return reconcile.Observation{}, err
		}

		if selected != "" {
			return reconcile.Observation{Selected: selected}, nil
		}
	}

	return reconcile.Observation{Done: true}, nil
}

func observeHostUnit(ctx context.Context, u *UnitAction) (string, error) {
	_, state, err := u.inspect(ctx)
	if err != nil {
		return "", err
	}

	records, dirty, err := u.Journal.Read()
	if err != nil {
		return "", err
	}

	if dirty {
		return "", errors.New("host journal is dirty")
	}

	pending := hasPendingHostRecord(records)

	if state.ActiveState == statusFailed {
		return "", errors.New("failed unit requires recovery")
	}

	if state.ActiveState != statusActive || pending {
		return string(u.Kind), nil
	}

	ready, err := unitReady(ctx, u)
	if err != nil {
		return "", err
	}

	if !ready {
		return string(u.Kind), nil
	}

	return "", nil
}

func hasPendingHostRecord(records []ownership.Record) bool {
	for i := range records {
		r := &records[i]
		if r.State != ownership.Verified && r.Cleanup != "verified" {
			return true
		}
	}

	return false
}

func unitReady(ctx context.Context, u *UnitAction) (bool, error) {
	if u.Ready == nil {
		return false, errors.New("missing readiness probe")
	}

	return u.Ready(ctx)
}

func (p Plan) Actions() []reconcile.Action {
	return []reconcile.Action{p.Network.Action(), p.Agent.Action()}
}
