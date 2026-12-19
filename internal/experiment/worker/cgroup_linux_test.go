//go:build linux

package worker

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

func TestCgroupAttachmentUsesOwnedTemporaryGroup(t *testing.T) {
	c, env := fixture(t)

	id, err := guest.ObserveProcess(os.Getpid())
	if err != nil {
		t.Fatal(err)
	}

	c.Session.BootID = id.BootID
	// This test environment reports the current boot without touching cgroupfs.
	env.values[tuning.Resource{Kind: tuning.Cgroup, Name: statusOwned}] = json.RawMessage(`"present"`)
	delete(env.values, tuning.Resource{Kind: tuning.Cgroup, Name: otherLabel})
	wrapped := &bootEnvironment{fakeEnvironment: env, boot: id.BootID}
	c.Session.Env = wrapped
	root := t.TempDir()
	group := filepath.Join(root, statusOwned)

	other := filepath.Join(root, otherLabel)
	for _, p := range []string{group, other} {
		if err = os.Mkdir(p, 0o700); err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(filepath.Join(p, "cgroup.procs"), nil, 0o600); err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(filepath.Join(p, "cpu.stat"), []byte("usage_usec 10\nuser_usec 7\nsystem_usec 3\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	a := CgroupAttacher{
		Root:    root,
		Session: c.Session,
		VerifyScope: func(_ context.Context, gotRoot, gotGroup string) error {
			if gotRoot != root || gotGroup != statusOwned {
				return errors.New("outside owned scope")
			}

			return nil
		},
	}
	if err = a.Attach(context.Background(), statusOwned, os.Getpid()); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(group, "cgroup.procs"))
	if err != nil || strings.TrimSpace(string(raw)) != strconv.Itoa(os.Getpid()) {
		t.Fatalf("membership %q: %v", raw, err)
	}

	raw, err = os.ReadFile(filepath.Join(other, "cgroup.procs"))
	if err != nil || len(raw) != 0 {
		t.Fatal("unrelated group changed")
	}

	if err = a.Attach(context.Background(), otherLabel, os.Getpid()); err == nil {
		t.Fatal("unowned state accepted")
	}

	before, err := a.ReadCounters(context.Background(), statusOwned)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(group, "cpu.stat"), []byte("usage_usec 16\nuser_usec 11\nsystem_usec 5\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	after, err := a.ReadCounters(context.Background(), statusOwned)
	if err != nil {
		t.Fatal(err)
	}

	delta, err := tuning.CPUStatDelta(before, after)
	if err != nil || delta["usage_usec"] != 6 {
		t.Fatalf("delta %v: %v", delta, err)
	}

	if _, err = tuning.CPUStatDelta(after, before); err == nil {
		t.Fatal("counter reset accepted")
	}
}

func TestNestedDescendantFenceWithTemporaryFiles(t *testing.T) {
	c, env := fixture(t)
	env.values[tuning.Resource{Kind: tuning.Cgroup, Name: childLabel}] = json.RawMessage(`"present"`)
	root := t.TempDir()

	dir := filepath.Join(root, statusOwned, childLabel)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	for name, value := range map[string]string{"cgroup.events": "populated 0\n", "cgroup.kill": "0"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(value), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	other := filepath.Join(root, "unrelated")
	if err := os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(other, "cgroup.kill"), []byte("0"), 0o600); err != nil {
		t.Fatal(err)
	}

	a := CgroupAttacher{
		Root:    root,
		Session: c.Session,
		Parents: map[string]string{childLabel: statusOwned},
		VerifyScope: func(_ context.Context, r, n string) error {
			if r != root || (n != statusOwned && n != childLabel) {
				return errors.New("outside scope")
			}

			return nil
		},
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	empty, err := a.GroupEmpty(ctx, childLabel)
	if err != nil || !empty {
		t.Fatal(empty, err)
	}

	if err = a.FenceGroup(ctx, childLabel); err != nil {
		t.Fatal(err)
	}

	b, err := os.ReadFile(filepath.Join(dir, "cgroup.kill"))
	if err != nil || string(b) != "1" {
		t.Fatal(string(b), err)
	}

	b, err = os.ReadFile(filepath.Join(other, "cgroup.kill"))
	if err != nil || string(b) != "0" {
		t.Fatal("unrelated group changed")
	}

	if err = a.FenceGroup(context.Background(), childLabel); err == nil {
		t.Fatal("unbounded fence accepted")
	}
}

type bootEnvironment struct {
	*fakeEnvironment
	boot string
}

func (b *bootEnvironment) Inspect(ctx context.Context, r tuning.Resource) (tuning.Observed, error) {
	o, e := b.fakeEnvironment.Inspect(ctx, r)
	o.BootID = b.boot

	return o, e
}
