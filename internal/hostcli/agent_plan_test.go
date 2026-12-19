//go:build linux

package hostcli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestAgentPlanFromExplicitFixture(t *testing.T) {
	path := filepath.Join(t.TempDir(), "network.json")
	if err := os.WriteFile(path, []byte(`[{"subnets":[{"subnet":"10.89.0.0/24","gateway":"10.89.0.1"}]}]`), 0o600); err != nil {
		t.Fatal(err)
	}

	args := []string{
		commandAgent,
		"plan",
		"--network-inspection",
		path,
		"--image",
		"example/provider@sha256:" + strings.Repeat("a", 64),
		"--root",
		"/owned/agent",
		"--runtime-dir",
		"/run/user/1000",
		"--unit-dir",
		"/owned/units",
		"--cloud-hypervisor",
		"/usr/bin/cloud-hypervisor",
	}
	probes := &fakeProbes{}

	out, err := execute(t, probes, args...)
	if err != nil || !strings.Contains(out, "IP=10.89.0.2") || probes.calls != 0 {
		t.Fatalf("out=%q calls=%d err=%v", out, probes.calls, err)
	}

	if _, err := execute(t, probes, append(args, "--address", "10.89.0.255")...); err == nil {
		t.Fatal("broadcast address accepted")
	}

	link := filepath.Join(t.TempDir(), "linked.json")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}

	if _, err := readInspection(link); err == nil {
		t.Fatal("linked fixture accepted")
	}

	if _, err := execute(t, probes, dryRunFlag, commandAgent, "plan", "--network-inspection", filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Fatal("dry-run fixture read accepted")
	}
}
