package agent

import (
	"context"
	"fmt"
	"time"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
)

// RestoreNetwork recreates the captured network in a fresh HostAgent.
func (c *SnapshotClient) RestoreNetwork(
	ctx context.Context,
	mutation *agentv1.Mutation,
	network *agentv1.NetworkRequest,
) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	_, err := c.client.EnsureNetwork(ctx, &agentv1.EnsureNetworkRequest{Mutation: mutation, Network: network})

	return err
}

// RestorePort reserves a network identity before the controller boots its VM.
func (c *SnapshotClient) RestorePort(
	ctx context.Context,
	mutation *agentv1.Mutation,
	port *agentv1.PortRequest,
	expected string,
) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	response, err := c.client.EnsurePort(ctx, &agentv1.EnsurePortRequest{Mutation: mutation, Port: port})
	if err != nil {
		return err
	}

	if actual := response.GetObserved(); actual.GetIp() != expected || actual.GetMac() != port.GetMac() {
		return fmt.Errorf("restored CAPH network assigned %q/%q to %s, expected %q/%q",
			actual.GetIp(), actual.GetMac(), port.GetName(), expected, port.GetMac())
	}

	return nil
}
