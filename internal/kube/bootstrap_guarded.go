package kube

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

// BootstrapGuard binds a fresh bootstrap plan to an installation. Lock must
// hold exclusive ownership of the journal and all affected resources. Check
// must verify that the fence is still held. ObserveOwner identifies the actual
// target of each effect, including the owned scope where an object is absent.
type BootstrapGuard struct {
	Owner          ownership.Identity
	PlanDigest     string
	Journal        ownership.Store
	Lock           func(context.Context) (func(), error)
	Check          func(context.Context) error
	ObserveOwner   func(context.Context, string) (ownership.Identity, error)
	ManagementOnly bool
}

// RunGuarded drives the fresh-bootstrap graph. An interrupted or acknowledged
// effect can be verified by observation, but cannot be dispatched a second
// time. Existing healthy state is accepted only after inventory validation.
func (b Bootstrap) RunGuarded(ctx context.Context, guard BootstrapGuard) error {
	if err := guard.validate(); err != nil {
		return err
	}

	if b.VerifyInventory == nil || b.Inspect == nil {
		return errors.New("bootstrap inventory and inspection are required")
	}

	actions, err := b.Actions()
	if err != nil {
		return err
	}

	for i := range actions {
		if !isBootstrapEffect(actions[i].ID) {
			continue
		}

		effect := actions[i]
		actions[i] = reconcile.Action{
			ID: effect.ID,
			Run: func(ctx context.Context, op *reconcile.LabOperation) (reconcile.Result, error) {
				return b.runGuardedEffect(ctx, guard, effect, op)
			},
		}
	}

	driver := reconcile.Driver{
		Actions: actions,
		Lock:    guard.Lock,
		Observe: func(ctx context.Context, _ reconcile.Goal) (reconcile.Observation, error) {
			return b.observeGuarded(ctx, guard)
		},
	}

	return driver.Run(ctx, reconcile.Up, guard.PlanDigest)
}

func (g BootstrapGuard) validate() error {
	digest, err := hex.DecodeString(g.PlanDigest)
	if err != nil || len(digest) != 32 || hex.EncodeToString(digest) != g.PlanDigest {
		return errors.New("invalid bootstrap plan digest")
	}

	if !filepath.IsAbs(g.Journal.Path) || filepath.Clean(g.Journal.Path) != g.Journal.Path ||
		g.Lock == nil || g.Check == nil || g.ObserveOwner == nil {
		return errors.New("bootstrap requires an owned journal and fence")
	}

	return g.Owner.Validate()
}

func (b Bootstrap) guardedFacts(ctx context.Context, g BootstrapGuard) (BootstrapFacts, error) {
	if err := g.Check(ctx); err != nil {
		return BootstrapFacts{}, err
	}

	if err := b.VerifyInventory(ctx); err != nil {
		return BootstrapFacts{}, err
	}

	return b.Inspect(ctx)
}

func (b Bootstrap) observeGuarded(ctx context.Context, g BootstrapGuard) (reconcile.Observation, error) {
	facts, err := b.guardedFacts(ctx, g)
	if err != nil {
		return reconcile.Observation{}, err
	}

	if err := g.reconcileJournal(ctx, facts); err != nil {
		return reconcile.Observation{}, err
	}

	for _, id := range bootstrapEffectIDs() {
		if g.ManagementOnly && id == EnsureWorkloadID {
			continue
		}

		if bootstrapEffectState(facts, id) == StageReady {
			if err := g.checkOwner(ctx, id); err != nil {
				return reconcile.Observation{}, err
			}
		}
	}

	return selectBootstrapStep(facts, g.ManagementOnly)
}

func (g BootstrapGuard) reconcileJournal(ctx context.Context, facts BootstrapFacts) error {
	records, dirty, err := g.Journal.Read()
	if err != nil {
		return err
	}

	if dirty {
		return errors.New("bootstrap journal requires recovery")
	}

	for i := range records {
		if err := g.reconcileEntry(ctx, facts, &records[i]); err != nil {
			return err
		}
	}

	return nil
}

