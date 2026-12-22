package agent

import (
	"context"
	"net"
	"strings"
	"testing"
	"time"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

type fenceFixture struct {
	agentv1.UnimplementedHostAgentServer
	status    *agentv1.SnapshotFenceStatus
	inventory *agentv1.SnapshotInventory
	deadline  time.Duration
}

func (f *fenceFixture) GetSnapshotFenceStatus(
	context.Context,
	*agentv1.HealthRequest,
) (*agentv1.SnapshotFenceStatus, error) {
	return f.status, nil
}

func (f *fenceFixture) GetSnapshotInventory(
	context.Context,
	*agentv1.SnapshotFenceRequest,
) (*agentv1.SnapshotInventory, error) {
	return f.inventory, nil
}

func (f *fenceFixture) AcquireSnapshotFence(
	ctx context.Context,
	_ *agentv1.SnapshotFenceRequest,
) (*agentv1.Empty, error) {
	d, _ := ctx.Deadline()
	f.deadline = time.Until(d)

	return &agentv1.Empty{}, nil
}

func fenceTestClient(t *testing.T, f *fenceFixture) *SnapshotClient {
	t.Helper()

	l := bufconn.Listen(1 << 20)
	server := grpc.NewServer()

	agentv1.RegisterHostAgentServer(server, f)
	go func() { _ = server.Serve(l) }()

	t.Cleanup(server.Stop)

	conn, err := grpc.NewClient(
		"passthrough:///fixture",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(context.Context, string) (net.Conn, error) { return l.Dial() }),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = conn.Close() })

	return &SnapshotClient{conn: conn, client: agentv1.NewHostAgentClient(conn)}
}

func fenceRequest() *agentv1.SnapshotFenceRequest {
	return &agentv1.SnapshotFenceRequest{
		ProtocolMajor:  HostAgentProtocol,
		InstallationId: "install",
		NodeId:         "k8labs-mgmt-control-plane",
		Generation:     1,
		Token:          strings.Repeat("a", 64),
	}
}

func TestSnapshotFenceRequestAndDeadline(t *testing.T) {
	f := &fenceFixture{}
	c := fenceTestClient(t, f)

	r := fenceRequest()
	if err := c.Acquire(context.Background(), r); err != nil {
		t.Fatal(err)
	}

	if f.deadline < 110*time.Second || f.deadline > 2*time.Minute {
		t.Fatalf("deadline: %v", f.deadline)
	}

	for _, token := range []string{"", strings.Repeat("A", 64), strings.Repeat("g", 64), strings.Repeat("a", 63)} {
		r.Token = token
		if err := c.Acquire(context.Background(), r); err == nil {
			t.Fatalf("accepted token %q", token)
		}
	}

	r = fenceRequest()

	r.NodeId = "invalid/node"
	if err := c.Acquire(context.Background(), r); err == nil {
		t.Fatal("accepted invalid node")
	}

	r = fenceRequest()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := c.Acquire(ctx, r); err != nil {
		t.Fatal(err)
	}

	if f.deadline > time.Second {
		t.Fatalf("caller deadline ignored: %v", f.deadline)
	}
}

func TestSnapshotFenceResponses(t *testing.T) {
	f := &fenceFixture{}

	c := fenceTestClient(t, f)
	for _, tc := range []struct {
		gen   uint64
		phase agentv1.SnapshotFencePhase
		ok    bool
	}{{0, 0, true}, {1, agentv1.SnapshotFencePhase_SNAPSHOT_FENCE_PHASE_HELD, true}, {0, agentv1.SnapshotFencePhase_SNAPSHOT_FENCE_PHASE_HELD, false}, {1, 0, false}, {1, 99, false}} {
		f.status = &agentv1.SnapshotFenceStatus{Generation: tc.gen, Phase: tc.phase}

		_, err := c.Status(context.Background())
		if (err == nil) != tc.ok {
			t.Fatalf("status %+v: %v", tc, err)
		}
	}

	r := fenceRequest()
	disk := &agentv1.SnapshotDisk{
		Owner: &agentv1.Owner{InstallationId: r.InstallationId, NodeId: r.NodeId, Uid: "vm-1"},
		Path:  "/var/lib/vm.img",
	}
	f.inventory = &agentv1.SnapshotInventory{Disks: []*agentv1.SnapshotDisk{disk}}

	if _, err := c.Inventory(context.Background(), r); err != nil {
		t.Fatal(err)
	}

	disk.Owner.NodeId = HostAgentNodeID

	if _, err := c.Inventory(context.Background(), r); err == nil {
		t.Fatal("accepted foreign node")
	}

	disk.Owner.NodeId = r.NodeId
	disk.Path = "/tmp/../bad"

	if _, err := c.Inventory(context.Background(), r); err == nil {
		t.Fatal("accepted unclean path")
	}

	disk.Path = "/var/lib/vm.img"
	f.inventory.Disks = append(f.inventory.Disks, disk)

	if _, err := c.Inventory(context.Background(), r); err == nil {
		t.Fatal("accepted duplicate path")
	}
}
