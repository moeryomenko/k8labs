package compat

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const validateManifestsCommand = "manifests"

func copyValidationTree(t *testing.T, root, lab string) {
	t.Helper()

	err := filepath.WalkDir(filepath.Join(root, "capi"), func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		target := filepath.Join(lab, relative)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}

		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}

		return os.WriteFile(target, raw, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func tempValidationLab(t *testing.T, mutate func(string) string) string {
	t.Helper()
	root := validateParityRoot(t)
	lab := t.TempDir()

	for _, name := range []string{"k8labs.yaml", "versions.lock.yaml"} {
		raw, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}

		if name == "k8labs.yaml" && mutate != nil {
			raw = []byte(mutate(string(raw)))
		}

		if err := os.WriteFile(filepath.Join(lab, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	copyValidationTree(t, root, lab)

	return lab
}

func decodeValidationJSON(t *testing.T, text string) map[string]any {
	t.Helper()

	var report map[string]any
	if err := json.Unmarshal([]byte(text), &report); err != nil {
		t.Fatalf("invalid report JSON %q: %v", text, err)
	}

	return report
}

func requireErrorText(t *testing.T, err error, want string) {
	t.Helper()

	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

func TestValidateMissingConfiguredManifestRendersProblems(t *testing.T) {
	lab := tempValidationLab(t, func(body string) string {
		return strings.Replace(body, "manifest: capi/cluster.yaml", "manifest: capi/missing.yaml", 1)
	})
	t.Chdir(lab)
	missing := filepath.Join(lab, "capi", "missing.yaml")
	out, _, err := validateParityRun(t, quietFlag, commandValidate)
	requireErrorText(t, err, "validation error: clusters.k8labs.manifest does not exist: "+missing)

	if !strings.Contains(out, "Configuration valid: "+filepath.Join(lab, "k8labs.yaml")) ||
		strings.Contains(out, "Manifests ") {
		t.Fatal(out)
	}

	jsonOut, _, err := validateParityRun(t, quietFlag, commandValidate, outputFlagName, jsonFormat)
	requireErrorText(t, err, "validation error: clusters.k8labs.manifest does not exist: "+missing)

	report := decodeValidationJSON(t, jsonOut)
	if report["ok"] != false {
		t.Fatal(jsonOut)
	}

	if manifests, ok := report[validateManifestsCommand].([]any); !ok || len(manifests) != 0 {
		t.Fatalf("manifests = %#v", report[validateManifestsCommand])
	}

	problems, _ := report["problems"].([]any)
	if len(problems) != 1 || problems[0] != "clusters.k8labs.manifest does not exist: "+missing {
		t.Fatalf("problems = %#v", report["problems"])
	}
}

func TestValidateMissingClusterContinuesOtherClusters(t *testing.T) {
	lab := tempValidationLab(t, func(body string) string {
		return body + `  broken:
    namespace: default
    manifest: capi/missing.yaml
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 1
      ram: 1024
      disk: 1024
`
	})
	t.Chdir(lab)
	missing := filepath.Join(lab, "capi", "missing.yaml")
	out, _, err := validateParityRun(t, quietFlag, commandValidate, outputFlagName, jsonFormat)
	requireErrorText(t, err, "validation error: clusters.broken.manifest does not exist: "+missing)
	report := decodeValidationJSON(t, out)

	manifests, _ := report[validateManifestsCommand].([]any)
	if len(manifests) != 1 {
		t.Fatalf("manifests = %#v", report[validateManifestsCommand])
	}

	entry, _ := manifests[0].(map[string]any)
	if entry["cluster"] != labName || entry["ok"] != true {
		t.Fatalf("manifest report = %#v", entry)
	}
}

func TestValidateManifestFlagMissingAndOverride(t *testing.T) {
	lab := tempValidationLab(t, nil)
	labMissing := tempValidationLab(t, func(body string) string {
		return strings.Replace(body, "manifest: capi/cluster.yaml", "manifest: capi/missing.yaml", 1)
	})
	t.Chdir(lab)
	missing := filepath.Join(lab, "capi", "missing.yaml")
	out, _, err := validateParityRun(t, quietFlag, commandValidate, "--manifest", "capi/missing.yaml")
	requireErrorText(t, err, "validation error: --manifest does not exist: "+missing)

	if strings.Contains(out, "Configuration valid:") ||
		!strings.Contains(out, "Manifests valid: k8labs") {
		t.Fatalf("missing override output = %q", out)
	}

	out, _, err = validateParityRun(
		t,
		quietFlag,
		commandValidate,
		"--manifest",
		"capi/missing.yaml",
		outputFlagName,
		jsonFormat,
	)
	requireErrorText(t, err, "validation error: --manifest does not exist: "+missing)
	report := decodeValidationJSON(t, out)

	problems, _ := report["problems"].([]any)
	if len(problems) != 1 || problems[0] != "--manifest does not exist: "+missing {
		t.Fatalf("problems = %#v", report["problems"])
	}

	manifests, _ := report[validateManifestsCommand].([]any)
	if len(manifests) != 1 || manifests[0].(map[string]any)["cluster"] != labName {
		t.Fatalf("manifests = %#v", report[validateManifestsCommand])
	}

	t.Chdir(labMissing)

	out, _, err = validateParityRun(t, quietFlag, commandValidate, "--manifest", "capi/cluster.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, "Manifests valid: --manifest") || strings.Contains(out, "Manifests valid: k8labs") {
		t.Fatal(out)
	}

	out, _, err = validateParityRun(
		t,
		quietFlag,
		commandValidate,
		"--manifest",
		"capi/missing2.yaml",
		outputFlagName,
		jsonFormat,
	)
	missing2 := filepath.Join(labMissing, "capi", "missing2.yaml")
	requireErrorText(t, err, "validation error: --manifest does not exist: "+missing2)
	report = decodeValidationJSON(t, out)

	problems, _ = report["problems"].([]any)
	if len(problems) != 1 || problems[0] != "--manifest does not exist: "+missing2 {
		t.Fatalf("problems = %#v", report["problems"])
	}

	if manifests, _ := report[validateManifestsCommand].([]any); len(manifests) != 0 {
		t.Fatalf("manifests = %#v", report[validateManifestsCommand])
	}
}

func TestValidatePreservesRelativeConfigAndManifestPaths(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)

	out, _, err := validateParityRun(t, quietFlag, configFlag, "k8labs.yaml", commandValidate)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, "Configuration valid: k8labs.yaml\nDependency lock valid: versions.lock.yaml\n") {
		t.Fatal(out)
	}

	jsonOut, _, err := validateParityRun(
		t,
		quietFlag,
		configFlag,
		"./k8labs.yaml",
		commandValidate,
		outputFlagName,
		jsonFormat,
	)
	if err != nil {
		t.Fatal(err)
	}

	report := decodeValidationJSON(t, jsonOut)
	if report["config"] != "./k8labs.yaml" || report["lock"] != "./versions.lock.yaml" {
		t.Fatalf("report paths = %#v", report)
	}

	manifestOut, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		"--manifest",
		"./capi/cluster.yaml",
		outputFlagName,
		jsonFormat,
	)
	if err != nil {
		t.Fatal(err)
	}

	manifestReport := decodeValidationJSON(t, manifestOut)

	manifests, _ := manifestReport[validateManifestsCommand].([]any)
	if len(manifests) != 2 {
		t.Fatalf("manifests = %#v", manifestReport[validateManifestsCommand])
	}

	override, _ := manifests[1].(map[string]any)

	files, _ := override["files"].([]any)
	if len(files) != 1 || files[0] != lab+"/./capi/cluster.yaml" {
		t.Fatalf("override files = %#v", override)
	}
}

func TestValidateManifestsDiscoversConfigFromParentDirectory(t *testing.T) {
	lab := tempValidationLab(t, nil)

	sub := filepath.Join(lab, "nested", "deeper")
	if err := os.MkdirAll(sub, 0o700); err != nil {
		t.Fatal(err)
	}

	t.Chdir(sub)

	out, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, outputFlagName, jsonFormat)
	if err != nil {
		t.Fatal(err)
	}

	report := decodeValidationJSON(t, out)
	if report["cluster"] != labName || report["ok"] != true || report["objects"] != float64(7) {
		t.Fatalf("report = %#v", report)
	}

	files, _ := report["files"].([]any)
	if len(files) != 1 || files[0] != filepath.Join(lab, "capi", "cluster.yaml") {
		t.Fatalf("files = %#v", report["files"])
	}

	explicit := "../../capi/cluster.yaml"

	text, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, explicit)
	if err != nil {
		t.Fatal(err)
	}

	wantPath := filepath.ToSlash(sub) + "/../../capi/cluster.yaml"
	if !strings.Contains(text, wantPath) {
		t.Fatalf("explicit output %q does not contain %q", text, wantPath)
	}

	addonOut, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"--addons-dir",
		"capi/addons",
		"../../capi/cluster.yaml",
		"../../capi/addons/rbac-crs.yaml",
	)
	if err != nil {
		t.Fatalf("addons dir should resolve from config directory: %v\n%s", err, addonOut)
	}
}

