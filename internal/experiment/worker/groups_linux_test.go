//go:build linux

package worker

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

type fakeGroups struct {
	exists     map[string]bool
	events     []string
	failRemove bool
}

func (f *fakeGroups) Present(_ context.Context, name string) (bool, error) {
	return f.exists[name], nil
}

func (f *fakeGroups) Create(_ context.Context, name string) error {
	if f.exists[name] {
		return errors.New("exists")
	}

	f.exists[name] = true
	f.events = append(f.events, "create/"+name)

	return nil
}

func (f *fakeGroups) Remove(_ context.Context, name string) error {
	if f.failRemove {
		return errors.New("injected remove failure")
	}

	if !f.exists[name] {
		return errors.New("missing")
	}

	delete(f.exists, name)
	f.events = append(f.events, "remove/"+name)

	return nil
}

func TestGroupEnvironmentJournalsAndRestores(t *testing.T) {
	cell, base := fixture(t)
	fs := &fakeGroups{exists: map[string]bool{}}
	cell.Groups = []string{statusOwned, secondLabel}
	cell.Session.Env = GroupEnvironment{
		Base:     base,
		FS:       fs,
		Allowed:  map[string]bool{statusOwned: true, secondLabel: true},
		Identity: func(context.Context) (ownership.Identity, string, error) { return cell.Session.Owner, bootLabel, nil },
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := cell.Run(ctx, func(context.Context, string) error { return nil }); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(fs.events, []string{"create/owned", "create/second", "remove/second", "remove/owned"}) ||
		len(fs.exists) != 0 ||
		!base.fenced {
		t.Fatalf("events=%v groups=%v fenced=%v", fs.events, fs.exists, base.fenced)
	}
}

func TestGroupEnvironmentRejectsUnownedAndNonCgroupFS(t *testing.T) {
	cell, base := fixture(t)
	fs := &fakeGroups{exists: map[string]bool{}}
	cell.Session.Env = GroupEnvironment{
		Base:     base,
		FS:       fs,
		Allowed:  map[string]bool{},
		Identity: func(context.Context) (ownership.Identity, string, error) { return cell.Session.Owner, bootLabel, nil },
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := cell.Run(ctx, func(context.Context, string) error { return nil }); err == nil || len(fs.events) != 0 ||
		base.fenced {
		t.Fatal("unowned group caused effects")
	}

	linux := LinuxGroupFS{Root: t.TempDir(), Verify: func(context.Context, string, string) error { return nil }}
	if _, err := linux.Present(ctx, statusOwned); err == nil {
		t.Fatal("temporary non-cgroup filesystem accepted")
	}
}
