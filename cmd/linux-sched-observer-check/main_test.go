package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepository(t *testing.T) {
	if issues := check("../.."); len(issues) > 0 {
		t.Fatal(issues)
	}
}

func TestInstallParsing(t *testing.T) {
	block := installBlocks("dnf install -y \\\n bpftrace \\\n kernel-tools\nother command\n")
	if !hasPackage(block, "bpftrace") || !hasPackage(block, "kernel-tools") || strings.Contains(block, "other command") {
		t.Fatal(block)
	}

	if hasPackage("dnf install performance bpftool", "perf") || hasPackage("dnf install bpftool", "bpftrace") {
		t.Fatal("substring match")
	}

	if !hasPackage("dnf install kernel-devel-${KERNEL_VERSION}", "kernel-devel") {
		t.Fatal("missing versioned package")
	}
}

func TestMissingAndUnsafe(t *testing.T) {
	root := t.TempDir()

	p := filepath.Join(root, "packer", "scripts", "01-configure-system.sh")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(p, []byte("dnf install -y bpftrace\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(root, "research", "linux-sched", "telemetry"), 0o700); err != nil {
		t.Fatal(err)
	}

	joined := strings.Join(check(root), "\n")
	for _, s := range []string{"perf", "telemetry still exists", "input.mp4", "missing observer DaemonSet"} {
		if !strings.Contains(joined, s) {
			t.Fatalf("missing %s: %s", s, joined)
		}
	}
}
