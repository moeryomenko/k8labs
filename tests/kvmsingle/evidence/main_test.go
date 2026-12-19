package main

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func artifact(name, content string) string {
	sum := sha256.Sum256([]byte(content))
	return fmt.Sprintf("SINGLE-ARTIFACT %s %x %s\n", name, sum, base64.StdEncoding.EncodeToString([]byte(content)))
}

func TestRequiresCleanupAndRejectsSecrets(t *testing.T) {
	payload := artifact("failure.json", `{"token":"secret"}`)
	if err := extract(strings.NewReader(payload), t.TempDir()); err == nil {
		t.Fatal("accepted artifact before cleanup")
	}

	if err := extract(strings.NewReader("SINGLE-PASS cluster-deleted\n"+payload+"SINGLE-PASS artifact-export\n"), t.TempDir()); err == nil {
		t.Fatal("accepted secret")
	}

	good := artifact("failure.json", `{"stage":"readiness","success":false}`)

	dir := t.TempDir()
	if err := extract(strings.NewReader("SINGLE-PASS cluster-deleted\n"+good+"SINGLE-PASS artifact-export\n"), dir); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "failure.json")); err != nil {
		t.Fatal(err)
	}

	bad := strings.Replace(good, "failure.json ", "failure.json 0", 1)
	if err := extract(strings.NewReader("SINGLE-PASS cluster-deleted\n"+bad+"SINGLE-PASS artifact-export\n"), t.TempDir()); err == nil {
		t.Fatal("accepted wrong hash")
	}
}

func TestExactSuccessAndNoMixedFailure(t *testing.T) {
	var stream strings.Builder
	stream.WriteString("SINGLE-PASS cluster-deleted\n")

	for name := range allowedArtifacts() {
		if name != "failure.json" {
			stream.WriteString(artifact(name, `{"ok":true}`))
		}
	}

	stream.WriteString("SINGLE-PASS artifact-export\n")

	dir := t.TempDir()
	if err := extract(strings.NewReader(stream.String()), dir); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(dir, "binding.json")); err != nil {
		t.Fatal(err)
	}

	mixed := strings.Replace(
		stream.String(),
		"SINGLE-PASS artifact-export",
		artifact("failure.json", `{"stage":"error"}`)+"SINGLE-PASS artifact-export",
		1,
	)
	if err := extract(strings.NewReader(mixed), t.TempDir()); err == nil {
		t.Fatal("accepted mixed outcome")
	}
}

func TestExtractRejectsSymlinkEscape(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "least")); err != nil {
		t.Fatal(err)
	}

	var stream strings.Builder
	stream.WriteString("SINGLE-PASS cluster-deleted\n")

	for name := range allowedArtifacts() {
		if name != "failure.json" {
			stream.WriteString(artifact(name, `{"ok":true}`))
		}
	}

	stream.WriteString("SINGLE-PASS artifact-export\n")

	if err := extract(strings.NewReader(stream.String()), dir); err == nil {
		t.Fatal("followed symlink outside output directory")
	}

	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 {
		t.Fatalf("outside directory changed: %v %v", entries, err)
	}
}
