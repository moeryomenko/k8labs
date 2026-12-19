package validation

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestManifestWithUTF8BOMIsRejected(t *testing.T) {
	path := writeLegacyManifest(t, "bom.yaml", utf8BOM+"apiVersion: v1\nkind: ConfigMap\nmetadata: {name: x}\n")

	objects, problems, duplicates, err := ParseManifestSetDetailed([]string{path})
	if err != nil {
		t.Fatal(err)
	}

	if len(objects) != 0 || len(duplicates) != 0 || len(problems) != 1 {
		t.Fatalf("objects=%#v problems=%#v duplicates=%#v", objects, problems, duplicates)
	}

	want := path + ": " + bomManifestDiagnostic
	if problems[0] != want {
		t.Fatalf("problem = %q, want %q", problems[0], want)
	}

	if _, err = ParseManifests([]string{path}); err == nil || err.Error() != want {
		t.Fatalf("ParseManifests error = %v, want %q", err, want)
	}

	count, validateProblems, err := ValidateManifests([]string{path}, ValidateOptions{})
	if err != nil {
		t.Fatal(err)
	}

	if count != 0 || len(validateProblems) != 1 || validateProblems[0] != want {
		t.Fatalf("count=%d problems=%#v", count, validateProblems)
	}

	if err = CheckSchemas([]string{path}); err == nil || err.Error() != want {
		t.Fatalf("CheckSchemas error = %v, want %q", err, want)
	}

	var manifestErr ManifestError
	if !errors.As(err, &manifestErr) || len(manifestErr) != 1 {
		t.Fatalf("CheckSchemas error type = %T, want ManifestError", err)
	}
}

func TestAddonDirectoryIgnoresUTF8BOMManifest(t *testing.T) {
	dir := t.TempDir()
	manifest := filepath.Join(dir, "manifest.yaml")

	source := `apiVersion: v1
kind: Cluster
metadata: {name: lab, labels: {app: lab}}
---
apiVersion: v1
kind: ClusterResourceSet
metadata: {name: addons}
spec: {clusterSelector: {matchLabels: {app: lab}}, resources: [{kind: Secret, name: addon}]}
`
	if err := os.WriteFile(manifest, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}

	addons := filepath.Join(dir, "addons")
	if err := os.MkdirAll(addons, 0o700); err != nil {
		t.Fatal(err)
	}

	secret := utf8BOM + "apiVersion: v1\nkind: Secret\nmetadata: {name: addon}\n"
	if err := os.WriteFile(filepath.Join(addons, "secret.yaml"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}

	err := CheckAddons([]string{manifest}, addons)
	if err == nil || !strings.Contains(err.Error(), "Secret addon") {
		t.Fatalf("BOM addon secret must not satisfy references: %v", err)
	}
}
