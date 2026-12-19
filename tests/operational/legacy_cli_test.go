package operational

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	legacyBinaryEnv    = "K8LABS_LEGACY_CLI_BINARY"
	legacyLabName      = "k8labs"
	legacyEnvHome      = "HOME"
	legacyEnvCacheRoot = "K8LABS_CACHE_ROOT"
	legacyEnvXDGCache  = "XDG_CACHE_HOME"
	legacyEnvXDGConfig = "XDG_CONFIG_HOME"
	legacyEnvXDGState  = "XDG_STATE_HOME"
	legacyStatus       = "status"
)

func TestMain(m *testing.M) {
	code, err := runOperationalTests(m)
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)

		os.Exit(1)
	}

	os.Exit(code)
}

func runOperationalTests(m *testing.M) (int, error) {
	root, err := filepath.Abs("../..")
	if err != nil {
		return 0, err
	}

	dir, err := os.MkdirTemp("", "k8labs-legacy-cli-")
	if err != nil {
		return 0, err
	}

	defer func() { _ = os.RemoveAll(dir) }()

	binary := filepath.Join(dir, "k8labs")
	build := exec.Command("go", "build", "-o", binary, "./cmd/k8labs")
	build.Dir = root

	build.Env = append(os.Environ(), "GOMAXPROCS=2")

	if out, err := build.CombinedOutput(); err != nil {
		return 0, fmt.Errorf("build k8labs: %w\n%s", err, out)
	}

	if err := os.Setenv(legacyBinaryEnv, binary); err != nil {
		return 0, err
	}

	return m.Run(), nil
}

type legacyLab struct {
	home   string
	dir    string
	config string
}

type legacyResult struct {
	stdout string
	stderr string
	code   int
}

