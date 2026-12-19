package kube

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/reconcile"
)

func TestBootstrapWaitsForAPIAndReobserves(t *testing.T) {
	facts := BootstrapFacts{
		Kind:        StageMissing,
		API:         StageWaiting,
		CertManager: StageMissing,
		CAPI:        StageMissing,
		CAPH:        StageMissing,
		Webhooks:    StageWaiting,
		Workload:    StageMissing,
	}

	var writes []string

	networkReady := false
	effect := func(id string, fn func()) reconcile.Action {
		return reconcile.Action{ID: id, Run: func(context.Context, *reconcile.LabOperation) (reconcile.Result, error) {
			if id != EnsureKindID && !networkReady {
				t.Fatal("provider write before API readiness")
			}

			writes = append(writes, id)

			fn()

			return reconcile.Result{}, nil
		}}
	}
	b := Bootstrap{
		VerifyInventory:    func(context.Context) error { return nil },
		Inspect:            func(context.Context) (BootstrapFacts, error) { return facts, nil },
		EnsureKind:         effect(EnsureKindID, func() { facts.Kind = StageReady }),
		InstallCertManager: effect(InstallCertManagerID, func() { facts.CertManager = StageReady }),
		InstallCAPI:        effect(InstallCAPIID, func() { facts.CAPI = StageReady }),
		InstallCAPH:        effect(InstallCAPHID, func() { facts.CAPH = StageReady }),
		EnsureWorkload:     effect(EnsureWorkloadID, func() { facts.Workload = StageReady }),
	}

	actions, err := b.Actions()
	if err != nil {
		t.Fatal(err)
	}

	waits := 0
	d := reconcile.Driver{
		Observe: b.Observe,
		Actions: actions,
		Lock:    func(context.Context) (func(), error) { return func() {}, nil },
		Wait: func(context.Context, time.Duration) error {
			waits++

			if facts.API == StageWaiting {
				facts.API = StageReady
				networkReady = true
			} else if facts.Webhooks == StageWaiting {
				facts.Webhooks = StageReady
			}

			return nil
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err = d.Run(ctx, reconcile.Up, "plan"); err != nil {
		t.Fatal(err)
	}

	want := []string{EnsureKindID, InstallCertManagerID, InstallCAPIID, InstallCAPHID, EnsureWorkloadID}
	if !reflect.DeepEqual(writes, want) || waits != 2 {
		t.Fatalf("writes=%v waits=%d", writes, waits)
	}

	if err = d.Run(ctx, reconcile.Up, "plan"); err != nil || len(writes) != len(want) {
		t.Fatalf("repeat err=%v writes=%v", err, writes)
	}

	b.VerifyInventory = func(context.Context) error { return errors.New("unknown inventory") }
	if _, err = b.Observe(ctx, reconcile.Up); err == nil {
		t.Fatal("unknown inventory accepted")
	}
}