func TestValidateManifestsIgnoresImplicitConfigErrors(t *testing.T) {
	lab := tempValidationLab(t, nil)
	if err := os.WriteFile(filepath.Join(lab, "k8labs.yaml"), []byte("clusters: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(lab)
	_, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand)
	requireErrorText(t, err, "validation error: no manifest paths given and no k8labs.yaml found to name one")

	out, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, "capi/cluster.yaml")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, "Manifests valid: manifests") {
		t.Fatal(out)
	}

	_, _, err = validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"--config",
		"k8labs.yaml",
		"capi/cluster.yaml",
	)
	if err == nil || !strings.Contains(err.Error(), "configuration error: invalid") {
		t.Fatalf("explicit broken config error = %v", err)
	}
}

func TestValidateManifestsNoConfigAndClusterSelection(t *testing.T) {
	lab := tempValidationLab(t, nil)
	empty := t.TempDir()
	root := validateParityRoot(t)

	raw, err := os.ReadFile(filepath.Join(root, "capi", "cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(empty, "cluster.yaml"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(empty)
	_, _, err = validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand)
	requireErrorText(t, err, "validation error: no manifest paths given and no k8labs.yaml found to name one")

	out, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"--cluster",
		"missing",
		"cluster.yaml",
		outputFlagName,
		jsonFormat,
	)
	if err != nil {
		t.Fatal(err)
	}

	report := decodeValidationJSON(t, out)
	if report["cluster"] != validateManifestsCommand || report["ok"] != true {
		t.Fatalf("report = %#v", report)
	}

	t.Chdir(lab)
	_, _, err = validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"--cluster",
		"missing",
		"capi/cluster.yaml",
	)
	requireErrorText(t, err, `validation error: unknown cluster "missing"; defined clusters: k8labs`)

	_, _, err = validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"--cluster",
		"",
		"capi/cluster.yaml",
	)
	requireErrorText(t, err, `validation error: unknown cluster ""; defined clusters: k8labs`)

	_, _, err = validateParityRun(t, quietFlag, clusterFlag, "", commandValidate)
	requireErrorText(t, err, `validation error: unknown cluster ""; defined clusters: k8labs`)
}

