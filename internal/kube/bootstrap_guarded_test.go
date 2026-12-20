package kube

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

func TestGuardedBootstrapResumesAndRepeatsWithoutWrites(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	facts := BootstrapFacts{
		Kind: StageMissing, API: StageReady, CertManager: StageMissing, CAPI: StageMissing,
		CAPH: StageMissing, Webhooks: StageReady, Workload: StageMissing,
	}

	var applied []string

	failure := errors.New("injected CAPH acknowledgement loss")
	action := func(id string, state *StageState, fault error) reconcile.Action {
		return reconcile.Action{ID: id, Run: func(context.Context, *reconcile.LabOperation) (reconcile.Result, error) {
			applied = append(applied, id)

			if fault == nil {
				*state = StageReady
			}

			return reconcile.Result{}, fault
		}}
	}
	plan := Bootstrap{
		VerifyInventory:    func(context.Context) error { return nil },
		Inspect:            func(context.Context) (BootstrapFacts, error) { return facts, nil },
		EnsureKind:         action(EnsureKindID, &facts.Kind, nil),
		InstallCertManager: action(InstallCertManagerID, &facts.CertManager, nil),
		InstallCAPI:        action(InstallCAPIID, &facts.CAPI, nil),
		InstallCAPH:        action(InstallCAPHID, &facts.CAPH, failure),
		EnsureWorkload:     action(EnsureWorkloadID, &facts.Workload, nil),
	}
	owner := ownership.Identity{
		Installation: "owned",
		Network:      "net",
		ClusterUID:   "uid",
		OwnerUID:     "machine",
		Generation:   1,
	}
	observedOwner := owner
	held := false

	guard := BootstrapGuard{
		Owner: owner, PlanDigest: strings.Repeat("a", 64),
		Journal: ownership.Store{Path: filepath.Join(t.TempDir(), "bootstrap.json")},
		Lock: func(context.Context) (func(), error) {
			held = true
			return func() { held = false }, nil
		},
		Check: func(context.Context) error {
			if !held {
				return errors.New("lease absent")
			}

			return nil
		},
		ObserveOwner: func(context.Context, string) (ownership.Identity, error) { return observedOwner, nil },
	}
	if err := plan.RunGuarded(ctx, guard); !errors.Is(err, failure) {
		t.Fatalf("interrupted up: %v", err)
	}

	if err := plan.RunGuarded(ctx, guard); err == nil || !strings.Contains(err.Error(), "recovery") {
		t.Fatalf("unresolved up: %v", err)
	}

	if len(applied) != 4 {
		t.Fatalf("downstream or replayed effects: %v", applied)
	}

	facts.CAPH = StageReady

	for range 2 {
		if err := plan.RunGuarded(ctx, guard); err != nil {
			t.Fatalf("observed recovery or repeat: %v", err)
		}
	}

	observedOwner.ClusterUID = "foreign"

	if err := plan.RunGuarded(ctx, guard); err == nil {
		t.Fatal("foreign cluster accepted")
	}

	want := []string{EnsureKindID, InstallCertManagerID, InstallCAPIID, InstallCAPHID, EnsureWorkloadID}
	if !slices.Equal(applied, want) {
		t.Fatalf("effects: %v, want %v", applied, want)
	}
}

func TestManagementBootstrapStopsBeforeWorkload(t *testing.T) {
	facts := BootstrapFacts{
		Kind: StageReady, API: StageReady, CertManager: StageReady, CAPI: StageReady,
		CAPH: StageReady, Webhooks: StageReady, Workload: StageMissing,
	}

	management, err := selectBootstrapStep(facts, true)
	if err != nil || !management.Done {
		t.Fatalf("management result: %+v, %v", management, err)
	}

	full, err := nextBootstrapStep(facts)
	if err != nil || full.Done || full.Selected != EnsureWorkloadID {
		t.Fatalf("full bootstrap must wait for workload: %+v, %v", full, err)
	}
}
