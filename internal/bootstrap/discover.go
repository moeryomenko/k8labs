package bootstrap

import (
	"context"
	"errors"
	"strings"
	"time"
)

// HostObservationRunner reads an explicitly named Kind control-plane hosts
// file. Implementations must honor cancellation; no real runner is registered.
type HostObservationRunner interface {
	ReadHosts(context.Context, string) ([]byte, error)
}

// DiscoverHostEndpoint derives the node name only from an explicit Kind
// context and requires the target guard before and after the observation.
func DiscoverHostEndpoint(
	ctx context.Context,
	contextName string,
	runner HostObservationRunner,
	guard TargetGuard,
) (string, error) {
	if runner == nil || guard == nil || !kubeContext.MatchString(contextName) ||
		!strings.HasPrefix(contextName, "kind-") ||
		len(contextName) == len("kind-") {
		return "", errors.New("explicit Kind target, observation runner and guard required")
	}

	return queryHostEndpoint(ctx, contextName, runner, guard)
}

func queryHostEndpoint(
	ctx context.Context,
	contextName string,
	runner HostObservationRunner,
	guard TargetGuard,
) (string, error) {
	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return "", errors.New("host observation requires a future deadline")
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}

	if err := guard.Check(ctx, contextName); err != nil {
		return "", err
	}

	node := strings.TrimPrefix(contextName, "kind-") + "-control-plane"

	raw, err := runner.ReadHosts(ctx, node)
	if err != nil {
		return "", err
	}

	if len(raw) > 1<<20 {
		return "", errors.New("hosts observation too large")
	}

	address, err := ParseHostEndpoint(string(raw))
	if err != nil {
		return "", err
	}

	if err := ctx.Err(); err != nil {
		return "", err
	}

	if err := guard.Check(ctx, contextName); err != nil {
		return "", err
	}

	return address, nil
}
