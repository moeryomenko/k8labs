//go:build linux

package hostagent

import (
	"context"
	"errors"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

// ConvergencePhases connects a prepared, fenced installation to the observed
// host identity and authenticated health check. ObserveOwner must inspect
// the actual host and network identity. Healthy must distinguish a stopped
// service from an unexpected identity or invalid authentication.
func (p *PreparedInstall) ConvergencePhases(
	observeOwner func(context.Context) (ownership.Identity, error),
	healthy func(context.Context) (bool, error),
	runner *ExecSystemdRunner,
) (install, start HostPhase, err error) {
	if p == nil || p.backend == nil || observeOwner == nil || healthy == nil {
		return HostPhase{}, HostPhase{}, errors.New("prepared install, owner observation and authenticated health required")
	}

	startBackend, err := NewOwnedSystemdStartBackend(
		runner, publishedInstallGuard{p}, p.report.UnitPath, p.backend.inputs.Quadlet.RuntimeDir,
	)
	if err != nil {
		return HostPhase{}, HostPhase{}, err
	}

	install = HostPhase{
		Observe: observeOwnedPhase(observeOwner, p.ObserveInstall),
		Apply: func(ctx context.Context) error {
			_, err := p.Install(ctx)
			return err
		},
	}
	start = HostPhase{
		Observe: observeOwnedPhase(observeOwner, func(ctx context.Context) (bool, error) {
			ready, err := healthy(ctx)
			if err != nil || !ready {
				return false, err
			}

			return true, startBackend.Observe(ctx, p.plan)
		}),
		Apply: func(ctx context.Context) error {
			return Start(ctx, p.plan, startBackend)
		},
	}

	return install, start, nil
}

type publishedInstallGuard struct{ prepared *PreparedInstall }

func (g publishedInstallGuard) Check(ctx context.Context, plan InstallPlan) error {
	p := g.prepared
	if plan != p.plan {
		return errors.New("HostAgent start plan differs from the prepared install")
	}

	if err := p.backend.Check(ctx, plan); err != nil {
		return err
	}

	if err := CheckSocketRoot(p.report.SocketRoot); err != nil {
		return err
	}

	return verifyPublishedDocument(p.report.UnitPath, p.plan.Unit)
}

func observeOwnedPhase(
	owner func(context.Context) (ownership.Identity, error),
	observe func(context.Context) (bool, error),
) func(context.Context) (ownership.Identity, bool, error) {
	return func(ctx context.Context) (ownership.Identity, bool, error) {
		id, err := owner(ctx)
		if err != nil {
			return ownership.Identity{}, false, err
		}

		done, err := observe(ctx)

		return id, done, err
	}
}
