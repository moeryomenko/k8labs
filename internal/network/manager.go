package network

import (
	"context"
	"fmt"
	"strings"

	"github.com/moeryomenko/k8labs/internal/config"
)

// NetworkManager orchestrates the bridge, its NAT rules, and k8netd.
type NetworkManager struct {
	bridge Bridge
	k8netd K8netd
}

// NewNetworkManager validates the network configuration and builds a manager.
func NewNetworkManager(networkConfig config.Network, k8netd K8netd) (*NetworkManager, error) {
	spec, err := NewBridgeSpec(networkConfig)
	if err != nil {
		return nil, err
	}

	return &NetworkManager{bridge: NewBridge(spec), k8netd: k8netd}, nil
}

// NewNetworkManagerWithSpec validates an explicit bridge spec and builds a
// manager.
func NewNetworkManagerWithSpec(spec BridgeSpec, k8netd K8netd) (*NetworkManager, error) {
	if err := spec.Validate(); err != nil {
		return nil, err
	}

	return &NetworkManager{bridge: NewBridge(spec), k8netd: k8netd}, nil
}

// WithSysClassNet returns a manager whose bridge reads membership from root.
func (m *NetworkManager) WithSysClassNet(root string) *NetworkManager {
	clone := *m
	clone.bridge = m.bridge.WithSysClassNet(root)

	return &clone
}

// Bridge returns the managed bridge.
func (m *NetworkManager) Bridge() Bridge {
	return m.bridge
}

// K8netd returns the managed k8netd unit.
func (m *NetworkManager) K8netd() K8netd {
	return m.k8netd
}

// Setup ensures the bridge and NAT rules, starts k8netd, and reports status.
func (m *NetworkManager) Setup(
	ctx context.Context,
	runner Runner,
	force bool,
) (SetupReport, error) {
	if err := ctx.Err(); err != nil {
		return SetupReport{}, err
	}

	state, err := m.bridge.Ensure(ctx, runner, force)
	if err != nil {
		return SetupReport{}, err
	}

	if err := m.k8netd.Start(ctx, runner); err != nil {
		return SetupReport{}, err
	}

	status, err := m.Status(ctx, runner)
	if err != nil {
		return SetupReport{}, err
	}

	return SetupReport{State: state, Status: status}, nil
}

// Teardown verifies detachment unless forced, stops k8netd, and removes the
// NAT table and bridge.
func (m *NetworkManager) Teardown(
	ctx context.Context,
	runner Runner,
	force bool,
) (TeardownReport, error) {
	if err := ctx.Err(); err != nil {
		return TeardownReport{}, err
	}

	attachments, err := m.bridge.Attachments(ctx, runner)
	if err != nil {
		return TeardownReport{}, err
	}

	if !force {
		if err := RequireDetachable(attachments); err != nil {
			return TeardownReport{}, err
		}
	}

	if err := m.k8netd.Stop(ctx, runner); err != nil {
		return TeardownReport{}, err
	}

	if err := m.bridge.Remove(ctx, runner); err != nil {
		return TeardownReport{}, err
	}

	return TeardownReport{
		Bridge:   m.bridge.spec.Name,
		K8netd:   m.k8netd.unitName(),
		Detached: attachments.Members,
	}, nil
}

// Status inspects the bridge and k8netd without changing either.
func (m *NetworkManager) Status(ctx context.Context, runner Runner) (NetworkStatus, error) {
	if err := ctx.Err(); err != nil {
		return NetworkStatus{}, err
	}

	bridgeStatus, err := m.bridge.Status(ctx, runner)
	if err != nil {
		return NetworkStatus{}, err
	}

	status := NetworkStatus{
		Bridge: bridgeStatus,
		K8netd: m.k8netd.Status(ctx, runner),
	}

	if err := ctx.Err(); err != nil {
		return NetworkStatus{}, err
	}

	return status, nil
}

// Healthy reports whether the bridge, NAT table, and k8netd are all ready.
func (m *NetworkManager) Healthy(ctx context.Context, runner Runner) (bool, error) {
	status, err := m.Status(ctx, runner)
	if err != nil {
		return false, err
	}

	return status.Healthy(), nil
}

// SetupReport is the result of NetworkManager.Setup.
type SetupReport struct {
	// State records whether the bridge was created, reused, or reconciled.
	State BridgeState
	// Status is the state observed after the run.
	Status NetworkStatus
}

// TeardownReport is the result of NetworkManager.Teardown.
type TeardownReport struct {
	// Bridge is the removed bridge name.
	Bridge string
	// K8netd is the stopped unit name.
	K8netd string
	// Detached lists interfaces attached when teardown ran.
	Detached []string
}

// NetworkStatus is the observed state of the complete network.
type NetworkStatus struct {
	// Bridge is the bridge state.
	Bridge BridgeStatus
	// K8netd is the k8netd state.
	K8netd K8netdStatus
}

// Healthy reports whether the bridge exists with NAT loaded and k8netd is
// active with its control socket present.
func (s NetworkStatus) Healthy() bool {
	return s.Bridge.Present && s.Bridge.NAT && s.K8netd.Healthy()
}

// Lines renders one line per observed component.
func (s NetworkStatus) Lines() []string {
	bridge := "absent"
	if s.Bridge.Present {
		bridge = "present with gateway " + s.Bridge.Gateway
	}

	nat := "missing"
	if s.Bridge.NAT {
		nat = "loaded"
	}

	members := "none"
	if len(s.Bridge.Members) > 0 {
		members = strings.Join(s.Bridge.Members, ", ")
	}

	activity := "inactive"
	if s.K8netd.Active {
		activity = "active"
	}

	return []string{
		fmt.Sprintf("bridge %s: %s", s.Bridge.Bridge, bridge),
		"NAT rules: " + nat,
		"attached interfaces: " + members,
		fmt.Sprintf("k8netd %s: %s", s.K8netd.Unit, activity),
	}
}
