package compat

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

func validateParityRoot(t *testing.T) string {
	t.Helper()

	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	return root
}

func validateParityConfig(t *testing.T, edit func(string) string) string {
	t.Helper()
	root := validateParityRoot(t)

	raw, err := os.ReadFile(filepath.Join(root, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	body := strings.Replace(
		string(raw),
		"lock_file: versions.lock.yaml",
		"lock_file: "+filepath.Join(root, "versions.lock.yaml"),
		1,
	)

	body = strings.Replace(
		body,
		"manifest: capi/cluster.yaml",
		"manifest: "+filepath.Join(root, "capi", "cluster.yaml"),
		1,
	)
	if edit != nil {
		body = edit(body)
	}

	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return path
}

func validateParityRun(t *testing.T, args ...string) (stdout, stderr string, runErr error) {
	t.Helper()

	var out, errOut bytes.Buffer

	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&errOut)
	Register(root)
	root.SetArgs(args)
	err := root.Execute()

	return out.String(), errOut.String(), err
}

func TestValidateBareCommandPassesShippedConfiguration(t *testing.T) {
	cfg := validateParityConfig(t, nil)

	out, _, err := validateParityRun(t, configFlag, cfg, quietFlag, commandValidate)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, "Manifests valid: k8labs") {
		t.Fatal(out)
	}
}

func TestValidateBareCommandRejectsGatewayOutsideCIDR(t *testing.T) {
	fixture := filepath.Join("..", "validation", "testdata", "validation", "bad-network.yaml")

	fixture, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}

	cfg := validateParityConfig(t, func(body string) string {
		return strings.Replace(
			body,
			"manifest: "+filepath.Join(validateParityRoot(t), "capi", "cluster.yaml"),
			"manifest: "+fixture,
			1,
		)
	})

	out, _, err := validateParityRun(t, configFlag, cfg, quietFlag, commandValidate)
	if err == nil {
		t.Fatal("gateway outside CIDR accepted")
	}

	for _, part := range []string{"192.168.125.1 is outside", "clusters.k8labs.network.gateway is 192.168.124.1"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not contain %q", err, part)
		}
	}

	if !strings.Contains(out, "Manifests invalid: k8labs") {
		t.Fatal(out)
	}
}

func TestValidateManifestsCommandDeduplicatesRepeatedPaths(t *testing.T) {
	root := validateParityRoot(t)
	cluster := filepath.Join(root, "capi", "cluster.yaml")
	cfg := validateParityConfig(t, nil)

	out, _, err := validateParityRun(
		t,
		configFlag,
		cfg,
		quietFlag,
		jsonFlag,
		commandValidate,
		"manifests",
		cluster,
		cluster,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, `"objects": 7`) || !strings.Contains(out, `"ok": true`) {
		t.Fatal(out)
	}

	if count := strings.Count(out, cluster); count != 1 {
		t.Fatalf("file path appears %d times in report: %s", count, out)
	}
}

func TestValidateManifestsCommandRejectsDuplicateObjects(t *testing.T) {
	root := validateParityRoot(t)

	raw, err := os.ReadFile(filepath.Join(root, "capi", "cluster.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	duplicate := filepath.Join(t.TempDir(), "cluster-twice.yaml")
	if err := os.WriteFile(duplicate, append(append(append([]byte{}, raw...), []byte("---\n")...), raw...), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg := validateParityConfig(t, nil)

	_, _, err = validateParityRun(t, configFlag, cfg, quietFlag, commandValidate, "manifests", duplicate)
	if err == nil || !strings.Contains(err.Error(), "declared more than once") {
		t.Fatalf("duplicate objects accepted: %v", err)
	}
}

func TestValidateManifestsCommandRejectsVersionDrift(t *testing.T) {
	fixture := filepath.Join("..", "validation", "testdata", "validation", "version-drift.yaml")

	fixture, err := filepath.Abs(fixture)
	if err != nil {
		t.Fatal(err)
	}

	cfg := validateParityConfig(t, nil)

	_, _, err = validateParityRun(t, configFlag, cfg, quietFlag, commandValidate, "manifests", fixture)
	if err == nil {
		t.Fatal("version drift accepted")
	}

	for _, part := range []string{"v1.32.13", "v1.37.0", "kubernetes.version"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not contain %q", err, part)
		}
	}
}

func TestValidateManifestsCommandMissingFileNamesPath(t *testing.T) {
	missing := "/nonexistent/cluster.yaml"

	_, _, err := validateParityRun(t, quietFlag, commandValidate, "manifests", missing)
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("missing manifest error = %v", err)
	}
}

func TestValidateManifestsCommandRejectsTopologyOnlyClusterWithoutConfig(t *testing.T) {
	lab2 := filepath.Join(validateParityRoot(t), "capi", "cluster-lab2.yaml")
	t.Chdir(t.TempDir())

	_, _, err := validateParityRun(t, quietFlag, commandValidate, "manifests", lab2)
	if err == nil {
		t.Fatal("topology-only cluster accepted without ClusterClass")
	}

	for _, part := range []string{"hypervisor-cluster-template", "no ClusterClass is declared in this manifest set"} {
		if !strings.Contains(err.Error(), part) {
			t.Errorf("error %q does not contain %q", err, part)
		}
	}
}

func TestValidateManifestsCommandDeepImageSearchRoot(t *testing.T) {
	root := validateParityRoot(t)
	cluster := filepath.Join(root, "capi", "cluster.yaml")
	imageDir := t.TempDir()
	image := filepath.Join(imageDir, "k8labs-base.qcow2")
	cfg := validateParityConfig(t, func(body string) string {
		return strings.Replace(body, "base_image: build/k8labs-base.qcow2", "base_image: "+image, 1)
	})

	_, _, err := validateParityRun(t, configFlag, cfg, quietFlag, commandValidate, "--deep", "manifests", cluster)
	if err == nil || !strings.Contains(err.Error(), "does not exist on this host") {
		t.Fatalf("missing deep image accepted: %v", err)
	}

	if err := os.WriteFile(image, []byte("not a real qcow2"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err := validateParityRun(t, configFlag, cfg, quietFlag, commandValidate, "--deep", "manifests", cluster); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsUnknownClusterKey(t *testing.T) {
	cfg := validateParityConfig(t, nil)

	_, _, err := validateParityRun(
		t,
		configFlag,
		cfg,
		quietFlag,
		"--cluster",
		"does-not-exist",
		commandValidate,
	)
	if err == nil || !strings.Contains(err.Error(), "unknown cluster") ||
		!strings.Contains(err.Error(), "does-not-exist") {
		t.Fatalf("unknown cluster error = %v", err)
	}
}
