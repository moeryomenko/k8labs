package kube

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/moeryomenko/k8labs/internal/reconcile"
)

type StageState string

const (
	StageUnknown StageState = "unknown"
	StageMissing StageState = "missing"
	StageWaiting StageState = "waiting"
	StageReady   StageState = "ready"
)

type BootstrapFacts struct{ Kind, API, CertManager, CAPI, CAPH, Webhooks, Workload StageState }

// Bootstrap reads local and management/workload facts under the driver lease.
// VerifyInventory must reject unknown or foreign ownership; the effect actions
// must persist intent and validate identities before any write.
type Bootstrap struct {
	VerifyInventory                                                          func(context.Context) error
	Inspect                                                                  func(context.Context) (BootstrapFacts, error)
	EnsureKind, InstallCertManager, InstallCAPI, InstallCAPH, EnsureWorkload reconcile.Action
}

const (
	EnsureKindID         = "ensure-kind"
	WaitKindID           = "wait-kind"
	WaitAPIID            = "wait-api"
	InstallCertManagerID = "install-cert-manager"
	WaitCertManagerID    = "wait-cert-manager"
	InstallCAPIID        = "install-capi"
	WaitCAPIID           = "wait-capi"
	InstallCAPHID        = "install-caph"
	WaitCAPHID           = "wait-caph"
	WaitWebhooksID       = "wait-webhooks"
	EnsureWorkloadID     = "ensure-workload"
	WaitWorkloadID       = "wait-workload"
)

func (b Bootstrap) Observe(ctx context.Context, goal reconcile.Goal) (reconcile.Observation, error) {
	if goal != reconcile.Up || b.VerifyInventory == nil || b.Inspect == nil {
		return reconcile.Observation{}, errors.New("invalid bootstrap inputs")
	}

	if err := b.VerifyInventory(ctx); err != nil {
		return reconcile.Observation{}, err
	}

	facts, err := b.Inspect(ctx)
	if err != nil {
		return reconcile.Observation{}, err
	}

	return nextBootstrapStep(facts)
}

func nextBootstrapStep(facts BootstrapFacts) (reconcile.Observation, error) {
	return selectBootstrapStep(facts, false)
}

func selectBootstrapStep(facts BootstrapFacts, managementOnly bool) (reconcile.Observation, error) {
	stages := []struct {
		name         string
		state        StageState
		ensure, wait string
	}{{"kind", facts.Kind, EnsureKindID, WaitKindID}, {"api", facts.API, "", WaitAPIID}, {"cert-manager", facts.CertManager, InstallCertManagerID, WaitCertManagerID}, {"capi", facts.CAPI, InstallCAPIID, WaitCAPIID}, {"caph", facts.CAPH, InstallCAPHID, WaitCAPHID}, {"webhooks", facts.Webhooks, "", WaitWebhooksID}, {"workload", facts.Workload, EnsureWorkloadID, WaitWorkloadID}}
	if managementOnly {
		stages = stages[:len(stages)-1]
	}

	for _, s := range stages {
		switch s.state {
		case StageReady:
			continue
		case StageMissing:
			if s.ensure != "" {
				return reconcile.Observation{Selected: s.ensure}, nil
			}

			return reconcile.Observation{Selected: s.wait}, nil
		case StageWaiting:
			return reconcile.Observation{Selected: s.wait}, nil
		default:
			return reconcile.Observation{}, fmt.Errorf("unknown %s state", s.name)
		}
	}

	return reconcile.Observation{Done: true}, nil
}

func waitAction(id string) reconcile.Action {
	return reconcile.Action{ID: id, Run: func(context.Context, *reconcile.LabOperation) (reconcile.Result, error) {
		return reconcile.Result{RequeueAfter: time.Second}, nil
	}}
}

// Actions validates the named effect adapters before building the graph.
func (b Bootstrap) Actions() ([]reconcile.Action, error) {
	effects := []struct {
		want   string
		action reconcile.Action
	}{{EnsureKindID, b.EnsureKind}, {InstallCertManagerID, b.InstallCertManager}, {InstallCAPIID, b.InstallCAPI}, {InstallCAPHID, b.InstallCAPH}, {EnsureWorkloadID, b.EnsureWorkload}}
	out := make([]reconcile.Action, 0, 12)

	for _, e := range effects {
		if e.action.ID != e.want || e.action.Run == nil || e.action.Measurement {
			return nil, fmt.Errorf("invalid %s adapter", e.want)
		}

		out = append(out, e.action)
	}

	for _, id := range []string{WaitKindID, WaitAPIID, WaitCertManagerID, WaitCAPIID, WaitCAPHID, WaitWebhooksID, WaitWorkloadID} {
		out = append(out, waitAction(id))
	}

	return out, nil
}
