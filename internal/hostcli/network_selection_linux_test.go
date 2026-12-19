//go:build linux

package hostcli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/execx"
)

const expectedNetworkStatusText = "bridge k8sbr0: present with gateway 192.168.124.1/24\n" +
	"NAT rules: loaded\nattached interfaces: veth0\nk8netd k8netd.service: active\n"

func newNetworkProbeFixture(t *testing.T) (systemProbes, Options) {
	t.Helper()

	fixture := newPreflightFixture(t)
	sysroot := filepath.Join(fixture.dir, "sys")

	if err := os.MkdirAll(filepath.Join(sysroot, "k8sbr0", "brif", "veth0"), 0o700); err != nil {
		t.Fatal(err)
	}

	runtime := filepath.Join(fixture.dir, "run")
	if err := os.MkdirAll(filepath.Join(runtime, "k8snet"), 0o700); err != nil {
		t.Fatal(err)
	}

	probes := systemProbes{
		SysClassNet: sysroot,
		RuntimeRoot: runtime,
		LookPath:    func(name string) (string, error) { return "/fake/" + name, nil },
		Run: func(_ context.Context, path string, _ ...string) (execx.Result, error) {
			switch filepath.Base(path) {
			case "nft":
				return execx.Result{}, nil
			case "systemctl":
				return execx.Result{Stdout: []byte("LoadState=loaded\nActiveState=active\nSubState=running\n")}, nil
			default:
				t.Fatalf("unexpected network probe %s", path)
				return execx.Result{}, nil
			}
		},
	}

	return probes, Options{ConfigPath: fixture.config}
}

func TestNetworkStatusLogsOnlyToStderrAndHonorsQuietJSON(t *testing.T) {
	probes, opt := newNetworkProbeFixture(t)
	configArgs := []string{configFlagName, opt.ConfigPath, networkCommand, commandStatus}

	human := regexp.MustCompile(
		`^` + networkLogTimestampExpression + `  INFO network selected cluster="k8labs" ` +
			`bridge=k8sbr0 \(192\.168\.124\.1/24\)\n$`,
	)
	jsonEvent := regexp.MustCompile(
		`^\{"timestamp":"` + networkLogTimestampExpression +
			`","level":"INFO","fields":\{"message":"network selected","cluster":"k8labs",` +
			`"bridge":"k8sbr0 \(192\.168\.124\.1/24\)"\},"target":"k8labs::network"\}\n$`,
	)

	for _, tc := range []struct {
		name        string
		flags       []string
		wantStdout  string
		wantStderr  *regexp.Regexp
		wantQuiet   bool
		wantJSONOut bool
	}{
		{
			name:       "human status",
			flags:      nil,
			wantStdout: expectedNetworkStatusText,
			wantStderr: human,
		},
		{
			name:       "quiet human status",
			flags:      []string{quietFlagName},
			wantStdout: expectedNetworkStatusText,
			wantQuiet:  true,
		},
		{
			name:        "json flag",
			flags:       []string{jsonFlagName},
			wantStderr:  jsonEvent,
			wantJSONOut: true,
		},
		{
			name:        "output json keeps human log",
			flags:       []string{outputFlagName, jsonFormat},
			wantStdout:  "",
			wantStderr:  human,
			wantJSONOut: true,
		},
		{
			name:        "quiet output json",
			flags:       []string{quietFlagName, outputFlagName, jsonFormat},
			wantQuiet:   true,
			wantJSONOut: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{}, configArgs...)
			args = append(args, tc.flags...)

			stdout, stderr, err := executeStreams(t, probes, args...)
			if err != nil {
				t.Fatalf("network status: %v", err)
			}

			if tc.wantJSONOut {
				var report NetworkReport
				if err := json.Unmarshal([]byte(stdout), &report); err != nil {
					t.Fatalf("stdout is not JSON: %v (%q)", err, stdout)
				}

				if report.Bridge != "k8sbr0" || report.Gateway != "192.168.124.1/24" ||
					!report.Present || !report.NAT || !report.K8netdActive ||
					!slices.Equal(report.Attached, []string{"veth0"}) {
					t.Fatalf("unexpected report %+v", report)
				}
			} else if stdout != tc.wantStdout {
				t.Fatalf("stdout = %q, want %q", stdout, tc.wantStdout)
			}

			if tc.wantQuiet {
				if stderr != "" {
					t.Fatalf("quiet stderr = %q", stderr)
				}

				return
			}

			if !tc.wantStderr.MatchString(stderr) {
				t.Fatalf("stderr = %q", stderr)
			}
		})
	}
}

