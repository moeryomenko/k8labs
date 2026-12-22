package agent

import (
	"context"
	"errors"
	"fmt"
	"time"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// RecoveredVMRunning verifies that the new HostAgent has registered the
// restored VM before the recovery driver republishes its endpoints.
func (c *SnapshotClient) RecoveredVMRunning(ctx context.Context, owner *agentv1.Owner) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	vm, err := c.client.GetVM(ctx, &agentv1.GetVMRequest{Owner: owner, ProtocolMajor: HostAgentProtocol})
	if status.Code(err) == codes.NotFound {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return vm.GetObserved().GetRunning() && vm.GetObserved().GetUid() == owner.GetUid(), nil
}

// RebindPort reapplies a recorded publication and checks whether the dedicated
// lab can still serve the same host port. CAPH allocates the lowest free port
// and retains the same allocation on replay.
func (c *SnapshotClient) RebindPort(
	ctx context.Context,
	mutation *agentv1.Mutation,
	guest, expected uint32,
) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()

	actual, err := c.client.PublishPort(ctx, &agentv1.PublishPortRequest{
		Mutation: mutation, GuestPort: guest,
	})
	if err != nil {
		return err
	}

	if actual.GetHostPort() != expected {
		return c.releaseUnexpectedPort(ctx, mutation, guest, actual.GetHostPort(), expected)
	}

	return nil
}

func (c *SnapshotClient) releaseUnexpectedPort(
	ctx context.Context,
	mutation *agentv1.Mutation,
	guest, actual, expected uint32,
) error {
	mismatch := fmt.Errorf("restored guest port %d allocated host port %d, expected %d", guest, actual, expected)
	if actual == 0 {
		return mismatch
	}

	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()

	rollback := &agentv1.Mutation{
		ProtocolMajor:  mutation.GetProtocolMajor(),
		Owner:          mutation.GetOwner(),
		Generation:     mutation.GetGeneration(),
		IdempotencyKey: mutation.GetIdempotencyKey() + "/rollback",
	}
	_, err := c.client.ReleasePort(cleanup, &agentv1.ReleasePortRequest{
		Mutation: rollback, GuestPort: guest, HostPort: actual,
	})

	return errors.Join(mismatch, err)
}
