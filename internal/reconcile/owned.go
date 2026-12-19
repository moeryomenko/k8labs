package reconcile

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

// OwnedEffect persists intent before applying an idempotent operation. Inspect
// must fetch fresh state and establish the postcondition and exact owner. The
// caller holds the same lease around this method and all associated reads.
type OwnedEffect struct {
	Journal ownership.Store
	Record  ownership.Record
	Inspect func(context.Context) (ownership.Identity, bool, json.RawMessage, error)
	Apply   func(context.Context, string) (json.RawMessage, error)
}

func (e OwnedEffect) Step(ctx context.Context) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}

	if e.Inspect == nil || e.Apply == nil {
		return false, errors.New("missing effect adapter")
	}

	records, dirty, err := e.Journal.Read()
	if err != nil {
		return false, err
	}

	found, foundErr := findExistingIntent(e, records, dirty)
	if foundErr != nil {
		return false, foundErr
	}

	actual, done, observed, err := e.Inspect(ctx)
	if err != nil {
		return false, err
	}

	if err := e.Record.Owner.Match(actual); err != nil {
		return false, err
	}

	return reconcileObservedEffect(e, ctx, found, done, observed)
}

func findExistingIntent(e OwnedEffect, records []ownership.Record, dirty bool) (*ownership.Record, error) {
	if dirty {
		return nil, errors.New("journal is dirty")
	}

	var found *ownership.Record

	for i := range records {
		r := &records[i]
		if r.Key == e.Record.Key {
			found = r
		} else if r.State != ownership.Verified && r.Cleanup != "verified" {
			return nil, errors.New("another operation is unresolved")
		}
	}

	if err := validateExistingIntent(e, found); err != nil {
		return nil, err
	}

	return found, nil
}

func reconcileObservedEffect(
	e OwnedEffect,
	ctx context.Context,
	found *ownership.Record,
	done bool,
	observed json.RawMessage,
) (bool, error) {
	if found != nil && found.State == ownership.Verified {
		if !done {
			return false, errors.New("verified postcondition drifted")
		}

		return true, nil
	}

	if found != nil && done {
		if !json.Valid(observed) {
			return false, errors.New("missing observed postcondition")
		}

		if found.State == ownership.Intent {
			if err := e.Journal.Advance(found.Key, ownership.Acknowledged, json.RawMessage(`{"source":"observation"}`)); err != nil {
				return false, err
			}
		}

		if err := e.Journal.Advance(found.Key, ownership.Verified, observed); err != nil {
			return false, err
		}

		return true, nil
	}

	return applyOwnedOperation(e, ctx, found, done)
}

func validateExistingIntent(e OwnedEffect, found *ownership.Record) error {
	if found != nil && found.Cleanup != "" {
		return errors.New("operation is being or has been restored")
	}

	if found != nil &&
		(found.Action != e.Record.Action || found.Owner != e.Record.Owner || !equalJSON(found.Before, e.Record.Before) || !equalJSON(found.Preconditions, e.Record.Preconditions)) {
		return errors.New("operation key reused with different intent")
	}

	return nil
}

func applyOwnedOperation(e OwnedEffect, ctx context.Context, found *ownership.Record, done bool) (bool, error) {
	if found != nil && found.State == ownership.Acknowledged {
		return false, errors.New("acknowledged effect not yet observed")
	}

	if found == nil {
		if done {
			return true, nil
		}

		if err := e.Journal.Begin(e.Record); err != nil {
			return false, err
		}
	}

	if err := ctx.Err(); err != nil {
		return false, err
	}

	reply, err := e.Apply(ctx, e.Record.Key)
	if err != nil {
		return false, err
	}

	if !json.Valid(reply) {
		return false, fmt.Errorf("invalid acknowledgment")
	}

	if err := e.Journal.Advance(e.Record.Key, ownership.Acknowledged, reply); err != nil {
		return false, err
	}

	return false, nil
}

func equalJSON(a, b json.RawMessage) bool {
	if !json.Valid(a) || !json.Valid(b) {
		return false
	}

	var av, bv any

	da, db := json.NewDecoder(bytes.NewReader(a)), json.NewDecoder(bytes.NewReader(b))
	da.UseNumber()
	db.UseNumber()

	if da.Decode(&av) != nil || db.Decode(&bv) != nil {
		return false
	}

	aa, err := json.Marshal(av)
	if err != nil {
		return false
	}

	bb, err := json.Marshal(bv)

	return err == nil && bytes.Equal(aa, bb)
}
