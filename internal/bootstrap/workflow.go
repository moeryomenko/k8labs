package bootstrap

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Backend represents a qualified target. Check must verify the selected
// cluster identity, ownership, active fence, locked artifacts and fresh
// observations before every step. Provider must apply the full verified
// release tree with the supplied patched deployment, webhooks and release
// kustomization; those fragments are not a complete release by themselves.
// The fence remains held through failure reconciliation. Secret bytes passed
// to Credentials must not be logged. All methods must honor context cancellation.
type Backend interface {
	Check(context.Context, Prepared) error
	DNS(context.Context, string) error
	CertManager(context.Context) error
	WaitCertManager(context.Context) error
	Core(context.Context, []byte) error
	Credentials(context.Context, [][]byte) error
	Provider(context.Context, ReleaseTree) error
	Policy(context.Context, []byte) error
	WaitManagement(context.Context) error
}

// Run sequences a prepared bootstrap through an explicitly supplied backend.
// This package registers no live backend. An uncertain reply stops the sequence;
// callers must reconcile the previous step before any retry.
func Run(ctx context.Context, plan Prepared, backend Backend) error {
	if err := validateBootstrapPlan(plan, backend); err != nil {
		return err
	}

	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return errors.New("bootstrap requires a future deadline")
	}

	if _, err := BindReleaseTree(ctx, plan, plan.ReleaseTree); err != nil {
		return fmt.Errorf("release tree: %w", err)
	}

	return executeBootstrapSteps(ctx, plan, backend, bootstrapSteps(plan, backend))
}

func validateBootstrapPlan(plan Prepared, backend Backend) error {
	if backend == nil || !completeBootstrapPlan(plan) {
		return errors.New("qualified backend and complete bootstrap plan required")
	}

	if plan.fingerprint == "" || preparedFingerprint(plan) != plan.fingerprint {
		return errors.New("bootstrap plan changed after preparation")
	}

	return nil
}

func completeBootstrapPlan(plan Prepared) bool {
	return len(plan.CoreComponents) != 0 && len(plan.ProviderDeployment) != 0 &&
		len(plan.ProviderWebhooks) != 0 && len(plan.ProviderRelease) != 0 &&
		plan.ReleaseTree.Root != "" && plan.ReleaseTree.Kustomization != "" &&
		len(plan.NetworkPolicy) != 0 && plan.Corefile != "" && len(plan.Secrets) == 4
}

type bootstrapStep struct {
	name string
	run  func(context.Context) error
}

func bootstrapSteps(plan Prepared, backend Backend) []bootstrapStep {
	return []bootstrapStep{
		{"dns", func(ctx context.Context) error { return backend.DNS(ctx, plan.Corefile) }},
		{"cert-manager", backend.CertManager},
		{"cert-manager readiness", backend.WaitCertManager},
		{"core", func(ctx context.Context) error { return backend.Core(ctx, plan.CoreComponents) }},
		{"credentials", func(ctx context.Context) error { return backend.Credentials(ctx, plan.Secrets) }},
		{"provider", func(ctx context.Context) error {
			if _, err := BindReleaseTree(ctx, plan, plan.ReleaseTree); err != nil {
				return err
			}

			return backend.Provider(ctx, plan.ReleaseTree)
		}},
		{"policy", func(ctx context.Context) error { return backend.Policy(ctx, plan.NetworkPolicy) }},
		{"management readiness", backend.WaitManagement},
	}
}

func executeBootstrapSteps(ctx context.Context, plan Prepared, backend Backend, steps []bootstrapStep) error {
	for _, step := range steps {
		if err := executeBootstrapStep(ctx, plan, backend, step); err != nil {
			return err
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := backend.Check(ctx, plan); err != nil {
		return fmt.Errorf("final precondition: %w", err)
	}

	return nil
}

func executeBootstrapStep(ctx context.Context, plan Prepared, backend Backend, step bootstrapStep) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if preparedFingerprint(plan) != plan.fingerprint {
		return errors.New("bootstrap plan changed during execution")
	}

	if err := backend.Check(ctx, plan); err != nil {
		return fmt.Errorf("%s precondition: %w", step.name, err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if preparedFingerprint(plan) != plan.fingerprint {
		return errors.New("bootstrap plan changed during execution")
	}

	if err := step.run(ctx); err != nil {
		return fmt.Errorf("%s: %w", step.name, err)
	}

	return nil
}