func TestValidateManifestsConfigPathsAndLegacyIOErrors(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)
	missing := filepath.Join(lab, "missing.yaml")
	_, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, "missing.yaml")
	requireErrorText(
		t,
		err,
		"failed to read "+missing+"\n  caused by: No such file or directory (os error 2)",
	)

	bad := filepath.Join(lab, "bad.yaml")
	if err := os.WriteFile(bad, []byte("apiVersion: cluster.x-k8s.io/v1beta2\nkind: Cluster\nmetadata: {name: x}\n  bad: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"bad.yaml",
		outputFlagName,
		jsonFormat,
	)
	if err == nil {
		t.Fatal("malformed manifest accepted")
	}

	report := decodeValidationJSON(t, out)
	if report["objects"] != float64(0) || report["ok"] != false {
		t.Fatalf("report = %#v", report)
	}

	problems, _ := report["problems"].([]any)
	if len(problems) != 1 || !strings.HasPrefix(problems[0].(string), bad+": document 1: ") {
		t.Fatalf("problems = %#v", report["problems"])
	}
}

func TestValidateLockErrorsAreClassified(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)
	lockPath := filepath.Join(lab, "versions.lock.yaml")

	original, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(lockPath); err != nil {
		t.Fatal(err)
	}

	_, _, err = validateParityRun(t, quietFlag, commandValidate)
	requireErrorText(t, err, "lock file error: failed to read "+lockPath)

	if err := os.WriteFile(lockPath, []byte("kubernetes: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err = validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand)
	requireErrorText(t, err, "lock file error: failed to parse "+lockPath)

	schemaOne := strings.Replace(string(original), "schema_version: 2", "schema_version: 1", 1)
	if err := os.WriteFile(lockPath, []byte(schemaOne), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err = validateParityRun(t, quietFlag, commandValidate)
	requireErrorText(
		t,
		err,
		"lock file error: invalid "+lockPath+"\n  - schema_version 1 is not supported; this build requires 2",
	)

	emptyVersion := strings.Replace(string(original), "  version: \"v1.37.0\"\n  cri_o:", "  version: \"\"\n  cri_o:", 1)
	if err := os.WriteFile(lockPath, []byte(emptyVersion), 0o600); err != nil {
		t.Fatal(err)
	}

	_, _, err = validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand)
	if err == nil || !strings.Contains(err.Error(), "kubernetes.version must be a non-empty string") {
		t.Fatalf("empty version error = %v", err)
	}
}

func TestValidateManifestsAddonDirReportsRenderedIssues(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)

	out, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"--addons-dir",
		"missingdir",
		"capi/addons/rbac-crs.yaml",
		"capi/cluster.yaml",
	)
	if err == nil {
		t.Fatal("missing addon secret accepted")
	}

	problem := filepath.Join(lab, "capi", "addons", "rbac-crs.yaml") +
		": ClusterResourceSet rbac-crs: spec.resources references Secret rbac-manifests, " +
		"which is neither declared in this manifest set nor defined by any Secret in " +
		filepath.Join(lab, "missingdir") +
		"; the Secret must exist before the ClusterResourceSet is applied"
	if !strings.Contains(out, problem) || !strings.Contains(err.Error(), "k8labs:\n  - "+problem) {
		t.Fatalf("stdout=%q\nerror=%v", out, err)
	}
}

