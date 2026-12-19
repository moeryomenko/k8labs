package lab

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/reconcile"
)

// Adapter supplies fresh observations and narrowly scoped effects. Implementors
// must reject stale UIDs and generations at the effect boundary and provide an
// independently observed postcondition. No host adapters are registered here.
type Adapter interface {
	Observe(context.Context, Goal) (Observation, error)
	Intent(context.Context, Decision) (json.RawMessage, json.RawMessage, error)
	InspectEffect(context.Context, Decision) (ownership.Identity, bool, json.RawMessage, error)
	ApplyEffect(context.Context, Decision, string) (json.RawMessage, error)
}
type Executor struct {
	LeaseDir     string
	JournalPath  string
	PlanDigest   string
	OperationKey string
	Owner        ownership.Identity
	Adapter      Adapter
}

// Run holds the host and cluster leases through each fresh observation and
// guarded journaled effect. It requires a deadline and a caller-selected stable
// operation key. Inspect is intentionally a separate read-only path.
func (e Executor) Run(ctx context.Context, goal Goal) error {
	if err := validateLabExecutor(&e); err != nil {
		return err
	}
	var rg reconcile.Goal
	switch goal {
	case Up:
		rg = reconcile.Up
	case Down:
		rg = reconcile.Down
	case Restore:
		rg = reconcile.Restore
	default:
		return fmt.Errorf("unsupported lifecycle goal")
	}
	driver := reconcile.Driver{Lock: func(ctx context.Context) (func(), error) {
		return ownership.Acquire(
			ctx,
			e.LeaseDir,
			[]ownership.Scope{
				{Level: ownership.Host, Name: e.Owner.Installation},
				{Level: ownership.Cluster, Name: e.Owner.ClusterUID},
			},
		)
	}, Observe: func(ctx context.Context, _ reconcile.Goal) (reconcile.Observation, error) {
		if err := validateLabJournal(&e); err != nil {
			return reconcile.Observation{}, err
		}
		o, err := e.Adapter.Observe(ctx, goal)
		if err != nil {
			return reconcile.Observation{}, err
		}
		if goal == Restore || goal == Up && o.NamedSnapshot != "" {
			if err := ValidateRestore(e.Owner, o); err != nil {
				return reconcile.Observation{}, err
			}
		}
		if goal == Down && (o.SnapshotPublished || o.DisksReleased) {
			if err := ValidatePublication(e.Owner, e.PlanDigest, o); err != nil {
				return reconcile.Observation{}, err
			}
		}
		d, err := Decide(goal, e.Owner, o)
		if err != nil {
			return reconcile.Observation{}, err
		}
		switch d {
		case Noop:
			return reconcile.Observation{Done: true}, nil
		case Incomplete:
			return reconcile.Observation{}, fmt.Errorf("restore is incomplete")
		case Create, Publish, Release, Recover:
			return reconcile.Observation{Selected: string(d)}, nil
		default:
			return reconcile.Observation{}, fmt.Errorf("unsupported decision %s", d)
		}
	}}
	for _, d := range []Decision{Create, Publish, Release, Recover} {
		decision := d
		driver.Actions = append(
			driver.Actions,
			reconcile.Action{
				ID: string(decision),
				Run: func(ctx context.Context, _ *reconcile.LabOperation) (reconcile.Result, error) {
					fresh, err := e.Adapter.Observe(ctx, goal)
					if err != nil {
						return reconcile.Result{}, err
					}
					if goal == Restore || goal == Up && fresh.NamedSnapshot != "" {
						if err := ValidateRestore(e.Owner, fresh); err != nil {
							return reconcile.Result{}, err
						}
					}
					if goal == Down && (fresh.SnapshotPublished || fresh.DisksReleased) {
						if err := ValidatePublication(e.Owner, e.PlanDigest, fresh); err != nil {
							return reconcile.Result{}, err
						}
					}
					now, err := Decide(goal, e.Owner, fresh)
					if err != nil {
						return reconcile.Result{}, err
					}
					if now != decision {
						return reconcile.Result{}, fmt.Errorf("lifecycle decision changed before effect")
					}
					before, conditions, err := e.Adapter.Intent(ctx, decision)
					if err != nil {
						return reconcile.Result{}, err
					}
					if !nonEmptyObject(before) || !nonEmptyObject(conditions) {
						return reconcile.Result{}, fmt.Errorf("invalid before-image or preconditions")
					}
					wrapped, err := json.Marshal(struct {
						PlanDigest string             `json:"plan_sha256"`
						Owner      ownership.Identity `json:"owner"`
						Adapter    json.RawMessage    `json:"adapter"`
					}{e.PlanDigest, e.Owner, conditions})
					if err != nil {
						return reconcile.Result{}, err
					}
					effect := reconcile.OwnedEffect{
						Journal: ownership.Store{Path: e.JournalPath},
						Record: ownership.Record{
							Key:           e.OperationKey + "/" + string(decision),
							Action:        string(decision),
							Owner:         e.Owner,
							Before:        before,
							Preconditions: wrapped,
						},
						Inspect: func(ctx context.Context) (ownership.Identity, bool, json.RawMessage, error) {
							return e.Adapter.InspectEffect(ctx, decision)
						},
						Apply: func(ctx context.Context, key string) (json.RawMessage, error) {
							return e.Adapter.ApplyEffect(ctx, decision, key)
						},
					}
					done, err := effect.Step(ctx)
					if err != nil {
						return reconcile.Result{}, err
					}
					if !done {
						done, err = effect.Step(ctx)
						if err != nil {
							return reconcile.Result{}, err
						}
						if !done {
							return reconcile.Result{}, fmt.Errorf("effect not verified")
						}
					}
					return reconcile.Result{}, nil
				},
			},
		)
	}
	return driver.Run(ctx, rg, e.PlanDigest)
}

