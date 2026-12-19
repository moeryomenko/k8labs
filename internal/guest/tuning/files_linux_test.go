//go:build linux

package tuning

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestFileAdapterRestoresTemporaryBaseline(t *testing.T) {
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sched"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "sched", "cgroup_mode"), []byte("up smp concur max (tasks)\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "cpus"), []byte("0-3\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = root.Close() }()

	owner := ownership.Identity{Installation: "lab", Network: "n", ClusterUID: "c", OwnerUID: "node", Generation: 1}
	files := Files{
		Root:          root,
		ModePath:      "sched/cgroup_mode",
		MaskPath:      "cpus",
		ExpectedOwner: owner,
		ExpectedBoot:  bootLabel,
		Owner:         func(context.Context) (ownership.Identity, error) { return owner, nil },
		Boot:          func(context.Context) (string, error) { return bootLabel, nil },
		FenceWork:     func(context.Context) error { return nil },
	}
	s := Session{
		Store:  ownership.Store{Path: filepath.Join(t.TempDir(), "journal")},
		Env:    files,
		Owner:  owner,
		BootID: bootLabel,
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err = s.Apply(ctx, "mode", Resource{Kind: Mode}, json.RawMessage(`"smp"`)); err != nil {
		t.Fatal(err)
	}

	if err = s.Apply(ctx, "mask", Resource{Kind: CPUMask}, json.RawMessage(`"0-1"`)); err != nil {
		t.Fatal(err)
	}

	if err = s.Restore(ctx); err != nil {
		t.Fatal(err)
	}

	mode, err := os.ReadFile(filepath.Join(dir, "sched", "cgroup_mode"))
	if err != nil || strings.TrimSpace(string(mode)) != "tasks" {
		t.Fatalf("mode %q %v", mode, err)
	}

	mask, err := os.ReadFile(filepath.Join(dir, "cpus"))
	if err != nil || strings.TrimSpace(string(mask)) != "0-3" {
		t.Fatalf("mask %q %v", mask, err)
	}
}

func TestMalformedModeAndCPUMasks(t *testing.T) {
	if _, err := modeValue("(tasks) (smp)"); err == nil {
		t.Fatal("ambiguous active modes accepted")
	}

	for _, value := range []string{"3-1", "0-2,2", "999999999999999999999", "1,,2"} {
		if validCPUList(value) {
			t.Fatalf("invalid CPU list accepted: %s", value)
		}
	}
}