func newLegacyLab(t *testing.T) legacyLab {
	t.Helper()

	root := repositoryRoot(t)
	home := t.TempDir()
	dir := t.TempDir()

	example, err := os.ReadFile(filepath.Join(root, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	body := strings.Replace(
		string(example),
		"manifest: capi/cluster.yaml",
		"manifest: "+filepath.Join(root, "capi", "cluster.yaml"),
		1,
	)
	body = strings.Replace(
		body,
		"lock_file: versions.lock.yaml",
		"lock_file: "+filepath.Join(root, "versions.lock.yaml"),
		1,
	)

	config := filepath.Join(dir, "k8labs.yaml")
	if err := os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return legacyLab{home: home, dir: dir, config: config}
}

func (l legacyLab) writeConfig(t *testing.T, name, body string) string {
	t.Helper()

	path := filepath.Join(l.dir, name)
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func legacyBinary(t *testing.T) string {
	t.Helper()

	binary := os.Getenv(legacyBinaryEnv)
	if binary == "" {
		t.Fatal("legacy CLI binary was not built")
	}

	return binary
}

func legacyEnvironment(home string) []string {
	blocked := map[string]bool{
		legacyEnvHome:      true,
		legacyEnvCacheRoot: true,
		legacyEnvXDGCache:  true,
		legacyEnvXDGConfig: true,
		legacyEnvXDGState:  true,
	}

	env := make([]string, 0, len(os.Environ())+4)
	for _, entry := range os.Environ() {
		name, _, ok := strings.Cut(entry, "=")
		if ok && blocked[name] {
			continue
		}

		env = append(env, entry)
	}

	return append(
		env,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"),
	)
}

func runLegacyCLI(t *testing.T, lab legacyLab, dir string, args ...string) legacyResult {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), legacyBinary(t), args...)
	cmd.Dir = dir
	cmd.Env = legacyEnvironment(lab.home)

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	code := 0

	if err != nil {
		var exit *exec.ExitError

		if !errors.As(err, &exit) {
			t.Fatalf("run %v: %v", args, err)
		}

		code = exit.ExitCode()
	}

	return legacyResult{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

func legacyLockOCIImageCount(t *testing.T) int {
	t.Helper()

	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	count := 0
	inImages := false

	for line := range strings.SplitSeq(string(raw), "\n") {
		switch {
		case line == "oci_images:":
			inImages = true
		case inImages && line != "" && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "#"):
			return count
		case inImages && strings.HasPrefix(strings.TrimSpace(line), "- id:"):
			count++
		}
	}

	return count
}

func writeInvalidLegacyManifest(t *testing.T, dir string) string {
	t.Helper()

	path := filepath.Join(dir, "invalid.yaml")

	body := `apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: test
spec:
  topology:
    classRef:
      name: missing-class
    version: v1.37.0
    controlPlane:
      replicas: 1
    workers:
      machineDeployments: []
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func TestLegacyCLIHelpListsEveryCommandGroup(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--help")

	if result.code != 0 {
		t.Fatalf("help exit %d: %s", result.code, result.stderr)
	}

	for _, group := range []string{"cluster", "snapshot", "image", "agent", "network", "cache", "validate"} {
		if !strings.Contains(result.stdout, group) {
			t.Errorf("help does not list %q", group)
		}
	}
}

func TestLegacyCLIVersionIsReported(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--version")

	if result.code != 0 {
		t.Fatalf("version exit %d: %s", result.code, result.stderr)
	}

	// Go keeps the release manifest contract consumed by scripts/install-go.sh.
	var manifest struct {
		Release string `json:"release"`
	}

	if err := json.Unmarshal([]byte(result.stdout), &manifest); err != nil || manifest.Release == "" {
		t.Fatalf("version output is not a release manifest: %q (%v)", result.stdout, err)
	}
}

func TestLegacyCLIClusterListReportsConfiguredClusters(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "cluster", "list")

	if result.code != 0 {
		t.Fatalf("cluster list exit %d: %s", result.code, result.stderr)
	}

	for _, want := range []string{
		"1 cluster(s) configured",
		"* k8labs (default/k8labs)",
		"kubernetes v1.37.0 workers 2",
	} {
		if !strings.Contains(result.stdout, want) {
			t.Errorf("cluster list missing %q:\n%s", want, result.stdout)
		}
	}

	result = runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "cluster", "list", "--output", "json")
	if result.code != 0 {
		t.Fatalf("cluster list JSON exit %d: %s", result.code, result.stderr)
	}

	var report []struct {
		Name    string `json:"name"`
		Default bool   `json:"default"`
		Workers uint64 `json:"workers"`
	}

	if err := json.Unmarshal([]byte(result.stdout), &report); err != nil {
		t.Fatalf("list JSON: %v\n%s", err, result.stdout)
	}

	if len(report) != 1 || report[0].Name != legacyLabName || !report[0].Default || report[0].Workers != 2 {
		t.Fatalf("unexpected list JSON: %+v", report)
	}
}

func TestLegacyCLIClusterStatusReportsObservedStateAsJSON(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "cluster", legacyStatus, "--output", "json")

	if result.code != 0 {
		t.Fatalf("cluster status exit %d: %s", result.code, result.stderr)
	}

	var report struct {
		State   string `json:"state"`
		Context string `json:"context"`
	}

	if err := json.Unmarshal([]byte(result.stdout), &report); err != nil {
		t.Fatalf("status JSON: %v\n%s", err, result.stdout)
	}

	// The host may or may not run a Kind cluster, so the state must be one the
	// Go detector classifies, never a failure.
	allowed := map[string]bool{
		"absent":              true,
		"kind-up":             true,
		"workload-unverified": true,
		"workload-up":         true,
		"complete":            true,
	}
	if !allowed[report.State] {
		t.Fatalf("unexpected state: %q", report.State)
	}

	if report.Context != "kind-k8labs-mgmt" {
		t.Fatalf("context = %q", report.Context)
	}
}

func TestLegacyCLIClusterAdoptReportsNotImplemented(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "cluster", "adopt", legacyLabName)

	if result.code != 1 || !strings.Contains(result.stderr, "cluster adopt k8labs") ||
		!strings.Contains(result.stderr, "not implemented") {
		t.Fatalf("cluster adopt exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIClusterUpFailsOnMissingInput(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "cluster", "up", "--restore", "fresh", "-y")

	// Go's hardened lifecycle surface refuses unqualified mutation with an
	// actionable adapter error instead of attempting host changes.
	if result.code != 1 || !strings.Contains(result.stderr, "cluster up requires a qualified lifecycle adapter") ||
		strings.Contains(result.stderr, "panicked") {
		t.Fatalf("cluster up exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIClusterHelpListsEveryVerb(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "cluster", "--help")

	if result.code != 0 {
		t.Fatalf("cluster help exit %d: %s", result.code, result.stderr)
	}

	for _, verb := range []string{"up", "down", "shutdown", legacyStatus, "kubeconfig", "list", "adopt"} {
		if !strings.Contains(result.stdout, verb) {
			t.Errorf("cluster help does not list %q", verb)
		}
	}
}

func TestLegacyCLINoArgumentsPrintsUsage(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir)

	if result.code != 2 {
		t.Fatalf("no arguments exit %d, want 2; stderr=%q", result.code, result.stderr)
	}

	if result.stdout != "" {
		t.Fatalf("no arguments wrote stdout: %q", result.stdout)
	}

	if !strings.Contains(result.stderr, "Usage:") {
		t.Fatalf("no arguments stderr missing Usage: %q", result.stderr)
	}
}

func TestLegacyCLIImageVerbsReachImplementation(t *testing.T) {
	lab := newLegacyLab(t)

	if err := os.Mkdir(filepath.Join(lab.dir, "build"), 0o700); err != nil {
		t.Fatal(err)
	}

	for _, verb := range []string{legacyStatus, "list"} {
		result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "image", verb)

		if result.code != 0 || strings.Contains(result.stderr, "not implemented") ||
			strings.Contains(result.stderr, "panicked") {
			t.Errorf("image %s exit %d stderr=%q", verb, result.code, result.stderr)
		}
	}
}

func TestLegacyCLIValidateAcceptsShippedExample(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "validate")

	if result.code != 0 {
		t.Fatalf("validate exit %d: %s", result.code, result.stderr)
	}

	for _, want := range []string{"Configuration valid", "Dependency lock valid", "1 cluster(s): k8labs"} {
		if !strings.Contains(result.stdout, want) {
			t.Errorf("validate stdout missing %q:\n%s", want, result.stdout)
		}
	}
}

func TestLegacyCLIValidateDiscoversConfigurationFromNestedDirectory(t *testing.T) {
	lab := newLegacyLab(t)
	nested := filepath.Join(lab.dir, "a", "b")

	if err := os.MkdirAll(nested, 0o700); err != nil {
		t.Fatal(err)
	}

	result := runLegacyCLI(t, lab, nested, "validate")
	if result.code != 0 || !strings.Contains(result.stdout, "Configuration valid") {
		t.Fatalf("nested validate exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}
}

func TestLegacyCLIValidateSupportsJSONOutput(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "validate", "--json")

	if result.code != 0 {
		t.Fatalf("validate JSON exit %d: %s", result.code, result.stderr)
	}

	var report struct {
		OK             bool   `json:"ok"`
		DefaultCluster string `json:"default_cluster"`
		LockOCIImages  int    `json:"lock_oci_images"`
	}

	if err := json.Unmarshal([]byte(result.stdout), &report); err != nil {
		t.Fatalf("validate JSON: %v\n%s", err, result.stdout)
	}

	if !report.OK || report.DefaultCluster != legacyLabName || report.LockOCIImages != legacyLockOCIImageCount(t) {
		t.Fatalf("unexpected validate report: %+v", report)
	}
}

func TestLegacyCLIValidateRejectsInvalidSchemaVersion(t *testing.T) {
	lab := newLegacyLab(t)

	raw, err := os.ReadFile(lab.config)
	if err != nil {
		t.Fatal(err)
	}

	mutated := strings.Replace(string(raw), "schema_version: 1", "schema_version: 42", 1)
	if mutated == string(raw) {
		t.Fatal("fixture does not contain schema_version")
	}

	config := lab.writeConfig(t, "bad-schema.yaml", mutated)
	result := runLegacyCLI(t, lab, lab.dir, "--config", config, "validate")

	if result.code != 1 || !strings.Contains(result.stderr, "schema_version 42") ||
		strings.Contains(result.stderr, "panicked") {
		t.Fatalf("invalid schema exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIValidateReportsMissingDefaultCluster(t *testing.T) {
	lab := newLegacyLab(t)

	raw, err := os.ReadFile(lab.config)
	if err != nil {
		t.Fatal(err)
	}

	mutated := strings.Replace(string(raw), "default_cluster: k8labs\n", "", 1)
	if mutated == string(raw) {
		t.Fatal("fixture does not contain default_cluster")
	}

	config := lab.writeConfig(t, "no-default.yaml", mutated)
	result := runLegacyCLI(t, lab, lab.dir, "--config", config, "validate")

	if result.code != 1 || !strings.Contains(result.stderr, "default_cluster is required") {
		t.Fatalf("missing default exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIValidateReportsMissingManifest(t *testing.T) {
	lab := newLegacyLab(t)

	raw, err := os.ReadFile(lab.config)
	if err != nil {
		t.Fatal(err)
	}

	manifest := filepath.Join(repositoryRoot(t), "capi", "cluster.yaml")

	mutated := strings.Replace(string(raw), "manifest: "+manifest, "manifest: capi/does-not-exist.yaml", 1)
	if mutated == string(raw) {
		t.Fatal("fixture does not contain the manifest path")
	}

	config := lab.writeConfig(t, "missing-manifest.yaml", mutated)
	result := runLegacyCLI(t, lab, lab.dir, "--config", config, "validate")

	if result.code != 1 || !strings.Contains(result.stderr, "does not exist") {
		t.Fatalf("missing manifest exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIMissingConfigurationReportedWithoutBacktrace(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", "/nonexistent/k8labs.yaml", "validate")

	if result.code != 1 || !strings.Contains(result.stderr, "/nonexistent/k8labs.yaml") ||
		strings.Contains(result.stderr, "panicked") {
		t.Fatalf("missing config exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIQuietSuppressesInfoLogs(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "--quiet", "validate")

	if result.code != 0 || strings.Contains(result.stderr, "INFO") {
		t.Fatalf("quiet validate exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIVerboseLogsDebugDetail(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "--verbose", "validate")

	if result.code != 0 {
		t.Fatalf("verbose validate exit %d: %s", result.code, result.stderr)
	}

	if !strings.Contains(result.stderr, "DEBUG") ||
		!strings.Contains(result.stderr, "loaded k8labs configuration") ||
		!strings.Contains(result.stderr, "loaded dependency lock") {
		t.Fatalf("verbose validate stderr=%q", result.stderr)
	}

	list := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "--verbose", "cluster", "list")
	if list.code != 0 || !strings.Contains(list.stderr, "DEBUG") ||
		!strings.Contains(list.stderr, "loaded k8labs configuration") {
		t.Fatalf("verbose cluster list exit %d stderr=%q", list.code, list.stderr)
	}
}

func TestLegacyCLIJSONLoggingEmitsStructuredEvents(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "--json", "validate")

	if result.code != 0 {
		t.Fatalf("JSON validate exit %d: %s", result.code, result.stderr)
	}

	var line string

	for _, candidate := range strings.Split(strings.TrimSpace(result.stderr), "\n") {
		if strings.Contains(candidate, `"level"`) {
			line = candidate
			break
		}
	}

	if line == "" {
		t.Fatalf("no JSON event in stderr: %q", result.stderr)
	}

	var event map[string]any
	if err := json.Unmarshal([]byte(line), &event); err != nil {
		t.Fatalf("log line is not JSON: %v (%q)", err, line)
	}

	if _, ok := event["level"].(string); !ok {
		t.Fatalf("log event has no string level: %v", event)
	}
}

func TestLegacyCLIUnknownSubcommandAndFlagAreUsageErrors(t *testing.T) {
	lab := newLegacyLab(t)
	result := runLegacyCLI(t, lab, lab.dir, "cluster", "explode")

	// Go keeps Cobra's "unknown command" wording; exit code 2 matches clap.
	if result.code != 2 || !strings.Contains(result.stderr, "unknown command") {
		t.Fatalf("unknown subcommand exit %d stderr=%q", result.code, result.stderr)
	}

	result = runLegacyCLI(t, lab, lab.dir, "experiment", "list", "--invalid")
	if result.code != 2 || !strings.Contains(result.stderr, "unknown flag") {
		t.Fatalf("unknown flag exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIValidateManifestsAcceptsShippedManifest(t *testing.T) {
	lab := newLegacyLab(t)
	root := repositoryRoot(t)
	manifest := filepath.Join(root, "capi", "cluster.yaml")
	result := runLegacyCLI(t, lab, root, "--config", lab.config, "validate", "manifests", manifest)

	if result.code != 0 || !strings.Contains(result.stdout, "Manifests valid: k8labs") ||
		!strings.Contains(result.stdout, "7 object(s) checked") {
		t.Fatalf("validate manifests exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}
}

func TestLegacyCLIValidateManifestsAcceptsManifestAndAddons(t *testing.T) {
	lab := newLegacyLab(t)
	root := repositoryRoot(t)
	addons := filepath.Join(root, "capi", "addons")
	manifest := filepath.Join(root, "capi", "cluster.yaml")
	rbac := filepath.Join(root, "capi", "addons", "rbac-crs.yaml")
	result := runLegacyCLI(
		t,
		lab,
		root,
		"--config",
		lab.config,
		"validate",
		"manifests",
		"--addons-dir",
		addons,
		manifest,
		rbac,
	)

	if result.code != 0 || !strings.Contains(result.stdout, "Manifests valid") ||
		!strings.Contains(result.stdout, "8 object(s) checked") {
		t.Fatalf("validate manifests addons exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}
}

func TestLegacyCLIValidateManifestsRejectsManifestWithoutSpec(t *testing.T) {
	lab := newLegacyLab(t)
	manifest := writeInvalidLegacyManifest(t, lab.dir)
	result := runLegacyCLI(t, lab, repositoryRoot(t), "validate", "manifests", manifest)

	if result.code != 1 || !strings.Contains(result.stdout, "Manifests invalid: k8labs") ||
		strings.Contains(result.stderr, "panicked") {
		t.Fatalf("invalid manifest exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}

	if !strings.Contains(result.stdout, "metadata.labels must set cluster.x-k8s.io/cluster-name") {
		t.Fatalf("invalid manifest problem=%q", result.stdout)
	}
}

func TestLegacyCLIValidateManifestsRejectsDanglingTemplateRef(t *testing.T) {
	lab := newLegacyLab(t)
	root := repositoryRoot(t)

	source, err := os.ReadFile(filepath.Join(root, "capi", "cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	broken := strings.Replace(
		string(source),
		"            name: hypervisor-worker-machine-template\n      - class: custom-worker",
		"            name: hypervisor-worker-machine-template-gone\n      - class: custom-worker",
		1,
	)
	if broken == string(source) {
		t.Fatal("the replacement targets a real line")
	}

	path := filepath.Join(t.TempDir(), "dangling.yaml")
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}

	result := runLegacyCLI(t, lab, root, "validate", "manifests", path)
	if result.code != 1 || !strings.Contains(result.stderr, "hypervisor-worker-machine-template-gone") ||
		!strings.Contains(result.stderr, "not defined in this manifest set") ||
		strings.Contains(result.stderr, "panicked") {
		t.Fatalf("dangling template exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIValidateReportsManifestProblemsWithConfiguration(t *testing.T) {
	lab := newLegacyLab(t)
	manifest := writeInvalidLegacyManifest(t, lab.dir)
	result := runLegacyCLI(t, lab, lab.dir, "--config", lab.config, "validate", "--manifest", manifest)

	if result.code != 1 {
		t.Fatalf("validate override exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}

	for _, want := range []string{"Configuration valid", "Manifests valid: k8labs", "Manifests invalid: --manifest"} {
		if !strings.Contains(result.stdout, want) {
			t.Errorf("override stdout missing %q:\n%s", want, result.stdout)
		}
	}

	if !strings.Contains(result.stderr, "invalid.yaml") || strings.Contains(result.stderr, "panicked") {
		t.Fatalf("override stderr=%q", result.stderr)
	}
}

func TestLegacyCLIValidateManifestsSupportsJSONOutput(t *testing.T) {
	lab := newLegacyLab(t)
	root := repositoryRoot(t)
	manifest := filepath.Join(root, "capi", "cluster.yaml")
	result := runLegacyCLI(t, lab, root, "validate", "manifests", "--output", "json", manifest)

	if result.code != 0 {
		t.Fatalf("validate manifests JSON exit %d: %s", result.code, result.stderr)
	}

	var report struct {
		OK      bool `json:"ok"`
		Objects int  `json:"objects"`
	}

	if err := json.Unmarshal([]byte(result.stdout), &report); err != nil || !report.OK || report.Objects != 7 {
		t.Fatalf("unexpected manifests JSON: %q (%v)", result.stdout, err)
	}
}

func TestLegacyCLIValidateManifestsRequiresPathWithoutConfiguration(t *testing.T) {
	lab := newLegacyLab(t)
	empty := t.TempDir()
	result := runLegacyCLI(t, lab, empty, "validate", "manifests")

	if result.code != 1 || !strings.Contains(result.stderr, "no manifest paths given") {
		t.Fatalf("no manifest paths exit %d stderr=%q", result.code, result.stderr)
	}
}

func TestLegacyCLIValidateManifestsAcceptsTopologyOnlySecondCluster(t *testing.T) {
	root := repositoryRoot(t)
	home := t.TempDir()
	lab := legacyLab{home: home, dir: t.TempDir()}

	example, err := os.ReadFile(filepath.Join(root, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	rewritten := strings.Replace(
		string(example),
		"manifest: capi/cluster.yaml",
		"manifest: "+filepath.Join(root, "capi", "cluster.yaml"),
		1,
	)
	rewritten = strings.Replace(
		rewritten,
		"lock_file: versions.lock.yaml",
		"lock_file: "+filepath.Join(root, "versions.lock.yaml"),
		1,
	)
	second := fmt.Sprintf(
		"%s  k8labs-2:\n    capi_name: k8labs-2\n    manifest: %s\n    kubernetes_version: v1.37.0\n"+
			"    control_plane:\n      cpu: 2\n      ram: 2048\n      disk: 20480\n"+
			"    workers:\n      - name: md-0\n        class: default-worker\n        replicas: 3\n"+
			"        machine:\n          cpu: 2\n          ram: 4096\n          disk: 40960\n",
		rewritten,
		filepath.Join(root, "capi", "cluster-lab2.yaml"),
	)
	config := lab.writeConfig(t, "multi.yaml", second)
	result := runLegacyCLI(
		t,
		lab,
		root,
		"--config",
		config,
		"validate",
		"manifests",
		"--cluster",
		"k8labs-2",
	)

	if result.code != 0 || !strings.Contains(result.stdout, "Manifests valid: k8labs-2") {
		t.Fatalf("second cluster exit %d stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
	}
}
