package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestRequiresExplicitContextAndRejectsExecAuth(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), nil, &out); err == nil {
		t.Fatal("missing flags accepted")
	}

	dir := t.TempDir()
	input := filepath.Join(dir, "input.json")
	cfg := filepath.Join(dir, "config")

	if err := os.WriteFile(input, []byte(`{"run_id":"r","namespace":"cpu-limits","node":"node","targets":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	data := `apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: https://127.0.0.1:1
contexts:
- name: x
  context:
    cluster: c
    user: u
users:
- name: u
  user:
    exec:
      apiVersion: client.authentication.k8s.io/v1
      command: forbidden
      interactiveMode: Never
`
	if err := os.WriteFile(cfg, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	args := []string{"--root", dir, "--input", input, "--kubeconfig", cfg, "--context", "x"}
	if err := run(context.Background(), args, &out); err == nil {
		t.Fatal("exec auth accepted")
	}

	if _, err := os.Stat(filepath.Join(dir, "expected.json")); !os.IsNotExist(err) {
		t.Fatal("wrote inventory")
	}
}
