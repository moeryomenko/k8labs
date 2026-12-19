// Package fixture provides guarded operations for experiment fixtures.
// Adapters are not wired to live execution until separately qualified.
package fixture

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

type ProfileState struct {
	Owner        ownership.Identity
	Version      string
	Profile      string
	OperationKey string
	Instance     string
}

// ProfileTransport must enforce the supplied complete state as an atomic
// precondition. A transport without compare-and-set support is not eligible.
type ProfileTransport interface {
	Observe(context.Context) (ProfileState, error)
	Set(context.Context, ProfileState, string, string) error
	Fence(context.Context) error
}
type ProfileFixture struct {
	Transport ProfileTransport
	Expected  ownership.Identity
}
type profileBefore struct {
	Profile string `json:"profile"`
}
type profilePreconditions struct {
	Version  string `json:"version"`
	Target   string `json:"target"`
	Instance string `json:"instance"`
}

func (f ProfileFixture) observe(ctx context.Context) (ProfileState, error) {
	if f.Transport == nil {
		return ProfileState{}, errors.New("missing profile transport")
	}

	if _, ok := ctx.Deadline(); !ok {
		return ProfileState{}, errors.New("profile operation requires deadline")
	}

	state, err := f.Transport.Observe(ctx)
	if err != nil {
		return state, err
	}

	if err := f.Expected.Match(state.Owner); err != nil {
		return state, err
	}

	if state.Version == "" || state.Profile == "" || state.Instance == "" {
		return state, errors.New("incomplete profile state")
	}

	return state, nil
}

// Prepare records the before-image before one CAS write and confirms readback.
// Caller holds the correct lease and must recover after any uncertain result.
func (f ProfileFixture) Prepare(ctx context.Context, store ownership.Store, key, target string) error {
	if key == "" || target == "" {
		return errors.New("missing operation identity or profile")
	}

	before, after, beforeErr := prepareProfileTransition(f, ctx, store, key, target)
	if beforeErr != nil {
		return beforeErr
	}

	if after.Profile != target || after.OperationKey != key || after.Instance == before.Instance {
		return errors.New("profile readback mismatch")
	}

	observed, _ := json.Marshal(profileBefore{after.Profile})

	return store.Advance(key, ownership.Verified, observed)
}

func prepareProfileTransition(
	f ProfileFixture,
	ctx context.Context,
	store ownership.Store,
	key, target string,
) (initialState, finalState ProfileState, transitionErr error) {
	before, err := f.observe(ctx)
	if err != nil {
		return ProfileState{}, ProfileState{}, err
	}

	if before.Profile == target {
		return ProfileState{}, ProfileState{}, errors.New(
			"target profile already active; restart provenance is not established",
		)
	}

	raw, _ := json.Marshal(profileBefore{before.Profile})
	conditions, _ := json.Marshal(profilePreconditions{Version: before.Version, Target: target, Instance: before.Instance})

	record := ownership.Record{
		Key:           key,
		Action:        schedulerProfileLabel,
		Owner:         before.Owner,
		Before:        raw,
		Preconditions: conditions,
	}
	if err := store.Begin(record); err != nil {
		return ProfileState{}, ProfileState{}, err
	}

	current, err := f.observe(ctx)
	if err != nil {
		return ProfileState{}, ProfileState{}, err
	}

	if current != before {
		return ProfileState{}, ProfileState{}, errors.New("profile changed before write")
	}

	if err = f.Transport.Set(ctx, before, target, key); err != nil {
		return ProfileState{}, ProfileState{}, fmt.Errorf("profile write uncertain: %w", err)
	}

	if err := store.Advance(key, ownership.Acknowledged, json.RawMessage(`{"acknowledged":true}`)); err != nil {
		return ProfileState{}, ProfileState{}, err
	}

	after, err := f.observe(ctx)
	if err != nil {
		return ProfileState{}, ProfileState{}, err
	}

	return before, after, nil
}

