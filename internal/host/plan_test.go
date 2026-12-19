package host

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

func TestHostPlanWaitsForNetworkAndNoopOnRepeat(t *testing.T) {
	owner := ownership.Identity{Installation: "lab", Network: "n", ClusterUID: "c", OwnerUID: "node", Generation: 1}
	dir := t.TempDir()
	active := map[UnitKind]bool{}
	networkReady := false

	var writes []string

	makeUnit := func(kind UnitKind) UnitAction {
		return UnitAction{
			Kind:      kind,
			Key:       string(kind),
			Expected:  owner,
			Journal:   ownership.Store{Path: filepath.Join(dir, string(kind)+".json")},
			Systemctl: "/usr/bin/systemctl",
			Owner:     func(context.Context) (ownership.Identity, error) { return owner, nil },
			Read: func(context.Context) (ServiceState, error) {
				state := inactiveState
				if active[kind] {
					state = statusActive
				}

				return ServiceState{LoadState: "loaded", ActiveState: state}, nil
			},
			Ready: func(context.Context) (bool, error) {
				if kind == K8netd {
					return networkReady, nil
				}

				return active[kind], nil
			},
			Guard: func(context.Context, bool) error { return nil },
			Fence: func(context.Context) error { return nil },
			Run: func(_ context.Context, r execx.Request) (execx.Result, error) {
				if kind == HostAgent && !networkReady {
					t.Fatal("agent started before network readiness")
				}

				writes = append(writes, string(kind))
				active[kind] = true

				return execx.Result{}, nil
			},
		}
	}
	p := Plan{Network: makeUnit(K8netd), Agent: makeUnit(HostAgent)}
	waits := 0
	d := reconcile.Driver{
		Observe: p.Observe,
		Actions: p.Actions(),
		Lock:    func(context.Context) (func(), error) { return func() {}, nil },
		Wait: func(context.Context, time.Duration) error {
			waits++
			if waits == 2 {
				networkReady = true
			}

			return nil
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := d.Run(ctx, reconcile.Up, "plan"); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(writes, []string{"k8netd", "host-agent"}) {
		t.Fatalf("writes %v", writes)
	}

	if err := d.Run(ctx, reconcile.Up, "plan"); err != nil || len(writes) != 2 {
		t.Fatalf("repeated setup err=%v writes=%v", err, writes)
	}
}
