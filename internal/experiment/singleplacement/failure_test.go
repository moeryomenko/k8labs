package singleplacement

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestFailureDiagnosticsPreserveExistingArtifacts(t *testing.T) {
	dir := t.TempDir()

	path := filepath.Join(dir, "result.json")
	if err := os.WriteFile(path, []byte("existing"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := WriteFailure(dir, "settings"); err == nil {
		t.Fatal("accepted nonempty directory")
	}

	got, err := os.ReadFile(path)
	if err != nil || string(got) != "existing" {
		t.Fatalf("result changed: %q %v", got, err)
	}

	if _, err := os.Lstat(filepath.Join(dir, "failure.json")); !os.IsNotExist(err) {
		t.Fatalf("unexpected failure marker: %v", err)
	}
}

func TestFailureDiagnosticsFixedAllowlist(t *testing.T) {
	stages := []string{
		"settings",
		"session",
		"deadline",
		"artifacts",
		"lease",
		nodesLabel,
		fieldNamespace,
		"default-scheduler",
		capacityLabel,
		"binding",
		"scheduler-start",
		leastLabel,
		valueMost,
		"restore",
	}
	for _, stage := range stages {
		t.Run(stage, func(t *testing.T) {
			dir := t.TempDir()
			if err := WriteFailure(dir, stage); err != nil {
				t.Fatal(err)
			}

			data, err := os.ReadFile(filepath.Join(dir, "failure.json"))
			if err != nil {
				t.Fatal(err)
			}

			var record map[string]any
			if err = json.Unmarshal(data, &record); err != nil {
				t.Fatal(err)
			}

			if len(record) != 4 || record["format"] != "k8labs.single-placement-failure/v1" || record["stage"] != stage ||
				record["success"] != false ||
				record["cleanup_verified"] != false {
				t.Fatalf("unexpected record %s", data)
			}

			if err := WriteFailure(dir, stage); err == nil {
				t.Fatal("overwrote diagnostic")
			}
		})
	}

	if err := WriteFailure(t.TempDir(), "credentials"); err == nil {
		t.Fatal("accepted unknown code")
	}
}
