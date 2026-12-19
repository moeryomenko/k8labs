package operational

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	legacyNetworkCommand = "network"
	legacyAgentCommand   = "agent"
	legacySetupVerb      = "setup"
	legacyInstallVerb    = "install"
	legacyStartVerb      = "start"
	legacyTeardownVerb   = "teardown"
	legacyLogsVerb       = "logs"
	legacyHealthVerb     = "health"
	legacyHelpFlag       = "--help"
	legacyOutputFlag     = "--output"
	legacyJSONFormat     = "json"
	legacyForceFlag      = "--force"
	legacyReinstallFlag  = "--reinstall"
	legacyPanickedMarker = "panicked"
	legacyAgentError     = "agent error: "
	legacyNetworkError   = "network error: "
	legacyInstallHint    = "k8labs agent install"
)

func legacyHostCLITree(t *testing.T, roots ...string) []string {
	t.Helper()

	entries := []string{}

	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
			if err != nil {
				if os.IsNotExist(err) {
					return nil
				}

				return err
			}

			rel, relErr := filepath.Rel(root, path)
			if relErr != nil {
				return relErr
			}

			if entry.IsDir() {
				entries = append(entries, root+"|"+rel+"|dir")
				return nil
			}

			info, infoErr := entry.Info()
			if infoErr != nil {
				return infoErr
			}

			data, readErr := os.ReadFile(path)
			if readErr != nil {
				return readErr
			}

			sum := sha256.Sum256(data)
			entries = append(
				entries,
				fmt.Sprintf("%s|%s|%o|%d|%x", root, rel, info.Mode().Perm(), info.Size(), sum),
			)

			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	return entries
}

func legacyHostCLIRequireNoForbiddenCalls(t *testing.T, logPath string) {
	t.Helper()

	data, err := os.ReadFile(logPath)
	if err == nil {
		t.Fatalf("forbidden host command ran: %s", data)
	}

	if !os.IsNotExist(err) {
		t.Fatal(err)
	}
}

func legacyHostCLIInstallShims(t *testing.T) string {
	t.Helper()

	dir := t.TempDir()
	logPath := filepath.Join(dir, "calls.log")
	t.Setenv("K8LABS_FORBIDDEN_CALL_LOG", logPath)

	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}

	script := "#!/bin/sh\nprintf '%s %s\\n' \"$0\" \"$*\" >> \"$K8LABS_FORBIDDEN_CALL_LOG\"\nexit 99\n"

	for _, name := range []string{
		"ip",
		"nft",
		"systemctl",
		"podman",
		"openssl",
		"ssh-keygen",
		"journalctl",
	} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	return logPath
}

func TestLegacyNetworkHelpListsEveryVerb(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, legacyNetworkCommand, legacyHelpFlag)

	if result.code != 0 {
		t.Fatalf("network help exit %d: %s", result.code, result.stderr)
	}

	for _, verb := range []string{legacySetupVerb, legacyTeardownVerb, legacyStatus} {
		if !strings.Contains(result.stdout, verb) {
			t.Errorf("network help does not list %q", verb)
		}
	}
}

func TestLegacyAgentHelpListsEveryVerb(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, legacyAgentCommand, legacyHelpFlag)

	if result.code != 0 {
		t.Fatalf("agent help exit %d: %s", result.code, result.stderr)
	}

	for _, verb := range []string{
		legacyInstallVerb,
		legacyStartVerb,
		legacyStatus,
		legacyLogsVerb,
		legacyHealthVerb,
	} {
		if !strings.Contains(result.stdout, verb) {
			t.Errorf("agent help does not list %q", verb)
		}
	}
}

