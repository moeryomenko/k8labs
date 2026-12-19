package bootstrap

import (
	"context"
	"testing"
	"time"
)

type hostsFixture struct {
	node string
	raw  []byte
}

func (f *hostsFixture) ReadHosts(_ context.Context, node string) ([]byte, error) {
	f.node = node
	return f.raw, nil
}

func TestDiscoverHostEndpointWithInjectedObservation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	runner := &hostsFixture{raw: []byte("169.254.1.2 host.containers.internal host.docker.internal\n")}
	guard := &fakeTarget{}

	address, err := DiscoverHostEndpoint(ctx, "kind-isolated", runner, guard)
	if err != nil || address != hostAgentIP || runner.node != "isolated-control-plane" || guard.calls != 2 {
		t.Fatalf("address=%q node=%q checks=%d err=%v", address, runner.node, guard.calls, err)
	}

	if _, err := DiscoverHostEndpoint(ctx, "other", runner, guard); err == nil {
		t.Fatal("non-Kind target accepted")
	}

	guard.failAt = guard.calls + 1
	if _, err := DiscoverHostEndpoint(ctx, "kind-isolated", runner, guard); err == nil {
		t.Fatal("lost fence accepted")
	}
}
