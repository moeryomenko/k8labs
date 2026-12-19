package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const parityClusterTail = `    control_plane:
      cpu: 1
      ram: 1024
      disk: 10240
`

func TestDiscoverRejectsInvalidUTF8AsReadFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "k8labs.yaml")

	if err := os.WriteFile(path, []byte("schema_version: 1\n# \xff\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, got, err := Discover(path, dir)

	want := "configuration error: failed to read " + path
	if err == nil || err.Error() != want || got != path {
		t.Fatalf("Discover error = %v path = %q, want %q", err, got, want)
	}
}

func TestClusterMapScalarKeysAndCollisionsMatchLegacy(t *testing.T) {
	body := `schema_version: 1
default_cluster: k8labs
clusters:
  1:
    kubernetes_version: v1.36.0
` + parityClusterTail + `  "1":
    kubernetes_version: v1.37.0
` + parityClusterTail + `  null:
    kubernetes_version: v1.37.0
` + parityClusterTail + `  true:
    kubernetes_version: v1.37.0
` + parityClusterTail + `  0x10:
    kubernetes_version: v1.37.0
` + parityClusterTail + `  k8labs:
    kubernetes_version: v1.37.0
` + parityClusterTail

	config, err := Parse([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	wantNames := []string{"0x10", "1", "k8labs", "null", "true"}
	if got := sortedConfigClusterNames(config.Clusters); strings.Join(got, ",") != strings.Join(wantNames, ",") {
		t.Fatalf("cluster names = %v, want %v", got, wantNames)
	}

	if config.Clusters["1"].KubernetesVersion != "v1.37.0" {
		t.Fatalf("colliding cluster key did not keep last value: %+v", config.Clusters["1"])
	}

	tilde := strings.Replace(body, "  true:\n", "  ~:\n", 1)

	_, err = Parse([]byte(tilde))
	if err == nil || !strings.Contains(err.Error(), `clusters.~ "~" must be lower-case`) {
		t.Fatalf("tilde cluster key error = %v", err)
	}
}

func TestDuplicateConfigKeysFollowLegacyTargetSemantics(t *testing.T) {
	duplicateCluster := `schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubernetes_version: v1.36.0
` + parityClusterTail + `  k8labs:
    kubernetes_version: v1.37.0
` + parityClusterTail

	config, err := Parse([]byte(duplicateCluster))
	if err != nil {
		t.Fatal(err)
	}

	if config.Clusters["k8labs"].KubernetesVersion != "v1.37.0" {
		t.Fatalf("duplicate cluster map entry did not keep last value: %+v", config.Clusters["k8labs"])
	}

	invalid := map[string]string{
		"duplicate struct field": `schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubernetes_version: v1.36.0
    kubernetes_version: v1.37.0
` + parityClusterTail,
		"duplicate top level": duplicateCluster + "\nclusters:\n  other:\n    kubernetes_version: v1.37.0\n" + parityClusterTail,
		"duplicate build field": `schema_version: 1
default_cluster: k8labs
global:
  build:
    only: first
    only: second
clusters:
  k8labs:
    kubernetes_version: v1.37.0
` + parityClusterTail,
	}
	for name, text := range invalid {
		t.Run(name, func(t *testing.T) {
			if _, err := Parse([]byte(text)); err == nil {
				t.Fatal("duplicate configuration key accepted")
			}
		})
	}

	unknownBuild := `schema_version: 1
default_cluster: k8labs
global:
  build:
    unknown_a: 1
    unknown_a: 2
    unknown_nested:
      x: 1
      x: 2
clusters:
  k8labs:
    kubernetes_version: v1.37.0
` + parityClusterTail

	if _, err := Parse([]byte(unknownBuild)); err != nil {
		t.Fatalf("duplicate unknown build keys rejected: %v", err)
	}
}