func validateLabJournal(e *Executor) error {
	records, dirty, readErr := (ownership.Store{Path: e.JournalPath}).Read()
	if readErr != nil {
		return readErr
	}
	if dirty {
		return fmt.Errorf("lab journal is dirty")
	}
	for i := range records {
		record := &records[i]
		if record.State != ownership.Verified && record.Cleanup != "verified" {
			return fmt.Errorf("unfinished journal requires recovery")
		}
	}
	return nil
}

func validateLabExecutor(e *Executor) error {
	if e.Adapter == nil || e.LeaseDir == "" || e.JournalPath == "" || !filepath.IsAbs(e.LeaseDir) ||
		!filepath.IsAbs(e.JournalPath) ||
		e.PlanDigest == "" ||
		e.OperationKey == "" {
		return fmt.Errorf("missing lifecycle inputs")
	}
	digest, err := hex.DecodeString(e.PlanDigest)
	if err != nil || len(digest) != 32 {
		return fmt.Errorf("invalid plan digest")
	}
	return nil
}

func nonEmptyObject(raw json.RawMessage) bool {
	var object map[string]json.RawMessage
	return json.Unmarshal(raw, &object) == nil && len(object) > 0
}

// Recover acquires the lifecycle lease and delegates fencing and reverse-order
// restoration to the supplied recovery adapter under the caller's fresh deadline.
func (e Executor) Recover(ctx context.Context, adapter ownership.RecoveryAdapter) error {
	if _, ok := ctx.Deadline(); !ok {
		return fmt.Errorf("recovery requires a deadline")
	}
	if adapter == nil || !filepath.IsAbs(e.LeaseDir) || !filepath.IsAbs(e.JournalPath) || e.PlanDigest == "" {
		return fmt.Errorf("missing recovery inputs")
	}
	return recoverOwnedOperations(e, ctx, adapter)
}

func recoverOwnedOperations(e Executor, ctx context.Context, adapter ownership.RecoveryAdapter) error {
	release, err := ownership.Acquire(
		ctx,
		e.LeaseDir,
		[]ownership.Scope{
			{Level: ownership.Host, Name: e.Owner.Installation},
			{Level: ownership.Cluster, Name: e.Owner.ClusterUID},
		},
	)
	if err != nil {
		return err
	}
	defer release()
	store := ownership.Store{Path: e.JournalPath}
	records, _, err := store.Read()
	if err != nil {
		return err
	}
	for i := range records {
		r := &records[i]
		if err = e.Owner.Match(r.Owner); err != nil {
			return fmt.Errorf("recovery owner mismatch: %w", err)
		}
		var p struct {
			PlanDigest string `json:"plan_sha256"`
		}
		if err = json.Unmarshal(r.Preconditions, &p); err != nil || p.PlanDigest != e.PlanDigest {
			return fmt.Errorf("recovery plan digest mismatch")
		}
	}
	return store.Recover(ctx, adapter)
}
