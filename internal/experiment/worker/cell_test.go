package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type fakeEnvironment struct {
	owner               ownership.Identity
	values              map[tuning.Resource]json.RawMessage
	fenced, failRestore bool
	fences              int
}

func (f *fakeEnvironment) Inspect(_ context.Context, r tuning.Resource) (tuning.Observed, error) {
	v, ok := f.values[r]
	if !ok {
		return tuning.Observed{}, errors.New("unknown resource")
	}

	return tuning.Observed{Owner: f.owner, BootID: bootLabel, Value: v}, nil
}

func (f *fakeEnvironment) Write(_ context.Context, r tuning.Resource, old, next json.RawMessage, key string) error {
	if string(f.values[r]) != string(old) {
		return errors.New("changed precondition")
	}

	if f.failRestore && strings.HasPrefix(key, "restore/") {
		return errors.New("injected restore failure")
	}

	f.values[r] = append(json.RawMessage(nil), next...)

	return nil
}
func (f *fakeEnvironment) Fence(context.Context) error { f.fenced = true; f.fences++; return nil }
func fixture(t *testing.T) (Cell, *fakeEnvironment) {
	t.Helper()

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	owner := ownership.Identity{
		Installation: "lab",
		Network:      "net",
		ClusterUID:   "cluster",
		OwnerUID:     nodeLabel,
		Generation:   1,
	}
	env := &fakeEnvironment{
		owner: owner,
		values: map[tuning.Resource]json.RawMessage{
			{Kind: tuning.Mode}:                      json.RawMessage(`"tasks"`),
			{Kind: tuning.Cgroup, Name: statusOwned}: json.RawMessage(`"absent"`),
			{Kind: tuning.Cgroup, Name: otherLabel}:  json.RawMessage(`"present"`),
		},
	}

	return Cell{
		Session: tuning.Session{
			Store:  ownership.Store{Path: filepath.Join(dir, "journal")},
			Env:    env,
			Owner:  owner,
			BootID: bootLabel,
		},
		LeaseDir:       dir,
		MarkerDir:      dir,
		Node:           nodeLabel,
		RunID:          "run",
		ID:             "cell",
		Mode:           "smp",
		Group:          statusOwned,
		CleanupTimeout: time.Second,
	}, env
}

func TestCanceledDispatchRestoresAndCannotReplay(t *testing.T) {
	c, env := fixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	calls := 0

	err := c.Run(ctx, func(_ context.Context, key string) error {
		calls++

		if key != "cell" {
			t.Fatal(key)
		}

		cancel()

		return context.Canceled
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error %v", err)
	}

	if !env.fenced || string(env.values[tuning.Resource{Kind: tuning.Mode}]) != `"tasks"` ||
		string(env.values[tuning.Resource{Kind: tuning.Cgroup, Name: statusOwned}]) != `"absent"` ||
		string(env.values[tuning.Resource{Kind: tuning.Cgroup, Name: otherLabel}]) != `"present"` {
		t.Fatal("fixture not restored")
	}

	ctx2, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()

	if e := c.Run(ctx2, func(context.Context, string) error { calls++; return nil }); e == nil || calls != 1 {
		t.Fatalf("replay allowed: calls=%d err=%v", calls, e)
	}
}

func TestDirtyRestoreBlocksNextCell(t *testing.T) {
	c, env := fixture(t)
	env.failRestore = true

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := c.Run(ctx, func(context.Context, string) error { return nil }); err == nil {
		t.Fatal("restore failure hidden")
	}

	c.ID = "next"
	calls := 0
	fences := env.fences

	if err := c.Run(ctx, func(context.Context, string) error { calls++; return nil }); err == nil || calls != 0 {
		t.Fatal("dirty fixture dispatched")
	}

	if env.fences != fences {
		t.Fatal("dirty journal caused another fence")
	}
}

func TestExistingMarkerAndBadPathsBeforeEffects(t *testing.T) {
	c, env := fixture(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := os.WriteFile(filepath.Join(c.MarkerDir, c.ID+".json"), []byte("prior"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := c.Run(ctx, func(context.Context, string) error { return nil }); err == nil || env.fenced {
		t.Fatal("existing marker caused effects")
	}

	c.ID = otherLabel
	c.LeaseDir = filepath.Join(c.LeaseDir, "..", filepath.Base(c.LeaseDir))

	c.LeaseDir += "/.."
	if err := c.Run(ctx, func(context.Context, string) error { return nil }); err == nil || env.fenced {
		t.Fatal("noncanonical directory accepted")
	}
}

func TestMissingEnvironmentAndBootBeforeEffects(t *testing.T) {
	for _, which := range []string{"nil-env", "typed-nil-env", bootLabel} {
		t.Run(which, func(t *testing.T) {
			c, env := fixture(t)

			switch which {
			case "nil-env":
				c.Session.Env = nil
			case "typed-nil-env":
				var f *fakeEnvironment

				c.Session.Env = f
			case bootLabel:
				c.Session.BootID = ""
			}

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			if err := c.Run(ctx, func(context.Context, string) error { return nil }); err == nil || env.fenced {
				t.Fatal("invalid environment caused effects")
			}
		})
	}
}

func TestRequiresDeadlineBeforeEffects(t *testing.T) {
	c, env := fixture(t)
	if err := c.Run(context.Background(), func(context.Context, string) error { return nil }); err == nil || env.fenced {
		t.Fatal("missing deadline accepted")
	}
}

func TestInvalidModeBeforeEffects(t *testing.T) {
	c, env := fixture(t)
	c.Mode = "invalid"

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := c.Run(ctx, func(context.Context, string) error { return nil }); err == nil || env.fenced {
		t.Fatal("invalid mode caused effects")
	}
}

func TestExistingGroupIsNotAdopted(t *testing.T) {
	c, env := fixture(t)
	env.values[tuning.Resource{Kind: tuning.Cgroup, Name: statusOwned}] = json.RawMessage(`"present"`)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := c.Run(ctx, func(context.Context, string) error { return nil }); err == nil || env.fenced ||
		string(env.values[tuning.Resource{Kind: tuning.Mode}]) != `"tasks"` {
		t.Fatal("existing group was adopted or altered")
	}
}