func TestLegacyNetworkStatusReportsConfiguredBridge(t *testing.T) {
	lab := newLegacyLab(t)

	jsonResult := runLegacyCLI(
		t,
		lab,
		lab.dir,
		legacyConfigFlag,
		lab.config,
		legacyQuietFlag,
		legacyNetworkCommand,
		legacyStatus,
		legacyOutputFlag,
		legacyJSONFormat,
	)
	if jsonResult.code != 0 || strings.Contains(jsonResult.stderr, legacyPanickedMarker) {
		t.Fatalf("network status JSON exit %d stderr=%q", jsonResult.code, jsonResult.stderr)
	}

	var report map[string]any
	if err := json.Unmarshal([]byte(jsonResult.stdout), &report); err != nil {
		t.Fatalf("network status JSON: %v\n%s", err, jsonResult.stdout)
	}

	for key, want := range map[string]string{
		"bridge":      "k8sbr0",
		"gateway":     "192.168.124.1/24",
		"k8netd_unit": "k8netd.service",
	} {
		got, ok := report[key].(string)
		if !ok || got != want {
			t.Errorf("network status %s = %#v, want %q", key, report[key], want)
		}
	}

	if _, ok := report["healthy"].(bool); !ok {
		t.Errorf("network status healthy = %#v, want boolean", report["healthy"])
	}

	textResult := runLegacyCLI(
		t,
		lab,
		lab.dir,
		legacyConfigFlag,
		lab.config,
		legacyQuietFlag,
		legacyNetworkCommand,
		legacyStatus,
	)
	if textResult.code != 0 || strings.Contains(textResult.stderr, legacyPanickedMarker) {
		t.Fatalf("network status text exit %d stderr=%q", textResult.code, textResult.stderr)
	}

	for _, want := range []string{
		"bridge k8sbr0:",
		"NAT rules:",
		"attached interfaces:",
		"k8netd k8netd.service:",
	} {
		if !strings.Contains(textResult.stdout, want) {
			t.Errorf("network status text missing %q:\n%s", want, textResult.stdout)
		}
	}
}

