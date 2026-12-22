package agent

import (
	"context"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// SnapshotClient provides bounded, mutually authenticated snapshot fence RPCs.
type SnapshotClient struct {
	conn   *grpc.ClientConn
	client agentv1.HostAgentClient
}

func NewSnapshotClient(address string, config *tls.Config) (*SnapshotClient, error) {
	conn, err := dialHostAgent(address, config)
	if err != nil {
		return nil, err
	}

	return &SnapshotClient{conn: conn, client: agentv1.NewHostAgentClient(conn)}, nil
}
func (c *SnapshotClient) Close() error { return c.conn.Close() }
func (c *SnapshotClient) Status(ctx context.Context) (*agentv1.SnapshotFenceStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	s, err := c.client.GetSnapshotFenceStatus(ctx, &agentv1.HealthRequest{ProtocolMajor: HostAgentProtocol})
	if err != nil {
		return nil, err
	}

	if s == nil || s.GetPhase() < agentv1.SnapshotFencePhase_SNAPSHOT_FENCE_PHASE_UNSPECIFIED ||
		s.GetPhase() > agentv1.SnapshotFencePhase_SNAPSHOT_FENCE_PHASE_RESUMING ||
		(s.GetPhase() == agentv1.SnapshotFencePhase_SNAPSHOT_FENCE_PHASE_UNSPECIFIED && s.GetGeneration() != 0) ||
		(s.GetPhase() != agentv1.SnapshotFencePhase_SNAPSHOT_FENCE_PHASE_UNSPECIFIED && s.GetGeneration() == 0) {
		return nil, errors.New("invalid snapshot fence status")
	}

	return s, nil
}

func validFenceID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}

	return strings.IndexFunc(s, func(r rune) bool {
		return !strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_.:", r)
	}) < 0
}

func validateFenceRequest(r *agentv1.SnapshotFenceRequest) error {
	if r.GetProtocolMajor() != HostAgentProtocol || !validFenceID(r.GetInstallationId()) ||
		!validFenceID(r.GetNodeId()) ||
		r.GetGeneration() == 0 ||
		!validFenceToken(r.GetToken()) {
		return errors.New("invalid snapshot fence request")
	}

	return nil
}

func validFenceToken(token string) bool {
	if len(token) != 64 || strings.ToLower(token) != token {
		return false
	}

	var raw [32]byte

	_, err := hex.Decode(raw[:], []byte(token))

	return err == nil
}

func (c *SnapshotClient) Acquire(ctx context.Context, r *agentv1.SnapshotFenceRequest) error {
	if err := validateFenceRequest(r); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	_, err := c.client.AcquireSnapshotFence(ctx, r)

	return err
}

func (c *SnapshotClient) Release(ctx context.Context, r *agentv1.SnapshotFenceRequest) error {
	if err := validateFenceRequest(r); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	_, err := c.client.ReleaseSnapshotFence(ctx, r)

	return err
}

// CanResume rejects a HostAgent without the resume RPC before capture stops
// any VM. An invalid-protocol request is guaranteed to have no effects.
func (c *SnapshotClient) CanResume(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	_, err := c.client.ResumeSnapshotVMs(ctx, &agentv1.SnapshotFenceRequest{})
	if status.Code(err) == codes.FailedPrecondition {
		return nil
	}

	return fmt.Errorf("HostAgent does not advertise safe snapshot resume: %w", err)
}

// Resume replays the release-and-boot operation with the durable fence key.
func (c *SnapshotClient) Resume(ctx context.Context, req *agentv1.SnapshotFenceRequest) error {
	if err := validateFenceRequest(req); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()

	_, err := c.client.ResumeSnapshotVMs(ctx, req)

	return err
}

func (c *SnapshotClient) Inventory(
	ctx context.Context,
	r *agentv1.SnapshotFenceRequest,
) (*agentv1.SnapshotInventory, error) {
	if err := validateFenceRequest(r); err != nil {
		return nil, err
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	inventory, err := c.client.GetSnapshotInventory(ctx, r)
	if err != nil {
		return nil, err
	}

	if inventory == nil {
		return nil, errors.New("invalid snapshot inventory")
	}

	seen := map[string]bool{}
	for _, d := range inventory.GetDisks() {
		if !validFenceDisk(d, r) || seen[d.GetPath()] {
			return nil, errors.New("invalid snapshot disk record")
		}

		seen[d.GetPath()] = true
	}

	return inventory, nil
}

func validFenceDisk(d *agentv1.SnapshotDisk, r *agentv1.SnapshotFenceRequest) bool {
	owner := d.GetOwner()

	return owner.GetInstallationId() == r.GetInstallationId() && owner.GetNodeId() == r.GetNodeId() &&
		validFenceID(owner.GetUid()) && validateHypervisorPath(d.GetPath()) == nil
}
