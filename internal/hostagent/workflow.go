package hostagent

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
)

// InstallPlan is a read-only rendering. It does not assert ownership of any
// path, network, image or service.
type InstallPlan struct {
	Address string
	Unit    string
}

// PlanInstall derives the address from an explicit Kind observation and renders
// the unit. It performs no filesystem, process or network operations.
func PlanInstall(network []byte, override string, in agent.QuadletInputs) (InstallPlan, error) {
	address, err := Address(network, override)
	if err != nil {
		return InstallPlan{}, err
	}

	in.Address = address

	unit, err := agent.RenderQuadlet(in)
	if err != nil {
		return InstallPlan{}, err
	}

	return InstallPlan{Address: address, Unit: unit}, nil
}

// NetworkObservationRunner reads the explicit Kind network inspection; it
// must honor cancellation. No real runner is registered by this package.
type NetworkObservationRunner interface {
	ReadKindNetwork(context.Context) ([]byte, error)
}

// DiscoverInstallPlan renders a plan from an injected, fenced observation.
func DiscoverInstallPlan(
	ctx context.Context,
	runner NetworkObservationRunner,
	fence Fence,
	override string,
	in agent.QuadletInputs,
) (InstallPlan, error) {
	if runner == nil || fence == nil {
		return InstallPlan{}, errors.New("network observation runner and fence required")
	}

	if err := requireLiveDeadline(ctx); err != nil {
		return InstallPlan{}, err
	}

	if err := fence.Check(ctx); err != nil {
		return InstallPlan{}, err
	}

	raw, err := runner.ReadKindNetwork(ctx)
	if err != nil {
		return InstallPlan{}, err
	}

	if len(raw) > 1<<20 {
		return InstallPlan{}, errors.New("network observation too large")
	}

	plan, err := PlanInstall(raw, override, in)
	if err != nil {
		return InstallPlan{}, err
	}

	if err := ctx.Err(); err != nil {
		return InstallPlan{}, err
	}

	if err := fence.Check(ctx); err != nil {
		return InstallPlan{}, err
	}

	return plan, nil
}

func requireLiveDeadline(ctx context.Context) error {
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return errors.New("network observation requires a future deadline")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	return nil
}

// InstallBackend is a qualified, owned target implementation. Check must
// verify fresh identity, inventory, cache and an active fence; the fence must
// remain held through the operation. Implementations must not log key bytes.
// An error or uncertain reply stops the sequence; callers must reconcile
// effects before attempting another install. All methods must honor context cancellation.
type InstallBackend interface {
	Check(context.Context, InstallPlan) error
	Credentials(context.Context, InstallPlan) error
	Stage(context.Context, InstallPlan) error
	Publish(context.Context, InstallPlan) error
}

// Install sequences a qualified backend without starting the service. No live
// backend is registered by this package. The caller must provide a deadline and
// retain its fence until reconciliation of any failed or uncertain operation.
func Install(ctx context.Context, plan InstallPlan, backend InstallBackend) error {
	if backend == nil {
		return errors.New("qualified backend required")
	}

	steps := []installStep{
		{"credentials", backend.Credentials}, {"stage", backend.Stage}, {"publish", backend.Publish},
	}

	return runSteps(ctx, plan, backend.Check, steps)
}

type installStep struct {
	name string
	run  func(context.Context, InstallPlan) error
}

func runSteps(
	ctx context.Context,
	plan InstallPlan,
	check func(context.Context, InstallPlan) error,
	steps []installStep,
) error {
	if plan.Address == "" || plan.Unit == "" {
		return errors.New("complete install plan required")
	}

	return executeInstallSteps(ctx, plan, check, steps)
}

func executeInstallSteps(
	ctx context.Context,
	plan InstallPlan,
	check func(context.Context, InstallPlan) error,
	steps []installStep,
) error {
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return errors.New("operation requires a future deadline")
	}

	for _, step := range steps {
		if err := ctx.Err(); err != nil {
			return err
		}

		if err := check(ctx, plan); err != nil {
			return fmt.Errorf("%s precondition: %w", step.name, err)
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		if err := step.run(ctx, plan); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := check(ctx, plan); err != nil {
		return fmt.Errorf("final precondition: %w", err)
	}

	return nil
}

// StartBackend controls only a previously qualified, owned unit. Check must
// validate its identity and active fence before each operation and observation.
type StartBackend interface {
	Check(context.Context, InstallPlan) error
	Reload(context.Context, InstallPlan) error
	Restart(context.Context, InstallPlan) error
	Observe(context.Context, InstallPlan) error
}

// Start reloads, restarts and observes an owned unit through an explicitly
// supplied backend. No live backend is registered by this package.
func Start(ctx context.Context, plan InstallPlan, backend StartBackend) error {
	if backend == nil {
		return errors.New("qualified backend required")
	}

	steps := []installStep{
		{"reload", backend.Reload}, {"restart", backend.Restart}, {"observe", backend.Observe},
	}

	return runSteps(ctx, plan, backend.Check, steps)
}
