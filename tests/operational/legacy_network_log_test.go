package operational

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const (
	legacyNetworkLogClusterFlag   = "--cluster"
	legacyNetworkLogJSONFlag      = "--json"
	legacyNetworkLogBridgeName    = "k8sbr0"
	legacyNetworkLogGateway       = "192.168.124.1/24"
	legacyNetworkLogBridgeLabel   = "k8sbr0 (192.168.124.1/24)"
	legacyNetworkLogStatusText    = "bridge k8sbr0: absent\nNAT rules: loaded\nattached interfaces: none\nk8netd k8netd.service: active\n  note: k8netd.service is active but no bridge interface is visible here; run this as a user that can read the host network namespace\n"
	legacyNetworkLogCallsEnv      = "K8LABS_NETWORK_LOG_CALLS"
	legacyNetworkLogTimestampExpr = `\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z`
	legacyNetworkLogErrorPrefix   = "error: "
	legacyNetworkLogMissingName   = "missing"
)

func legacyNetworkSelectedLogPattern(jsonMode bool) *regexp.Regexp {
	if jsonMode {
		return regexp.MustCompile(
			`^\{"timestamp":"` + legacyNetworkLogTimestampExpr +
				`","level":"INFO","fields":\{"message":"network selected","cluster":"` +
				legacyLabCluster + `","bridge":"` + regexp.QuoteMeta(legacyNetworkLogBridgeLabel) +
				`"\},"target":"k8labs::network"\}$`,
		)
	}

	return regexp.MustCompile(
		`^` + legacyNetworkLogTimestampExpr + `  INFO network selected cluster="` +
			legacyLabCluster + `" bridge=` + regexp.QuoteMeta(legacyNetworkLogBridgeLabel) + `$`,
	)
}

func legacyNetworkTimingLogPattern(operation string, jsonMode bool) *regexp.Regexp {
	if jsonMode {
		return regexp.MustCompile(
			`^\{"timestamp":"` + legacyNetworkLogTimestampExpr +
				`","level":"INFO","fields":\{"message":"operation finished","operation":"` +
				regexp.QuoteMeta(operation) + `","duration_ms":\d+\},"target":"k8labs::progress::timing"\}$`,
		)
	}

	return regexp.MustCompile(
		`^` + legacyNetworkLogTimestampExpr + `  INFO operation finished operation=` +
			regexp.QuoteMeta(operation) + ` duration_ms=\d+$`,
	)
}