func (f ProfileFixture) Fence(ctx context.Context) error {
	if f.Transport == nil {
		return errors.New("missing profile transport")
	}

	return f.Transport.Fence(ctx)
}

func (f ProfileFixture) Inspect(
	ctx context.Context,
	r ownership.Record,
) (resultOwner ownership.Identity, resultFound bool, resultData json.RawMessage, resultErr error) {
	if r.Action != schedulerProfileLabel {
		return ownership.Identity{}, false, nil, errors.New("unexpected recovery action")
	}

	var before profileBefore
	if err := json.Unmarshal(r.Before, &before); err != nil || before.Profile == "" {
		return ownership.Identity{}, false, nil, errors.New("invalid profile before-image")
	}

	current, err := f.observe(ctx)
	if err != nil {
		return ownership.Identity{}, false, nil, err
	}

	if err := r.Owner.Match(current.Owner); err != nil {
		return ownership.Identity{}, false, nil, err
	}

	var pre profilePreconditions
	if err := json.Unmarshal(r.Preconditions, &pre); err != nil || pre.Target == "" || pre.Instance == "" ||
		pre.Version == "" {
		return ownership.Identity{}, false, nil, errors.New("invalid profile preconditions")
	}

	return compareRecoveryProfile(r, before, current, pre)
}

func compareRecoveryProfile(
	r ownership.Record,
	before profileBefore,
	current ProfileState,
	pre profilePreconditions,
) (profileOwner ownership.Identity, matchesBefore bool, profileData json.RawMessage, profileErr error) {
	if current.Profile == before.Profile {
		original := current.Instance == pre.Instance && current.Version == pre.Version
		restored := current.Instance != pre.Instance && current.OperationKey == "restore/"+r.Key
		// A failed restart can land back on baseline under our recorded key.
		// It is already restored, but only when the operation identity matches.
		failedToBaseline := current.Instance != pre.Instance && current.OperationKey == r.Key
		if !original && !restored && !failedToBaseline {
			return ownership.Identity{}, false, nil, errors.New("baseline changed outside recovery")
		}
	} else if current.OperationKey != r.Key || current.Instance == pre.Instance {
		return ownership.Identity{}, false, nil, errors.New("profile changed outside the recorded operation")
	}

	observed, _ := json.Marshal(profileBefore{current.Profile})

	return current.Owner, current.Profile == before.Profile, observed, nil
}

func (f ProfileFixture) Restore(ctx context.Context, r ownership.Record, key string) error {
	if r.Action != schedulerProfileLabel || key == "" {
		return errors.New("invalid restore action")
	}

	return restoreProfileState(f, ctx, r, key)
}

func restoreProfileState(f ProfileFixture, ctx context.Context, r ownership.Record, key string) error {
	var before profileBefore
	if err := json.Unmarshal(r.Before, &before); err != nil || before.Profile == "" {
		return errors.New("invalid profile before-image")
	}

	current, err := f.observe(ctx)
	if err != nil {
		return err
	}

	if err := validateProfileRestore(r, current); err != nil {
		return err
	}

	if err := f.Transport.Set(ctx, current, before.Profile, key); err != nil {
		return err
	}

	after, err := f.observe(ctx)
	if err != nil {
		return err
	}

	if after.Profile != before.Profile || after.Instance == current.Instance || after.OperationKey != key {
		return errors.New("restored scheduler restart not verified")
	}

	return nil
}

func validateProfileRestore(r ownership.Record, current ProfileState) error {
	if err := r.Owner.Match(current.Owner); err != nil {
		return err
	}

	var pre profilePreconditions
	if err := json.Unmarshal(r.Preconditions, &pre); err != nil || pre.Target == "" || current.Instance == pre.Instance ||
		current.OperationKey != r.Key {
		return errors.New("profile changed outside the recorded operation")
	}

	return nil
}
