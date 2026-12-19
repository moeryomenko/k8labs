package compat

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const corpusSecondCluster = `  second:
    namespace: default
    capi_name: k8labs
    manifest: capi/cluster.yaml
    kubernetes_version: v1.37.0
    network:
      bridge_name: k8sbr0
      cidr: 192.168.124.0/24
      gateway: 192.168.124.1
      dns: 192.168.124.1
      nat_table: k8slab
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
    workers:
      - name: md-0
        class: default-worker
        replicas: 1
        machine:
          cpu: 2
          ram: 4096
          disk: 40960
      - name: md-custom
        class: custom-worker
        replicas: 1
        machine:
          cpu: 2
          ram: 4096
          disk: 40960
`

func TestValidateReportDefaultClusterUsesSelectedCluster(t *testing.T) {
	lab := tempValidationLab(t, func(body string) string {
		return body + corpusSecondCluster
	})
	t.Chdir(lab)

	out, _, err := validateParityRun(
		t,
		quietFlag,
		clusterFlag,
		"second",
		commandValidate,
		outputFlagName,
		jsonFormat,
	)
	if err != nil {
		t.Fatal(err)
	}

	report := decodeValidationJSON(t, out)
	if report["default_cluster"] != "second" || report["ok"] != true {
		t.Fatalf("report = %#v", report)
	}

	text, _, err := validateParityRun(t, quietFlag, clusterFlag, "second", commandValidate)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(text, "(default: second)") {
		t.Fatalf("output = %q", text)
	}
}

func TestValidateRejectsUnknownManifestKindIntentionally(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "job.yaml")

	source := "apiVersion: batch/v1\nkind: Job\nmetadata: {name: smoke}\n"
	if err := os.WriteFile(manifest, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)

	_, _, err := validateParityRun(t, quietFlag, commandValidate, validateManifestsCommand, manifest)
	if err == nil || !strings.Contains(err.Error(), "unsupported manifest kind Job") {
		t.Fatalf("unknown kind error = %v", err)
	}
}

func TestValidateJSONContinuesAfterInvalidIdentityDocument(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "mixed.yaml")

	source := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: valid}\n---\n" +
		"spec: {only: fields}\n---\n- not\n- a\n- map\n"
	if err := os.WriteFile(manifest, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	t.Chdir(dir)

	out, _, err := validateParityRun(
		t,
		quietFlag,
		commandValidate,
		validateManifestsCommand,
		manifest,
		outputFlagName,
		jsonFormat,
	)
	if err == nil || !strings.HasPrefix(err.Error(), "validation error: manifests:") {
		t.Fatalf("error = %v", err)
	}

	report := decodeValidationJSON(t, out)
	if report["objects"] != float64(1) || report["ok"] != false {
		t.Fatalf("report = %#v", report)
	}

	problems, _ := report["problems"].([]any)

	want := []string{
		manifest + ": document 2: apiVersion is missing or empty",
		manifest + ": document 2: kind is missing or empty",
		manifest + ": document 2: metadata.name is missing or empty",
		manifest + ": document 3: document is not a YAML mapping",
	}
	if len(problems) != len(want) {
		t.Fatalf("problems = %#v", report["problems"])
	}

	for index := range want {
		if problems[index] != want[index] {
			t.Fatalf("problem[%d] = %v, want %q", index, problems[index], want[index])
		}
	}
}
