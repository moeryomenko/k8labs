//go:build linux

package hostagent

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestHostConvergenceRecoversWithoutRedispatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	lease, err := ownership.AcquireLease(ctx, dir, []ownership.Scope{{Level: ownership.Host, Name: "local"}})
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()

	owner := ownership.Identity{
		Installation: "local",
		Network:      "net-1",
		ClusterUID:   "management",
		OwnerUID:     "user",
		Generation:   1,
	}

	var applied []string

	failure := errors.New("injected crash before start acknowledgement")

	var network, installed, running bool

	phase := func(id string, state *bool, fault error) HostPhase {
		return HostPhase{
			Observe: func(context.Context) (ownership.Identity, bool, error) { return owner, *state, nil },
			Apply: func(context.Context) error {
				applied = append(applied, id)

				if fault != nil {
					return fault
				}

				*state = true

				return nil
			},
		}
	}

	host := HostConvergence{
		Owner: owner, PlanDigest: strings.Repeat("a", 64), JournalDir: dir, Fence: lease,
		Network: phase("network", &network, nil),
		Install: phase("install", &installed, nil),
		Start:   phase("start", &running, failure),
	}
	if err := host.Run(ctx); !errors.Is(err, failure) {
		t.Fatalf("first run: %v", err)
	}

	if err := host.Run(ctx); !errors.Is(err, errHostIntentUnresolved) {
		t.Fatalf("unresolved run: %v", err)
	}

	running = true

	for range 2 {
		if err := host.Run(ctx); err != nil {
			t.Fatalf("observed recovery: %v", err)
		}
	}

	if !slices.Equal(applied, []string{"network", "install", "start"}) {
		t.Fatalf("unexpected effects: %v", applied)
	}

	installed = false

	if err := host.Run(ctx); err == nil {
		t.Fatal("verified installation drift was accepted")
	}

	if len(applied) != 3 {
		t.Fatalf("drift dispatched effects: %v", applied)
	}
}

func TestWaitForHostAgentObservesReadiness(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	checks := 0
	fence := &fakeFence{}

	err := waitForHostAgent(ctx, fence, func(context.Context) (bool, error) {
		checks++
		return checks == 2, nil
	})
	if err != nil || checks != 2 || fence.calls != checks {
		t.Fatalf("readiness checks: %d, fence checks: %d, error: %v", checks, fence.calls, err)
	}
}
