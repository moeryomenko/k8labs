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
func (g GovernorEnvironment) Write(ctx context.Context, r tuning.Resource, old, next json.RawMessage, key string) error {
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
	obs, err := g.Inspect(ctx, r)
	if err != nil {
		return err
	}
	var before, after, current tuning.GovernorConfig
	if json.Unmarshal(old, &before) != nil || json.Unmarshal(next, &after) != nil || json.Unmarshal(obs.Value, &current) != nil || before != current {
		return errors.New("governor precondition changed")
	}
	if err = g.Driver.Switch(ctx, before, after, key); err != nil {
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
