package ownership

import (
	"context"
	"encoding/json"
	"errors"
)

// RecoveryAdapter fences surviving writers before restoration. Inspect must
// use fresh state and verify the before-image. Restore must be idempotent for
// the stable key; a lost reply is resolved by Inspect on the next invocation.
type RecoveryAdapter interface {
	Fence(context.Context) error
	Inspect(context.Context, Record) (Identity, bool, json.RawMessage, error)
	Restore(context.Context, Record, string) error
}

// Recover requires a fresh cleanup deadline and the same exclusive lease used
// for writes. Any error leaves the dirty marker and cleanup intent in place.
func (s Store) Recover(ctx context.Context, a RecoveryAdapter) error {
	if a == nil {
		return errors.New("missing recovery adapter")
	}

	if _, ok := ctx.Deadline(); !ok {
		return errors.New("recovery requires deadline")
	}

	j, err := s.read()
	if err != nil {
		return err
	}

	j.Dirty = true
	if err := s.write(j); err != nil {
		return err
	}

	return recoverJournalRecords(s, ctx, a, j)
}

func recoverJournalRecords(s Store, ctx context.Context, a RecoveryAdapter, j journal) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := a.Fence(ctx); err != nil {
		return err
	}

	for i := len(j.Records) - 1; i >= 0; i-- {
		r := j.Records[i]
		if r.Cleanup == statusVerified {
			continue
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		if r.Cleanup == "" {
			j.Records[i].Cleanup = "intent"
			if err := s.write(j); err != nil {
				return err
			}

			r = j.Records[i]
		}

		observed, observedErr := inspectRecoveryRecord(ctx, a, r)
		if observedErr != nil {
			return observedErr
		}

		j.Records[i].Cleanup = statusVerified

		j.Records[i].CleanupObserved = observed
		if err := s.write(j); err != nil {
			return err
		}
	}

	j.Dirty = false

	return s.write(j)
}

func inspectRecoveryRecord(ctx context.Context, a RecoveryAdapter, r Record) (json.RawMessage, error) {
	actual, done, observed, e := a.Inspect(ctx, r)
	if e != nil {
		return nil, e
	}

	if e := r.Owner.Match(actual); e != nil {
		return nil, e
	}

	if !done {
		if err := ctx.Err(); err != nil {
			return nil, err
		}

		if err := a.Restore(ctx, r, "restore/"+r.Key); err != nil {
			return nil, err
		}

		actual, done, observed, e = a.Inspect(ctx, r)
		if e != nil {
			return nil, e
		}

		if e := r.Owner.Match(actual); e != nil {
			return nil, e
		}
	}

	if !done || !json.Valid(observed) {
		return nil, errors.New("restoration was not verified")
	}

	return observed, nil
}
