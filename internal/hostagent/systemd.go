package hostagent

import (
	"context"
	"errors"

	"github.com/moeryomenko/k8labs/internal/host"
)

// SystemdRunner must honor context cancellation. No real process runner is
// registered here; a qualified caller must supply one explicitly.
type SystemdRunner interface {
	Run(context.Context, []string) error
}

// UnitGuard verifies the owned unit identity, required socket directory and
// held host fence; install guards also bind the approved artifact inventory.
type UnitGuard interface {
	Check(context.Context, InstallPlan) error
}

type SystemdBackend struct {
	runner      SystemdRunner
	guard       UnitGuard
	checkLoaded func(context.Context) error
}

func NewSystemdBackend(runner SystemdRunner, guard UnitGuard) (*SystemdBackend, error) {
	if runner == nil || guard == nil {
		return nil, errors.New("systemd runner and owned-unit guard required")
	}

	return &SystemdBackend{runner: runner, guard: guard}, nil
}

func (b *SystemdBackend) Check(ctx context.Context, plan InstallPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	return b.guard.Check(ctx, plan)
}

func (b *SystemdBackend) run(ctx context.Context, plan InstallPlan, loaded bool, args ...string) error {
	if err := b.Check(ctx, plan); err != nil {
		return err
	}

	if loaded && b.checkLoaded != nil {
		if err := b.checkLoaded(ctx); err != nil {
			return err
		}
	}

	return b.runner.Run(ctx, append([]string{userFlag}, args...))
}

func (b *SystemdBackend) Reload(ctx context.Context, plan InstallPlan) error {
	return b.run(ctx, plan, false, "daemon-reload")
}

func (b *SystemdBackend) Restart(ctx context.Context, plan InstallPlan) error {
	return b.run(ctx, plan, true, "reload-or-restart", host.HostAgentService)
}

func (b *SystemdBackend) Observe(ctx context.Context, plan InstallPlan) error {
	return b.run(ctx, plan, true, "is-active", "--quiet", host.HostAgentService)
}
