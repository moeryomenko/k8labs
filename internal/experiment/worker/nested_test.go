//go:build linux

package worker

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type treeFixture struct {
	parents map[string]string
	groups  map[string]tuning.GroupConfig
	events  []string
	partial bool
}

func (f *treeFixture) Present(_ context.Context, n string) (bool, error) {
	_, ok := f.groups[n]
	return ok, nil
}

func (f *treeFixture) Create(_ context.Context, n string) error {
	if _, ok := f.groups[n]; ok {
		return errors.New("exists")
	}

	if p := f.parents[n]; p != "" {
		v, ok := f.groups[p]
		if !ok || !v.Subtree {
			return errors.New("parent unavailable")
		}
	}

	f.groups[n] = tuning.GroupConfig{Weight: 100, CPUMax: unlimitedCPUQuota}
	f.events = append(f.events, "create/"+n)

	return nil
}

func (f *treeFixture) Remove(_ context.Context, n string) error {
	for child, parent := range f.parents {
		if parent == n {
			if _, ok := f.groups[child]; ok {
				return errors.New("child remains")
			}
		}
	}

	if _, ok := f.groups[n]; !ok {
		return errors.New("missing")
	}

	delete(f.groups, n)
	f.events = append(f.events, "remove/"+n)

	return nil
}

func (f *treeFixture) ReadConfig(_ context.Context, n string) (tuning.GroupConfig, error) {
	v, ok := f.groups[n]
	if !ok {
		return v, errors.New("missing")
	}

	return v, nil
}

func (f *treeFixture) WriteConfig(_ context.Context, n string, b, a tuning.GroupConfig, _ string) error {
	if f.groups[n] != b {
		return errors.New("drift")
	}

	if f.partial {
		a.Weight = 777
		f.groups[n] = a

		return errors.New("partial write")
	}

	f.groups[n] = a
	f.events = append(f.events, "config/"+n)

	return nil
}

type fakeGovernor struct{ state tuning.GovernorConfig }

func (g *fakeGovernor) Read(context.Context) (tuning.GovernorConfig, error) { return g.state, nil }
func (g *fakeGovernor) Switch(_ context.Context, b, a tuning.GovernorConfig, key string) error {
	if g.state != b || key == "" {
		return errors.New("governor drift")
	}

	g.state = a

	return nil
}

type fakeModule struct {
	state tuning.GovernorConfig
	ops   []string
}

func (f *fakeModule) Read(context.Context) (tuning.GovernorConfig, error) { return f.state, nil }
func (f *fakeModule) Load(_ context.Context, v tuning.GovernorConfig, key string) error {
	f.ops = append(f.ops, key)
	f.state = v

	return nil
}

func (f *fakeModule) Unload(_ context.Context, key string) error {
	f.ops = append(f.ops, key)
	f.state = tuning.GovernorConfig{}

	return nil
}

func TestScopedGovernorTransition(t *testing.T) {
	before := tuning.GovernorConfig{Loaded: true, IntervalMS: 2000, High: 500, Low: 100}
	after := tuning.GovernorConfig{Loaded: true, IntervalMS: 1000, High: 600, Low: 200}
	m := &fakeModule{state: before}
	g := ScopedGovernorDriver{Module: m, Verify: func(context.Context) error { return nil }}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := g.Switch(ctx, before, after, "op"); err != nil {
		t.Fatal(err)
	}

	if m.state != after || !reflect.DeepEqual(m.ops, []string{"op/unload", "op/load"}) {
		t.Fatal(m)
	}

	if err := g.Switch(ctx, before, after, "wrong"); err == nil {
		t.Fatal("stale before-image accepted")
	}

	if err := g.Switch(ctx, after, before, "restore"); err != nil || m.state != before {
		t.Fatal(m, err)
	}
}

func TestNestedGroupsGovernorAndCanceledRecovery(t *testing.T) {
	c, base := fixture(t)
	tree := &treeFixture{parents: map[string]string{childLabel: statusOwned}, groups: map[string]tuning.GroupConfig{}}
	gov := &fakeGovernor{state: tuning.GovernorConfig{Loaded: true, IntervalMS: 2000, High: 500, Low: 100}}
	identity := func(context.Context) (ownership.Identity, string, error) { return c.Session.Owner, bootLabel, nil }
	c.Session.Env = GroupEnvironment{
		Base:     GovernorEnvironment{Base: base, Driver: gov, Identity: identity},
		FS:       tree,
		ConfigFS: tree,
		Allowed:  map[string]bool{statusOwned: true, childLabel: true},
		Identity: identity,
	}
	c.Groups = []string{statusOwned, childLabel}
	c.Configs = map[string]tuning.GroupConfig{
		statusOwned: {Weight: 400, CPUMax: unlimitedCPUQuota, Subtree: true},
		childLabel:  {Weight: 100, CPUMax: "50000 100000"},
	}
	original := gov.state
	c.Governor = &tuning.GovernorConfig{Loaded: true, IntervalMS: 1000, High: 600, Low: 200}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	err := c.Run(ctx, func(context.Context, string) error {
		if !tree.groups[statusOwned].Subtree || tree.groups[childLabel].CPUMax != "50000 100000" || gov.state != *c.Governor {
			t.Fatal("fixture not prepared")
		}

		cancel()

		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}

	if len(tree.groups) != 0 || gov.state != original || !base.fenced {
		t.Fatal("fixture not restored")
	}

	want := []string{
		"create/owned",
		"config/owned",
		"create/child",
		"config/child",
		"config/child",
		"remove/child",
		"config/owned",
		"remove/owned",
	}
	if !reflect.DeepEqual(tree.events, want) {
		t.Fatalf("%v", tree.events)
	}
}

func TestPartialControllerWriteLeavesDirtyBarrier(t *testing.T) {
	c, base := fixture(t)
	tree := &treeFixture{groups: map[string]tuning.GroupConfig{}, partial: true}
	identity := func(context.Context) (ownership.Identity, string, error) { return c.Session.Owner, bootLabel, nil }
	c.Session.Env = GroupEnvironment{
		Base:     base,
		FS:       tree,
		ConfigFS: tree,
		Allowed:  map[string]bool{statusOwned: true},
		Identity: identity,
	}
	c.Configs = map[string]tuning.GroupConfig{statusOwned: {Weight: 400, CPUMax: unlimitedCPUQuota}}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	calls := 0
	if err := c.Run(ctx, func(context.Context, string) error { calls++; return nil }); err == nil || calls != 0 {
		t.Fatal("partial write dispatched")
	}

	c.ID = "next"
	if err := c.Run(ctx, func(context.Context, string) error { calls++; return nil }); err == nil || calls != 0 {
		t.Fatal("dirty fixture dispatched")
	}
}
