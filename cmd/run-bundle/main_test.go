package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBundleAndRedaction(t *testing.T) {
	dir := t.TempDir()
	lock, err := filepath.Abs("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TEST_TOKEN", "private-value")
	t.Setenv("API_KEY", "api-secret")
	t.Setenv("AUTH", "auth-secret")
	t.Setenv("TEST_VISIBLE", "visible")
	t.Setenv("OFFLINE", "1")
	if err = run(dir, "run-1", lock, false); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, "run-1", "environment.json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "private-value") || strings.Contains(string(raw), "api-secret") || strings.Contains(string(raw), "auth-secret") {
		t.Fatal("secret leaked")
	}
	var env map[string]string
	if err = json.Unmarshal(raw, &env); err != nil {
		t.Fatal(err)
	}
	if env["TEST_TOKEN"] != "<redacted>" || env["TEST_VISIBLE"] != "<redacted>" {
		t.Fatal("incorrect environment")
	}
	raw, err = os.ReadFile(filepath.Join(dir, "run-1", "run.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err = json.Unmarshal(raw, &doc); err != nil || doc["status"] != "complete" || doc["offline"] != true {
		t.Fatalf("bad run: %s %v", raw, err)
	}
	if err = run(dir, "run-1", lock, false); err == nil {
		t.Fatal("reused run id")
	}
	if err = run(dir, "../escape", lock, false); err == nil {
		t.Fatal("accepted escaping run id")
	}
}
func TestTailKeepsLastBytes(t *testing.T) {
	var b tail
	_, _ = b.Write([]byte(strings.Repeat("a", 22000) + "last"))
	if len(b.data) != 20000 || !strings.HasSuffix(string(b.data), "last") {
		t.Fatal("invalid bounded tail")
	}
}
