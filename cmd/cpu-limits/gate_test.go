package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func gateFixture(t *testing.T) string {
	t.Helper()
	root := t.TempDir()

	files := map[string]string{
		controllersPath:                           "cpu io memory\n",
		kernelReleasePath:                         "test-kernel\n",
		"sys/kernel/debug/sched/cgroup_mode":      "concur\n",
		"sys/kernel/debug/sched/base_slice_ns":    "3000000\n",
		"sys/fs/cgroup/kubepods.slice/cpu.max":    "max 100000\n",
		"sys/fs/cgroup/kubepods.slice/cpu.weight": "100\n",
		"fixtures/input.mp4":                      "fixture",
		"usr/bin/bpftrace":                        binDir,
		"usr/bin/perf":                            binDir,
		"usr/bin/wrk2":                            binDir,
	}
	for p, v := range files {
		dest := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			t.Fatal(err)
		}

		mode := os.FileMode(0o644)
		if strings.HasPrefix(p, "usr/bin/") {
			mode = 0o755
		}

		if err := os.WriteFile(dest, []byte(v), mode); err != nil {
			t.Fatal(err)
		}
	}

	return root
}

func TestGateRejectsLinkAndFIFO(t *testing.T) {
	for _, kind := range []string{symlinkLabel, "fifo"} {
		t.Run(kind, func(t *testing.T) {
			root := gateFixture(t)

			path := filepath.Join(root, "sys", "fs", "cgroup", "cgroup.controllers")
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}

			var err error
			if kind == "fifo" {
				err = unix.Mkfifo(path, 0o600)
			} else {
				err = os.Symlink(filepath.Join(t.TempDir(), "outside"), path)
			}

			if err != nil {
				t.Fatal(err)
			}

			if got := inspectGate(root, false); got.Status != statusFAIL {
				t.Fatalf("%s accepted", kind)
			}
		})
	}
}

func TestGateRejectsControllerAndEmptyKernel(t *testing.T) {
	for path, value := range map[string]string{
		controllersPath:   "io memory\n",
		kernelReleasePath: " \n",
	} {
		t.Run(path, func(t *testing.T) {
			root := gateFixture(t)
			if err := os.WriteFile(filepath.Join(root, path), []byte(value), 0o644); err != nil {
				t.Fatal(err)
			}

			if got := inspectGate(root, false); got.Status != statusFAIL {
				t.Fatalf("invalid %s accepted", path)
			}
		})
	}
}

func TestGateFakeRoot(t *testing.T) {
	root := gateFixture(t)

	result := inspectGate(root, true)
	if result.Status != statusPASS || len(result.Checks) != 13 {
		t.Fatalf("%+v", result)
	}

	for _, check := range result.Checks {
		if check.Name == "kernel_release" && check.Detail != "test-kernel" {
			t.Fatalf("bad release detail: %+v", check)
		}

		if check.Name == "command_perf" && check.Detail != "/usr/bin/perf" {
			t.Fatalf("bad command detail: %+v", check)
		}
	}

	path := filepath.Join(t.TempDir(), "gate.json")

	var out bytes.Buffer
	if err := run(context.Background(), []string{"gate", "--root", root, "--focused", jsonFlag, path}, &out); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var got gateResult
	if err = json.Unmarshal(data, &got); err != nil || got.Status != statusPASS {
		t.Fatalf("%s %v", data, err)
	}

	if err = os.Remove(filepath.Join(root, "usr", binDir, "perf")); err != nil {
		t.Fatal(err)
	}

	out.Reset()

	if err = run(context.Background(), []string{"gate", "--root", root, jsonFlag, path}, &out); err == nil {
		t.Fatal("missing command accepted")
	}

	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	if err = json.Unmarshal(data, &got); err != nil || got.Status != statusFAIL {
		t.Fatalf("%s %v", data, err)
	}
}

func TestGateRejectsMissingAndReadonly(t *testing.T) {
	for _, path := range []string{controllersPath, kernelReleasePath, "sys/kernel/debug/sched/cgroup_mode", "sys/kernel/debug/sched/base_slice_ns", "sys/fs/cgroup/kubepods.slice/cpu.max", "sys/fs/cgroup/kubepods.slice/cpu.weight", "fixtures/input.mp4", "usr/bin/bpftrace", "usr/bin/perf", "usr/bin/wrk2"} {
		t.Run(path, func(t *testing.T) {
			root := gateFixture(t)
			if err := os.Remove(filepath.Join(root, path)); err != nil {
				t.Fatal(err)
			}

			if got := inspectGate(root, false); got.Status != statusFAIL {
				t.Fatal("missing dependency accepted")
			}
		})
	}

	root := gateFixture(t)
	if err := os.Chmod(filepath.Join(root, "sys", "kernel", "debug", "sched", "cgroup_mode"), 0o444); err != nil {
		t.Fatal(err)
	}

	if got := inspectGate(root, true); got.Status != statusFAIL {
		t.Fatal("readonly control accepted")
	}

	root = gateFixture(t)
	if err := os.Chmod(filepath.Join(root, "usr", binDir, "perf"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := inspectGate(root, false); got.Status != statusFAIL {
		t.Fatal("nonexecutable command accepted")
	}
}
