//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

// HostPhase is one owned effect and its fresh read-back. Observe must return
// the actual installation identity even when the expected effect is absent.
// Apply must honor cancellation and finish or fence its subprocesses before
// returning. A caller must treat uncertain work as requiring reconciliation.
type HostPhase struct {
	Observe func(context.Context) (ownership.Identity, bool, error)
	Apply   func(context.Context) error
}

// HostConvergence binds the host bring-up phases to one reviewed plan and
// one owned installation. Retain the same fence through Run and recovery.
type HostConvergence struct {
	Owner      ownership.Identity
	PlanDigest string
	JournalDir string
	Fence      Fence
	Network    HostPhase
	Install    HostPhase
	Start      HostPhase
}

const hostJournalName = "hostagent-operations.json"

var errHostIntentUnresolved = errors.New("HostAgent operation has unresolved intent")

// Run converges network, installation and the authenticated agent start in
// dependency order. A previous intent can be completed by fresh observation.
// It is never dispatched again while its postcondition remains unobserved.
func (c HostConvergence) Run(ctx context.Context) error {
	if err := c.validate(ctx); err != nil {
		return err
	}

	steps := []struct {
		id    string
		phase HostPhase
	}{
		{"network", c.Network},
		{"install", c.Install},
		{"start", c.Start},
	}
	next := 0

	driver := reconcile.Driver{
		Lock: func(ctx context.Context) (func(), error) {
			// The caller holds this fence over preparation and recovery too.
			return func() {}, c.Fence.Check(ctx)
		},
		Observe: func(ctx context.Context, _ reconcile.Goal) (reconcile.Observation, error) {
			if err := c.Fence.Check(ctx); err != nil {
				return reconcile.Observation{}, err
			}

			if next == len(steps) {
				return reconcile.Observation{Done: true}, nil
			}

			return reconcile.Observation{Selected: steps[next].id}, nil
		},
	}
	for _, step := range steps {
		driver.Actions = append(driver.Actions, reconcile.Action{
			ID: step.id,
			Run: func(ctx context.Context, _ *reconcile.LabOperation) (reconcile.Result, error) {
				done, err := c.applyPhase(ctx, step.id, step.phase)
				if err != nil {
					return reconcile.Result{}, err
				}

				if done {
					next++
					return reconcile.Result{}, nil
				}

				return reconcile.Result{RequeueAfter: time.Nanosecond}, nil
			},
		})
	}

	return driver.Run(ctx, reconcile.Up, c.PlanDigest)
}

func (c HostConvergence) validate(ctx context.Context) error {
	if err := validateInstallContext(ctx); err != nil {
		return err
	}

	if err := c.Owner.Validate(); err != nil {
		return err
	}

	if c.Fence == nil {
		return errors.New("host ownership fence required")
	}

	if !validDigest(c.PlanDigest) {
		return errors.New("invalid HostAgent plan digest")
	}

	for _, phase := range []HostPhase{c.Network, c.Install, c.Start} {
		if phase.Observe == nil || phase.Apply == nil {
			return errors.New("complete HostAgent phase required")
		}
	}

	return checkPrivateParent(c.JournalDir)
}

func (c HostConvergence) applyPhase(ctx context.Context, id string, phase HostPhase) (bool, error) {
	store, err := c.journal(ctx)
	if err != nil {
		return false, err
	}

	key := c.PlanDigest + "/" + id

	records, dirty, err := store.Read()
	if err != nil {
		return false, err
	}

	if dirty {
		return false, errors.New("HostAgent journal requires recovery")
	}

	record := ownership.Record{
		Key: key, Action: id, Owner: c.Owner,
		Before:        json.RawMessage(`{"converged":false}`),
		Preconditions: json.RawMessage(`{"owner":"exact","fence":"held"}`),
	}
	effect := c.phaseEffect(store, record, phase)

	for i := range records {
		prior := &records[i]
		if prior.Key != key {
			continue
		}

		if prior.State == ownership.Verified {
			return verifyHostPhase(ctx, effect, prior)
		}

		if prior.State == ownership.Intent {
			effect.Apply = func(context.Context, string) (json.RawMessage, error) {
				return nil, errHostIntentUnresolved
			}
		}

		return effect.Step(ctx)
	}

	return applyIfMissing(ctx, effect)
}

// A satisfied, exactly owned prerequisite can be re-observed even if a
// later phase still has unresolved intent. It needs no journal mutation.
func applyIfMissing(ctx context.Context, effect reconcile.OwnedEffect) (bool, error) {
	actual, done, _, err := effect.Inspect(ctx)
	if err != nil {
		return false, err
	}

	if err := effect.Record.Owner.Match(actual); err != nil {
		return false, err
	}

	if done {
		return true, nil
	}

	return effect.Step(ctx)
}

func verifyHostPhase(ctx context.Context, effect reconcile.OwnedEffect, prior *ownership.Record) (bool, error) {
	want := effect.Record
	if prior.Action != want.Action || prior.Owner != want.Owner || prior.Cleanup != "" ||
		!bytes.Equal(prior.Before, want.Before) || !bytes.Equal(prior.Preconditions, want.Preconditions) {
		return false, errors.New("verified HostAgent intent differs from the plan")
	}

	actual, done, _, err := effect.Inspect(ctx)
	if err != nil {
		return false, err
	}

	if err := want.Owner.Match(actual); err != nil {
		return false, err
	}

	if !done {
		return false, errors.New("verified HostAgent postcondition drifted")
	}

	return true, nil
}

func (c HostConvergence) journal(ctx context.Context) (ownership.Store, error) {
	store := ownership.Store{Path: filepath.Join(c.JournalDir, hostJournalName)}
	if err := c.Fence.Check(ctx); err != nil {
		return store, err
	}

	if err := checkPrivateParent(c.JournalDir); err != nil {
		return store, err
	}

	info, err := os.Lstat(store.Path)
	if errors.Is(err, os.ErrNotExist) {
		return store, nil
	}

	if err != nil {
		return store, err
	}

	return store, validateHostJournalFile(info)
}

func validateHostJournalFile(info os.FileInfo) error {
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.Mode().IsRegular() || info.Mode().Perm()&0o077 != 0 ||
		stat.Nlink != 1 || int(stat.Uid) != os.Geteuid() || info.Size() > 1<<20 {
		return errors.New("unsafe HostAgent journal")
	}

	return nil
}

func (c HostConvergence) phaseEffect(
	store ownership.Store, record ownership.Record, phase HostPhase,
) reconcile.OwnedEffect {
	const ready = `{"converged":true}`

	return reconcile.OwnedEffect{
		Journal: store,
		Record:  record,
		Inspect: func(ctx context.Context) (ownership.Identity, bool, json.RawMessage, error) {
			if err := c.Fence.Check(ctx); err != nil {
				return ownership.Identity{}, false, nil, err
			}

			owner, done, err := phase.Observe(ctx)
			if err != nil {
				return ownership.Identity{}, false, nil, err
			}

			return owner, done, json.RawMessage(ready), c.Fence.Check(ctx)
		},
		Apply: func(ctx context.Context, _ string) (json.RawMessage, error) {
			if err := c.Fence.Check(ctx); err != nil {
				return nil, err
			}

			if err := phase.Apply(ctx); err != nil {
				return nil, fmt.Errorf("HostAgent %s: %w", record.Action, err)
			}

			return json.RawMessage(`{"acknowledged":true}`), c.Fence.Check(ctx)
		},
	}
}