func (g BootstrapGuard) reconcileEntry(ctx context.Context, facts BootstrapFacts, record *ownership.Record) error {
	if g.ManagementOnly && record.Key == g.key(EnsureWorkloadID) {
		return errors.New("management-only bootstrap must use a distinct plan")
	}

	if record.Key != g.key(record.Action) || !isBootstrapEffect(record.Action) {
		if record.State != ownership.Verified && record.Cleanup != "verified" {
			return errors.New("another operation has unresolved bootstrap intent")
		}

		return nil
	}

	return g.reconcileRecord(ctx, facts, record)
}

func (g BootstrapGuard) reconcileRecord(ctx context.Context, facts BootstrapFacts, record *ownership.Record) error {
	if record.Owner != g.Owner || record.Cleanup != "" {
		return errors.New("bootstrap record differs from the active ownership")
	}

	state := bootstrapEffectState(facts, record.Action)
	if state != StageReady {
		if record.State == ownership.Verified || state == StageMissing {
			return fmt.Errorf("%s requires recovery before further bootstrap writes", record.Action)
		}

		return nil
	}

	if err := g.checkOwner(ctx, record.Action); err != nil {
		return err
	}

	if record.State == ownership.Verified {
		return nil
	}

	if record.State == ownership.Intent {
		if err := g.Journal.Advance(record.Key, ownership.Acknowledged, json.RawMessage(`{"source":"observation"}`)); err != nil {
			return err
		}
	}

	return g.Journal.Advance(record.Key, ownership.Verified, json.RawMessage(`{"ready":true}`))
}

func (b Bootstrap) runGuardedEffect(
	ctx context.Context, g BootstrapGuard, effect reconcile.Action, op *reconcile.LabOperation,
) (reconcile.Result, error) {
	facts, err := b.guardedFacts(ctx, g)
	if err != nil {
		return reconcile.Result{}, err
	}

	if err := g.reconcileJournal(ctx, facts); err != nil {
		return reconcile.Result{}, err
	}

	next, err := selectBootstrapStep(facts, g.ManagementOnly)
	if err != nil || next.Selected != effect.ID {
		return reconcile.Result{RequeueAfter: time.Nanosecond}, err
	}

	if err := g.checkOwner(ctx, effect.ID); err != nil {
		return reconcile.Result{}, err
	}

	key := g.key(effect.ID)
	if err := g.Journal.Begin(ownership.Record{
		Key: key, Action: effect.ID, Owner: g.Owner,
		Before: json.RawMessage(`{"ready":false}`), Preconditions: json.RawMessage(`{"owner":"exact","fence":"held"}`),
	}); err != nil {
		return reconcile.Result{}, err
	}

	if err := g.checkOwner(ctx, effect.ID); err != nil {
		return reconcile.Result{}, err
	}

	result, err := effect.Run(ctx, op)
	if err != nil {
		return reconcile.Result{}, err
	}

	if err := g.Check(ctx); err != nil {
		return reconcile.Result{}, err
	}

	return result, g.Journal.Advance(key, ownership.Acknowledged, json.RawMessage(`{"dispatched":true}`))
}

func (g BootstrapGuard) checkOwner(ctx context.Context, id string) error {
	if err := g.Check(ctx); err != nil {
		return err
	}

	actual, err := g.ObserveOwner(ctx, id)
	if err != nil {
		return err
	}

	return g.Owner.Match(actual)
}

func (g BootstrapGuard) key(id string) string { return g.PlanDigest + "/" + id }

func bootstrapEffectIDs() []string {
	return []string{EnsureKindID, InstallCertManagerID, InstallCAPIID, InstallCAPHID, EnsureWorkloadID}
}

func isBootstrapEffect(id string) bool { return slices.Contains(bootstrapEffectIDs(), id) }

func bootstrapEffectState(facts BootstrapFacts, id string) StageState {
	switch id {
	case EnsureKindID:
		return facts.Kind
	case InstallCertManagerID:
		return facts.CertManager
	case InstallCAPIID:
		return facts.CAPI
	case InstallCAPHID:
		return facts.CAPH
	case EnsureWorkloadID:
		return facts.Workload
	default:
		return StageUnknown
	}
}
