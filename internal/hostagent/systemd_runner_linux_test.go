//go:build linux

package hostagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type runnerTestGuard struct{}

func (runnerTestGuard) Check(context.Context, InstallPlan) error { return nil }

func TestExecSystemdRunnerStart(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")

	executable := filepath.Join(dir, "systemctl")
	if err := os.WriteFile(executable, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> \"$CALLS\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	runner, err := NewExecSystemdRunner(executable, []string{"CALLS=" + log})
	if err != nil {
		t.Fatal(err)
	}

	backend, err := NewSystemdBackend(runner, runnerTestGuard{})
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*5)
	defer cancel()

	if err := Start(ctx, InstallPlan{Address: "test", Unit: "test"}, backend); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}

	want := "--user daemon-reload\n--user reload-or-restart k8labs-hypervisor-agent.service\n--user is-active --quiet k8labs-hypervisor-agent.service\n"
	if string(got) != want {
		t.Fatalf("calls: %q", got)
	}

	if err := runner.Run(context.Background(), nil); err == nil {
		t.Fatal("missing deadline accepted")
	}

	if _, err := NewExecSystemdRunner("relative", []string{}); err == nil {
		t.Fatal("relative path accepted")
	}

	if _, err := NewExecSystemdRunner(executable, nil); err == nil {
		t.Fatal("implicit environment accepted")
	}

	if err := os.WriteFile(executable, []byte("#!/bin/sh\n"+strings.Repeat("printf 1234567890\n", 500)), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := runner.Run(ctx, nil); err == nil {
		t.Fatal("excess output accepted")
	}
}