func TestValidateManifestsDeduplicatesDotSpellings(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)

	out, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"./capi/cluster.yaml",
		"capi/cluster.yaml",
		outputFlagName,
		jsonFormat,
	)
	if err != nil {
		t.Fatal(err)
	}

	report := decodeValidationJSON(t, out)

	files, _ := report["files"].([]any)
	if len(files) != 1 || report["objects"] != float64(7) {
		t.Fatalf("report = %#v", report)
	}
}

func TestValidateLegacyPathExpansionAndUnsetHome(t *testing.T) {
	lab := tempValidationLab(t, nil)
	home := t.TempDir()

	raw, err := os.ReadFile(filepath.Join(validateParityRoot(t), "capi", "cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(home, "weird"), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(lab)
	t.Setenv("HOME", home)

	out, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, "~weird")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, "file: "+filepath.Join(home, "weird")) {
		t.Fatal(out)
	}

	t.Setenv("HOME", "")

	out, _, err = validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, "capi/cluster.yaml")
	if err != nil || !strings.Contains(out, "Manifests valid: k8labs") {
		t.Fatalf("HOME unset with relative path: err=%v out=%q", err, out)
	}

	_, _, err = validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, "~/missing")
	requireErrorText(t, err, `validation error: cannot expand "~/missing": HOME is not set`)
}

func TestValidateManifestsUnreadablePathIsLegacyIOError(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)

	dir := filepath.Join(lab, "adir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	_, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, "adir")
	if err == nil || !strings.HasPrefix(err.Error(), "failed to read "+dir+"\n  caused by: ") {
		t.Fatalf("directory error = %v", err)
	}

	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		t.Fatal("error should format the legacy report, not leak a PathError")
	}
}

func TestValidateManifestsReportsDuplicateObjectsFromDistinctPaths(t *testing.T) {
	lab := tempValidationLab(t, nil)
	t.Chdir(lab)

	out, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"capi/../capi/cluster.yaml",
		"capi/cluster.yaml",
		outputFlagName,
		jsonFormat,
	)
	if err == nil || !strings.Contains(err.Error(), labName+":\n  - ") {
		t.Fatalf("error = %v", err)
	}

	report := decodeValidationJSON(t, out)
	if report["objects"] != float64(14) || report["ok"] != false {
		t.Fatalf("report = %#v", report)
	}

	problems, _ := report["problems"].([]any)
	if len(problems) != 7 {
		t.Fatalf("problems = %#v", report["problems"])
	}

	want := "ClusterClass hypervisor-cluster-template: ClusterClass hypervisor-cluster-template " +
		"is declared more than once in this manifest set; a duplicate apply would reown an object another document owns"
	if !strings.HasSuffix(problems[0].(string), ": "+want) {
		t.Fatalf("problem[0] = %q", problems[0])
	}
}

func TestValidateManifestsWithoutConfigIgnoresAddonsDir(t *testing.T) {
	empty := t.TempDir()

	root := validateParityRoot(t)
	for _, name := range []string{"cluster.yaml", "addons/rbac-crs.yaml"} {
		raw, err := os.ReadFile(filepath.Join(root, "capi", name))
		if err != nil {
			t.Fatal(err)
		}

		target := filepath.Join(empty, name)
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(target, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Chdir(empty)

	out, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		"--addons-dir",
		"addons",
		"cluster.yaml",
		"addons/rbac-crs.yaml",
		outputFlagName,
		jsonFormat,
	)
	if err != nil {
		t.Fatal(err)
	}

	report := decodeValidationJSON(t, out)
	if report["ok"] != true || report["cluster"] != validateManifestsCommand {
		t.Fatalf("report = %#v", report)
	}
}
