package worker

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

// GovernorDriver is bound to the held writer fence and an owned guest. Switch
// must compare the exact before-image, perform the keyed change once, and
// return only after a fresh read confirms the requested state.
type GovernorDriver interface {
	Read(context.Context) (tuning.GovernorConfig, error)
	Switch(context.Context, tuning.GovernorConfig, tuning.GovernorConfig, string) error
}

// GovernorModule is a narrowly scoped module adapter. Implementations must
// not operate on a module other than the owned guest's steal governor.
type GovernorModule interface {
	Read(context.Context) (tuning.GovernorConfig, error)
	Load(context.Context, tuning.GovernorConfig, string) error
	Unload(context.Context, string) error
}

// ScopedGovernorDriver performs a checked transition through injected module
// operations. A partial failure is intentionally left for journal recovery;
// the journal remains dirty if the intermediate state cannot be verified.
type ScopedGovernorDriver struct {
	Module GovernorModule
	Verify func(context.Context) error
}

func (g ScopedGovernorDriver) Read(ctx context.Context) (tuning.GovernorConfig, error) {
	var zero tuning.GovernorConfig
	if nilValue(g.Module) || g.Verify == nil {
		return zero, errors.New("missing governor module scope")
	}

	if err := g.Verify(ctx); err != nil {
		return zero, err
	}

	value, err := g.Module.Read(ctx)
	if err != nil {
		return zero, err
	}

	raw, err := json.Marshal(value)
	if err != nil {
		return zero, err
	}

	if err := tuning.Validate(tuning.Resource{Kind: tuning.Governor}, raw); err != nil {
		return zero, err
	}

	if inconsistentLoadState(value) {
		return zero, errors.New("unloaded governor has parameters")
	}

	if err := g.Verify(ctx); err != nil {
		return zero, err
	}

	return value, nil
}

func inconsistentLoadState(value tuning.GovernorConfig) bool {
	return !value.Loaded && (value.IntervalMS != 0 || value.High != 0 || value.Low != 0)
}

func (g ScopedGovernorDriver) Switch(ctx context.Context, before, after tuning.GovernorConfig, key string) error {
	if key == "" {
		return errors.New("missing governor operation key")
	}

	if err := validateGovernorAfter(after); err != nil {
		return err
	}

	current, err := g.Read(ctx)
	if err != nil {
		return err
	}

	if current != before {
		return errors.New("governor before-image changed")
	}

	if current == after {
		return nil
	}

	if err := g.unloadIfLoaded(ctx, &current, key); err != nil {
		return err
	}

	if err := g.loadIfNeeded(ctx, after, key); err != nil {
		return err
	}

	current, err = g.Read(ctx)
	if err != nil {
		return err
	}

	if current != after {
		return errors.New("governor transition not observed")
	}

	return nil
}

func validateGovernorAfter(after tuning.GovernorConfig) error {
	raw, err := json.Marshal(after)
	if err != nil {
		return err
	}

	if err := tuning.Validate(tuning.Resource{Kind: tuning.Governor}, raw); err != nil {
		return err
	}

	if inconsistentLoadState(after) {
		return errors.New("unloaded governor has parameters")
	}

	return nil
}

func (g ScopedGovernorDriver) unloadIfLoaded(
	ctx context.Context,
	current *tuning.GovernorConfig,
	key string,
) error {
	if !current.Loaded {
		return nil
	}

	if err := g.Verify(ctx); err != nil {
		return err
	}

	if err := g.Module.Unload(ctx, key+"/unload"); err != nil {
		return err
	}

	next, err := g.Read(ctx)
	if err != nil {
		return err
	}

	*current = next
	if current.Loaded {
		return errors.New("governor unload not observed")
	}

	return nil
}

func (g ScopedGovernorDriver) loadIfNeeded(ctx context.Context, after tuning.GovernorConfig, key string) error {
	if !after.Loaded {
		return nil
	}

	if err := g.Verify(ctx); err != nil {
		return err
	}

	return g.Module.Load(ctx, after, key+"/load")
}

type GovernorEnvironment struct {
	Base     tuning.Environment
	Driver   GovernorDriver
	Identity func(context.Context) (ownership.Identity, string, error)
}

func (g GovernorEnvironment) Inspect(ctx context.Context, r tuning.Resource) (tuning.Observed, error) {
	if r.Kind != tuning.Governor {
		if nilValue(g.Base) {
			return tuning.Observed{}, errors.New("missing base environment")
		}

		return g.Base.Inspect(ctx, r)
	}

	return inspectGovernor(g, ctx)
}

func inspectGovernor(g GovernorEnvironment, ctx context.Context) (tuning.Observed, error) {
	if err := ctx.Err(); err != nil {
		return tuning.Observed{}, err
	}

	if nilValue(g.Driver) || g.Identity == nil {
		return tuning.Observed{}, errors.New("missing governor scope")
	}

	owner, boot, err := g.Identity(ctx)
	if err != nil {
		return tuning.Observed{}, err
	}

	state, err := g.Driver.Read(ctx)
	if err != nil {
		return tuning.Observed{}, err
	}

	again, bootAgain, err := g.Identity(ctx)
	if err != nil {
		return tuning.Observed{}, err
	}

	if owner.Match(again) != nil || boot != bootAgain {
		return tuning.Observed{}, errors.New("governor identity changed during read")
	}

	raw, err := json.Marshal(state)

	return tuning.Observed{Owner: owner, BootID: boot, Value: raw}, err
}

func (g GovernorEnvironment) Write(
	ctx context.Context,
	r tuning.Resource,
	old, next json.RawMessage,
	key string,
) error {
	if r.Kind != tuning.Governor {
		if nilValue(g.Base) {
			return errors.New("missing base environment")
		}

		return g.Base.Write(ctx, r, old, next, key)
	}

	if key == "" {
		return errors.New("missing governor key")
	}

	if err := tuning.Validate(r, next); err != nil {
		return err
	}

	return writeGovernor(g, ctx, r, old, next, key)
}

func writeGovernor(
	g GovernorEnvironment,
	ctx context.Context,
	r tuning.Resource,
	old, next json.RawMessage,
	key string,
) error {
	obs, err := g.Inspect(ctx, r)
	if err != nil {
		return err
	}

	var before, after, current tuning.GovernorConfig
	if json.Unmarshal(old, &before) != nil || json.Unmarshal(next, &after) != nil ||
		json.Unmarshal(obs.Value, &current) != nil ||
		before != current {
		return errors.New("governor precondition changed")
	}

	if err := g.Driver.Switch(ctx, before, after, key); err != nil {
		return err
	}

	obs, err = g.Inspect(ctx, r)
	if err != nil {
		return err
	}

	if json.Unmarshal(obs.Value, &current) != nil || current != after {
		return errors.New("governor readback mismatch")
	}

	return nil
}

func (g GovernorEnvironment) Fence(ctx context.Context) error {
	if nilValue(g.Base) {
		return errors.New("missing base environment")
	}

	return g.Base.Fence(ctx)
}