func TestNetworkMutationGateLogsSelectionBeforeGating(t *testing.T) {
	fixture := newPreflightFixture(t)
	before := preflightTree(t, fixture.home, fixture.dir)
	probes := &fakeProbes{}

	human := regexp.MustCompile(
		`^` + networkLogTimestampExpression + `  INFO network selected cluster="k8labs" ` +
			`bridge=k8sbr0 \(192\.168\.124\.1/24\)\n$`,
	)
	jsonEvent := regexp.MustCompile(
		`^\{"timestamp":"` + networkLogTimestampExpression +
			`","level":"INFO","fields":\{"message":"network selected","cluster":"k8labs",` +
			`"bridge":"k8sbr0 \(192\.168\.124\.1/24\)"\},"target":"k8labs::network"\}\n$`,
	)

	for _, tc := range []struct {
		name     string
		args     []string
		wantErr  string
		wantLine *regexp.Regexp
	}{
		{"setup", []string{commandSetup}, networkSetupGated, human},
		{"forced setup", []string{commandSetup, forceFlagName}, networkSetupGated, human},
		{"teardown", []string{commandTeardown}, networkTeardownGated, human},
		{"json setup", []string{jsonFlagName, commandSetup}, networkSetupGated, jsonEvent},
		{"json teardown", []string{jsonFlagName, commandTeardown}, networkTeardownGated, jsonEvent},
		{"quiet setup", []string{quietFlagName, commandSetup}, networkSetupGated, nil},
		{"quiet teardown", []string{quietFlagName, commandTeardown}, networkTeardownGated, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{configFlagName, fixture.config, networkCommand}, tc.args...)

			stdout, stderr, err := executeStreams(t, probes, args...)
			if err == nil || err.Error() != tc.wantErr || stdout != "" {
				t.Fatalf("stdout=%q stderr=%q err=%v", stdout, stderr, err)
			}

			if tc.wantLine == nil {
				if stderr != "" {
					t.Fatalf("quiet stderr = %q", stderr)
				}

				return
			}

			if !tc.wantLine.MatchString(stderr) {
				t.Fatalf("stderr = %q", stderr)
			}
		})
	}

	if probes.calls != 0 {
		t.Fatalf("gated mutations invoked %d probes", probes.calls)
	}

	missing := filepath.Join(fixture.dir, "missing.yaml")
	for _, args := range [][]string{
		{configFlagName, missing, networkCommand, commandSetup},
		{configFlagName, fixture.config, clusterFlagName, "missing", networkCommand, commandTeardown},
	} {
		stdout, stderr, err := executeStreams(t, probes, args...)
		if err == nil || stdout != "" || stderr != "" {
			t.Fatalf("args=%v stdout=%q stderr=%q err=%v", args, stdout, stderr, err)
		}
	}

	if after := preflightTree(t, fixture.home, fixture.dir); !slices.Equal(before, after) {
		t.Fatalf("network gate wrote files:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestSystemProbesReportsSelectionBeforeObservingNetwork(t *testing.T) {
	probes, opt := newNetworkProbeFixture(t)
	order := []string{}
	opt.networkSelected = func(cluster, bridge string) {
		order = append(order, "log:"+cluster+":"+bridge)
	}

	run := probes.Run
	probes.Run = func(ctx context.Context, path string, args ...string) (execx.Result, error) {
		order = append(order, "observe:"+filepath.Base(path))
		return run(ctx, path, args...)
	}

	report, err := probes.Network(context.Background(), opt)
	if err != nil {
		t.Fatalf("network probe: %v", err)
	}

	if report.Bridge != "k8sbr0" || report.Gateway != "192.168.124.1/24" ||
		!report.Present || !report.NAT || !report.K8netdActive {
		t.Fatalf("unexpected report %+v", report)
	}

	if len(order) < 3 || order[0] != "log:k8labs:k8sbr0 (192.168.124.1/24)" ||
		order[1] != "observe:nft" || order[2] != "observe:systemctl" {
		t.Fatalf("observation order = %v", order)
	}

	opt.networkSelected = func(string, string) {
		t.Fatal("selection logged after resolution failure")
	}
	opt.ConfigPath = filepath.Join(t.TempDir(), "missing.yaml")

	if _, err := probes.Network(context.Background(), opt); err == nil ||
		!strings.Contains(err.Error(), "failed to read") {
		t.Fatalf("missing config err=%v", err)
	}
}