func legacyNetworkLogReadShims(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()

	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}

	calls := filepath.Join(dir, "calls.log")
	script := "#!/bin/sh\n" +
		"name=${0##*/}\n" +
		"printf '%s %s\\n' \"$name\" \"$*\" >> \"$" + legacyNetworkLogCallsEnv + "\"\n" +
		"case \"$name\" in\n" +
		"ip) exit 0 ;;\n" +
		"nft) exit 0 ;;\n" +
		"systemctl) printf 'LoadState=loaded\\nActiveState=active\\nSubState=running\\n'; exit 0 ;;\n" +
		"*) exit 99 ;;\n" +
		"esac\n"
	shim := filepath.Join(bin, "shim")

	if err := os.WriteFile(shim, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{
		"ip",
		"nft",
		"systemctl",
		"podman",
		"openssl",
		"ssh-keygen",
		"journalctl",
		"kind",
		"kubectl",
		"clusterctl",
		"skopeo",
		"cloud_hypervisor",
		"etcdctl",
	} {
		if err := os.Symlink(shim, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", bin)
	t.Setenv(legacyNetworkLogCallsEnv, calls)
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(dir, "run"))

	return calls
}

func legacyNetworkLogLines(t *testing.T, text string) []string {
	t.Helper()

	if text == "" {
		return nil
	}

	if !strings.HasSuffix(text, "\n") {
		t.Fatalf("log text does not end with newline: %q", text)
	}

	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}

func legacyNetworkLogAssertStatusReport(t *testing.T, stdout string) {
	t.Helper()

	var report map[string]any
	if err := json.Unmarshal([]byte(stdout), &report); err != nil {
		t.Fatalf("network status stdout is not JSON: %v (%q)", err, stdout)
	}

	for key, want := range map[string]any{
		"healthy":               false,
		"bridge":                legacyNetworkLogBridgeName,
		"present":               false,
		"gateway":               legacyNetworkLogGateway,
		"nat":                   true,
		"k8netd_unit":           "k8netd.service",
		"k8netd_active":         true,
		"k8netd_socket_present": false,
	} {
		if report[key] != want {
			t.Fatalf("network status %s = %#v, want %#v", key, report[key], want)
		}
	}

	attached, ok := report["attached"].([]any)
	if !ok || len(attached) != 0 {
		t.Fatalf("network status attached = %#v", report["attached"])
	}
}

func TestLegacyNetworkStatusInfoLogsAndQuietSuppression(t *testing.T) {
	lab := newLegacyLab(t)
	before := legacyHostCLITree(t, lab.home, lab.dir)

	for _, tc := range []struct {
		name       string
		globalArgs []string
		statusArgs []string
		jsonLog    bool
		quiet      bool
		jsonOutput bool
	}{
		{name: "human", jsonOutput: false},
		{name: "quiet", globalArgs: []string{legacyQuietFlag}, quiet: true},
		{name: "json flag", globalArgs: []string{legacyNetworkLogJSONFlag}, jsonLog: true, jsonOutput: true},
		{name: "output json keeps human log", statusArgs: []string{legacyOutputFlag, legacyJSONFormat}, jsonOutput: true},
		{
			name:       "quiet output json",
			globalArgs: []string{legacyQuietFlag},
			statusArgs: []string{legacyOutputFlag, legacyJSONFormat},
			quiet:      true,
			jsonOutput: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := legacyNetworkLogReadShims(t)
			beforeRun := legacyHostCLITree(t, lab.home, lab.dir)

			args := append([]string{legacyConfigFlag, lab.config}, tc.globalArgs...)
			args = append(args, legacyNetworkCommand, legacyStatus)
			args = append(args, tc.statusArgs...)

			result := runLegacyCLI(t, lab, lab.dir, args...)
			if result.code != 0 {
				t.Fatalf("exit %d stderr=%q", result.code, result.stderr)
			}

			if tc.jsonOutput {
				legacyNetworkLogAssertStatusReport(t, result.stdout)
			} else if result.stdout != legacyNetworkLogStatusText {
				t.Fatalf("stdout = %q, want %q", result.stdout, legacyNetworkLogStatusText)
			}

			if tc.quiet {
				if result.stderr != "" {
					t.Fatalf("quiet stderr = %q", result.stderr)
				}
			} else {
				lines := legacyNetworkLogLines(t, result.stderr)
				if len(lines) != 2 ||
					!legacyNetworkSelectedLogPattern(tc.jsonLog).MatchString(lines[0]) ||
					!legacyNetworkTimingLogPattern("network status", tc.jsonLog).MatchString(lines[1]) {
					t.Fatalf("stderr = %q", result.stderr)
				}
			}

			callsBody, err := os.ReadFile(calls)
			if err != nil {
				t.Fatalf("read calls: %v", err)
			}

			wantCalls := []string{
				"ip link show master k8sbr0",
				"nft list table inet k8slab",
				"systemctl --user show --property=LoadState,ActiveState,SubState -- k8netd.service",
			}
			if got := legacyNetworkLogLines(t, string(callsBody)); !slices.Equal(got, wantCalls) {
				t.Fatalf("status calls = %v, want %v", got, wantCalls)
			}

			for call := range strings.SplitSeq(strings.TrimSuffix(string(callsBody), "\n"), "\n") {
				for _, forbidden := range []string{" add ", " del ", " delete ", " flush ", " set ", " start ", " stop ", " restart "} {
					if strings.Contains(" "+call+" ", forbidden) {
						t.Fatalf("mutating call observed: %q", call)
					}
				}
			}

			if after := legacyHostCLITree(t, lab.home, lab.dir); !slices.Equal(beforeRun, after) {
				t.Fatalf("network status wrote files:\nbefore=%v\nafter=%v", beforeRun, after)
			}
		})
	}

	if after := legacyHostCLITree(t, lab.home, lab.dir); !slices.Equal(before, after) {
		t.Fatalf("network status changed fixtures:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestLegacyNetworkStatusRejectsMissingConfigWithoutSelectedLog(t *testing.T) {
	lab := newLegacyLab(t)
	missing := filepath.Join(lab.dir, "missing.yaml")

	for _, tc := range []struct {
		name      string
		args      []string
		wantError string
		wantLog   bool
	}{
		{
			name:      "missing config",
			args:      []string{legacyConfigFlag, missing, legacyNetworkCommand, legacyStatus},
			wantError: "error: configuration error: failed to read " + missing + "\n",
			wantLog:   true,
		},
		{
			name:      "quiet missing config",
			args:      []string{legacyConfigFlag, missing, legacyQuietFlag, legacyNetworkCommand, legacyStatus},
			wantError: "error: configuration error: failed to read " + missing + "\n",
		},
		{
			name: "unknown cluster",
			args: []string{
				legacyConfigFlag, lab.config, legacyNetworkLogClusterFlag, legacyNetworkLogMissingName,
				legacyNetworkCommand, legacyStatus,
			},
			wantError: "error: validation error: unknown cluster \"missing\"; defined clusters: k8labs\n",
			wantLog:   true,
		},
		{
			name: "explicit empty cluster",
			args: []string{
				legacyConfigFlag, lab.config, legacyNetworkLogClusterFlag, "", legacyNetworkCommand, legacyStatus,
			},
			wantError: "error: validation error: unknown cluster \"\"; defined clusters: k8labs\n",
			wantLog:   true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := legacyNetworkLogReadShims(t)

			result := runLegacyCLI(t, lab, lab.dir, tc.args...)
			if result.code != 1 || result.stdout != "" {
				t.Fatalf("exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
			}

			if strings.Contains(result.stderr, "network selected") {
				t.Fatalf("selected log emitted on resolution failure: %q", result.stderr)
			}

			if tc.wantLog {
				lines := legacyNetworkLogLines(t, result.stderr)
				if len(lines) != 2 ||
					!legacyNetworkTimingLogPattern("network status", false).MatchString(lines[0]) ||
					lines[1] != strings.TrimSuffix(tc.wantError, "\n") {
					t.Fatalf("stderr = %q", result.stderr)
				}
			} else if result.stderr != tc.wantError {
				t.Fatalf("stderr = %q, want %q", result.stderr, tc.wantError)
			}

			if _, err := os.Stat(calls); !os.IsNotExist(err) {
				t.Fatalf("status observation ran on resolution failure: %v", err)
			}
		})
	}
}

func TestLegacyNetworkMutationGateLogsAndDoesNotInvokeTools(t *testing.T) {
	lab := newLegacyLab(t)

	for _, tc := range []struct {
		name    string
		verb    string
		global  []string
		extra   []string
		jsonLog bool
		quiet   bool
	}{
		{name: "setup human", verb: legacySetupVerb},
		{name: "setup force human", verb: legacySetupVerb, extra: []string{legacyForceFlag}},
		{name: "teardown human", verb: legacyTeardownVerb},
		{name: "teardown force human", verb: legacyTeardownVerb, extra: []string{legacyForceFlag}},
		{name: "setup json", verb: legacySetupVerb, global: []string{legacyNetworkLogJSONFlag}, jsonLog: true},
		{name: "teardown json", verb: legacyTeardownVerb, global: []string{legacyNetworkLogJSONFlag}, jsonLog: true},
		{name: "setup quiet", verb: legacySetupVerb, global: []string{legacyQuietFlag}, quiet: true},
		{name: "teardown quiet", verb: legacyTeardownVerb, global: []string{legacyQuietFlag}, quiet: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forbiddenLog := legacyHostCLIInstallShims(t)
			legacyHostCLIRequireNoForbiddenCalls(t, forbiddenLog)

			before := legacyHostCLITree(t, lab.home, lab.dir)
			args := append([]string{legacyConfigFlag, lab.config}, tc.global...)
			args = append(args, legacyNetworkCommand, tc.verb)
			args = append(args, tc.extra...)

			result := runLegacyCLI(t, lab, lab.dir, args...)
			wantError := legacyNetworkLogErrorPrefix + legacyNetworkError + "network " + tc.verb + " is not yet supported"

			if result.code != 1 || result.stdout != "" {
				t.Fatalf("exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
			}

			if tc.quiet {
				if result.stderr != wantError+"\n" {
					t.Fatalf("quiet stderr = %q", result.stderr)
				}
			} else {
				lines := legacyNetworkLogLines(t, result.stderr)
				if len(lines) != 3 ||
					!legacyNetworkSelectedLogPattern(tc.jsonLog).MatchString(lines[0]) ||
					!legacyNetworkTimingLogPattern("network "+tc.verb, tc.jsonLog).MatchString(lines[1]) ||
					lines[2] != wantError {
					t.Fatalf("stderr = %q", result.stderr)
				}
			}

			legacyHostCLIRequireNoForbiddenCalls(t, forbiddenLog)

			if after := legacyHostCLITree(t, lab.home, lab.dir); !slices.Equal(before, after) {
				t.Fatalf("gated mutation wrote files:\nbefore=%v\nafter=%v", before, after)
			}
		})
	}
}

func TestLegacyNetworkMutationGateConfigErrorsHaveNoSelectedLog(t *testing.T) {
	lab := newLegacyLab(t)
	missing := filepath.Join(lab.dir, "missing.yaml")

	for _, tc := range []struct {
		name      string
		verb      string
		config    string
		extra     []string
		wantError string
	}{
		{
			name:      "missing config setup",
			verb:      legacySetupVerb,
			config:    missing,
			wantError: legacyNetworkLogErrorPrefix + "configuration error: failed to read " + missing,
		},
		{
			name:      "unknown cluster teardown",
			verb:      legacyTeardownVerb,
			config:    lab.config,
			extra:     []string{legacyNetworkLogClusterFlag, legacyNetworkLogMissingName},
			wantError: legacyNetworkLogErrorPrefix + "validation error: unknown cluster \"missing\"; defined clusters: k8labs",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			forbiddenLog := legacyHostCLIInstallShims(t)

			args := append([]string{legacyConfigFlag, tc.config}, tc.extra...)
			args = append(args, legacyNetworkCommand, tc.verb)

			result := runLegacyCLI(t, lab, lab.dir, args...)
			if result.code != 1 || result.stdout != "" {
				t.Fatalf("exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
			}

			lines := legacyNetworkLogLines(t, result.stderr)
			if len(lines) != 2 ||
				!legacyNetworkTimingLogPattern("network "+tc.verb, false).MatchString(lines[0]) ||
				lines[1] != tc.wantError ||
				strings.Contains(result.stderr, "network selected") {
				t.Fatalf("stderr = %q", result.stderr)
			}

			legacyHostCLIRequireNoForbiddenCalls(t, forbiddenLog)
		})
	}
}
