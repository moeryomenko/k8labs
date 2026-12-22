package agent

import (
	"context"
	"fmt"
	"time"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// CanAdopt checks the additive RPC before recovery mutates the station.
func (c *SnapshotClient) CanAdopt(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	_, err := c.client.AdoptSnapshotDisks(ctx, &agentv1.AdoptSnapshotDisksRequest{})
	if status.Code(err) == codes.FailedPrecondition {
		return nil
	}

	return fmt.Errorf("HostAgent does not advertise fenced disk adoption: %w", err)
}

// Adopt reserves installed disk copies under the active recovery fence.
func (c *SnapshotClient) Adopt(
	ctx context.Context,
	req *agentv1.SnapshotFenceRequest,
	disks []*agentv1.SnapshotDiskImport,
) error {
	if err := validateFenceRequest(req); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer cancel()

	_, err := c.client.AdoptSnapshotDisks(ctx, &agentv1.AdoptSnapshotDisksRequest{Fence: req, Disks: disks})

	return err
}
