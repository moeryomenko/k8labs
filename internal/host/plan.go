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
		_, state, err := u.inspect(ctx)
		if err != nil {
			return reconcile.Observation{}, err
		}
		records, dirty, err := u.Journal.Read()
		if err != nil {
			return reconcile.Observation{}, err
		}
		if dirty {
			return reconcile.Observation{}, errors.New("host journal is dirty")
		}
		pending := false
		for i := range records {
			r := &records[i]
			if r.State != ownership.Verified && r.Cleanup != "verified" {
				pending = true
			}
		}
		if state.ActiveState == statusFailed {
			return reconcile.Observation{}, errors.New("failed unit requires recovery")
		}
		if state.ActiveState != statusActive || pending {
			return reconcile.Observation{Selected: string(u.Kind)}, nil
		}
		if u.Ready == nil {
			return reconcile.Observation{}, errors.New("missing readiness probe")
		}
		ready, err := u.Ready(ctx)
		if err != nil {
			return reconcile.Observation{}, err
		}
		if !ready {
			return reconcile.Observation{Selected: string(u.Kind)}, nil
		}
	}
	return reconcile.Observation{Done: true}, nil
}

func (p Plan) Actions() []reconcile.Action {
	return []reconcile.Action{p.Network.Action(), p.Agent.Action()}
}