func TestLegacyAgentStatusHealthAndStartRequireInstallation(t *testing.T) {
	lab := newLegacyLab(t)
	before := legacyHostCLITree(t, lab.home, lab.dir)
	settingsPath := filepath.Join(lab.home, ".config", "k8labs", "host-agent", "settings.json")

	cases := []struct {
		name string
		args []string
	}{
		{"status", []string{legacyAgentCommand, legacyStatus}},
		{"status json", []string{legacyAgentCommand, legacyStatus, legacyOutputFlag, legacyJSONFormat}},
		{"health", []string{legacyAgentCommand, legacyHealthVerb}},
		{"start", []string{legacyAgentCommand, legacyStartVerb}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{legacyConfigFlag, lab.config, legacyQuietFlag}, tc.args...)
			result := runLegacyCLI(t, lab, lab.dir, args...)

			if result.code != 1 || result.stdout != "" ||
				!strings.Contains(result.stderr, "error: "+legacyAgentError+"HostAgent settings are missing: "+settingsPath) ||
				!strings.Contains(result.stderr, legacyInstallHint) ||
				strings.Contains(result.stderr, legacyPanickedMarker) {
				t.Fatalf("exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
			}
		})
	}

	if after := legacyHostCLITree(t, lab.home, lab.dir); !slices.Equal(before, after) {
		t.Fatalf("missing installation commands wrote files:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestLegacyAgentInstallRequiresVerifiedCache(t *testing.T) {
	lab := newLegacyLab(t)
	before := legacyHostCLITree(t, lab.home, lab.dir)
	result := runLegacyCLI(
		t,
		lab,
		lab.dir,
		legacyConfigFlag,
		lab.config,
		legacyQuietFlag,
		legacyAgentCommand,
		legacyInstallVerb,
	)

	if result.code != 1 || result.stdout != "" ||
		!strings.Contains(
			result.stderr,
			"error: "+legacyAgentError+"verified management cache required: cache directory is missing:",
		) ||
		!strings.Contains(result.stderr, filepath.Join(lab.home, ".cache", "k8labs")) ||
		strings.Contains(result.stderr, legacyPanickedMarker) {
		t.Fatalf("exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}

	cacheRoot := filepath.Join(lab.home, ".cache", "k8labs")
	if _, err := os.Stat(cacheRoot); !os.IsNotExist(err) {
		t.Fatalf("cache root exists after refusal: %v", err)
	}

	if after := legacyHostCLITree(t, lab.home, lab.dir); !slices.Equal(before, after) {
		t.Fatalf("agent install refusal wrote files:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestLegacyAgentInstallValidCacheStillFailsClosed(t *testing.T) {
	binary := legacyBinary(t)
	fixture := newLegacyCacheCLI(t, binary)
	lockPath := fixture.writeLock("versions.lock.yaml", []byte(legacyCacheEmptyLock))
	_ = fixture.populateLock(t, "populate.yaml", lockPath)
	config := fixture.writeConfig("agent-install.yaml", lockPath, fixture.isolated)
	before := legacyHostCLITree(t, fixture.home, fixture.isolated, fixture.lab)

	stdout, stderr, code := fixture.run(
		nil,
		legacyQuietFlag,
		legacyConfigFlag,
		config,
		legacyAgentCommand,
		legacyInstallVerb,
	)
	if code != 1 || stdout != "" ||
		!strings.Contains(stderr, "error: "+legacyAgentError+"agent install is not yet supported") ||
		strings.Contains(stderr, legacyPanickedMarker) {
		t.Fatalf("code=%d stdout=%q stderr=%q", code, stdout, stderr)
	}

	if after := legacyHostCLITree(t, fixture.home, fixture.isolated, fixture.lab); !slices.Equal(before, after) {
		t.Fatalf("valid-cache agent install wrote files:\nbefore=%v\nafter=%v", before, after)
	}
}

func TestLegacyMutationsFailClosedWithoutHostWrites(t *testing.T) {
	// Unlike the historical test which accepted a host bridge attempt, Go
	// intentionally gates live network, cache, agent and systemd mutations with
	// read-only preconditions. The PATH shims prove no host command ran.
	logPath := legacyHostCLIInstallShims(t)
	lab := newLegacyLab(t)
	before := legacyHostCLITree(t, lab.home, lab.dir)

	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			name: "network setup",
			args: []string{legacyNetworkCommand, legacySetupVerb},
			want: legacyNetworkError + "network setup is not yet supported",
		},
		{
			name: "network setup force",
			args: []string{legacyNetworkCommand, legacySetupVerb, legacyForceFlag},
			want: legacyNetworkError + "network setup is not yet supported",
		},
		{
			name: "network teardown",
			args: []string{legacyNetworkCommand, legacyTeardownVerb},
			want: legacyNetworkError + "network teardown is not yet supported",
		},
		{
			name: "network teardown force",
			args: []string{legacyNetworkCommand, legacyTeardownVerb, legacyForceFlag},
			want: legacyNetworkError + "network teardown is not yet supported",
		},
		{
			name: "agent install missing cache",
			args: []string{legacyAgentCommand, legacyInstallVerb},
			want: legacyAgentError + "verified management cache required:",
		},
		{
			name: "agent start missing installation",
			args: []string{legacyAgentCommand, legacyStartVerb},
			want: legacyAgentError + "HostAgent settings are missing:",
		},
		{
			// Good intentionally checks the read-only install/cache preflight
			// before settings when --reinstall is requested, matching legacy
			// ordering, and still gates the mutation.
			name: "agent start reinstall missing cache",
			args: []string{legacyAgentCommand, legacyStartVerb, legacyReinstallFlag},
			want: legacyAgentError + "verified management cache required:",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{legacyConfigFlag, lab.config, legacyQuietFlag}, tc.args...)
			result := runLegacyCLI(t, lab, lab.dir, args...)

			if result.code != 1 || result.stdout != "" ||
				!strings.Contains(result.stderr, "error: "+tc.want) ||
				strings.Contains(result.stderr, legacyPanickedMarker) {
				t.Fatalf("exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
			}
		})
	}

	legacyHostCLIRequireNoForbiddenCalls(t, logPath)

	if after := legacyHostCLITree(t, lab.home, lab.dir); !slices.Equal(before, after) {
		t.Fatalf("gated mutations wrote files:\nbefore=%v\nafter=%v", before, after)
	}
}
