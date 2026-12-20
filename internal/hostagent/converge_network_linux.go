//go:build linux

package hostagent

import (
	"context"
	"errors"

	"github.com/moeryomenko/k8labs/internal/network"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

// NetworkConvergencePhase binds the bridge, NAT and k8netd manager to the
// first host convergence phase. The observer must establish the exact
// ownership of the namespace and target resources even when setup is needed.
func NetworkConvergencePhase(
	manager *network.NetworkManager,
	runner network.Runner,
	observeOwner func(context.Context) (ownership.Identity, error),
) (HostPhase, error) {
	if manager == nil || runner == nil || observeOwner == nil {
		return HostPhase{}, errors.New("network manager, bounded runner and owner observation required")
	}

	return HostPhase{
		Observe: observeOwnedPhase(observeOwner, func(ctx context.Context) (bool, error) {
			return manager.Healthy(ctx, runner)
		}),
		Apply: func(ctx context.Context) error {
			_, err := manager.Setup(ctx, runner, false)
			return err
		},
	}, nil
}
