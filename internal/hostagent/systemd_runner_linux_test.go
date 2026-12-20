//go:build linux

package hostagent

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/host"
)

const systemdTestUnit = "[Unit]\nDescription=Test\n"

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

	if err := Start(ctx, InstallPlan{Address: exampleHostIP, Unit: systemdTestUnit}, backend); err != nil {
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

func TestOwnedSystemdStartChecksLoadedQuadlet(t *testing.T) {
	dir := t.TempDir()
	unit := filepath.Join(dir, prepareUnitFileName)
	log := filepath.Join(dir, "calls")
	response := filepath.Join(dir, "unit-properties")
	executable := filepath.Join(dir, "systemctl")

	script := `#!/bin/sh
printf '%s\n' "$2" >> "$CALLS"
if [ "$2" = show ]; then cat "$RESPONSE"; fi
`
	if err := os.WriteFile(executable, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	runner, err := NewExecSystemdRunner(executable, []string{"CALLS=" + log, "RESPONSE=" + response})
	if err != nil {
		t.Fatal(err)
	}

	backend, err := NewOwnedSystemdStartBackend(runner, runnerTestGuard{}, unit, dir)
	if err != nil {
		t.Fatal(err)
	}

	valid := "Id=k8labs-hypervisor-agent.service\nLoadState=loaded\nSourcePath=" + unit +
		"\nFragmentPath=" + filepath.Join(dir, "systemd", "generator", host.HostAgentService) +
		"\nDropInPaths=\nNeedDaemonReload=no\n"

	const rejectedCalls = "daemon-reload\nshow\n"
	for _, scenario := range []struct {
		name, properties, calls string
		ok                      bool
	}{
		{"foreign", strings.Replace(valid, unit, "/foreign/unit.container", 1), rejectedCalls, false},
		{"drop-in", strings.Replace(valid, "DropInPaths=\n", "DropInPaths=/override.conf\n", 1), rejectedCalls, false},
		{"stale", strings.Replace(valid, "NeedDaemonReload=no", "NeedDaemonReload=yes", 1), rejectedCalls, false},
		{"owned", valid, "daemon-reload\nshow\nreload-or-restart\nshow\nis-active\n", true},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			if err := os.WriteFile(response, []byte(scenario.properties), 0o600); err != nil {
				t.Fatal(err)
			}

			if err := os.WriteFile(log, nil, 0o600); err != nil {
				t.Fatal(err)
			}

			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()

			err := Start(ctx, InstallPlan{Address: exampleHostIP, Unit: systemdTestUnit}, backend)
			if (err == nil) != scenario.ok {
				t.Fatalf("start: %v", err)
			}

			data, err := os.ReadFile(log)
			if err != nil || string(data) != scenario.calls {
				t.Fatalf("systemctl calls: %q, err=%v", data, err)
			}
		})
	}
}

func TestTimeoutAbortPolicyAllowsOnlyVendorDirective(t *testing.T) {
	const policy = "# Fedora systemd policy\n[Service]\nTimeoutStopFailureMode=abort\n"
	if !isTimeoutAbortPolicy(policy) {
		t.Fatal("vendor stop-timeout policy rejected")
	}

	if isTimeoutAbortPolicy(policy + "ExecStart=/unexpected\n") {
		t.Fatal("service override accepted")
	}

	if allowedSystemdServicePolicy("DropInPaths", fedoraAbortPolicy+" /other.conf") {
		t.Fatal("additional drop-in accepted")
	}
}
