package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestRenderFixtureAndRejectMissing(t *testing.T) {
	root := t.TempDir()

	dir := filepath.Join(root, "pod")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "cpu.stat"), []byte("usage_usec 1500000\nnr_periods 1\nnr_throttled 0\nthrottled_usec 0\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	inv := filepath.Join(root, "inventory.json")

	raw := `{"pods":[{"uid":"u","namespace":"ns","pod":"pod","qos":"Burstable","cell_id":"cell","containers":[{"name":"app","cgroups":{"container_leaf":"pod"}}]}]}`
	if err := os.WriteFile(inv, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	args := []string{"--root", root, "--inventory", inv, "--node", "node"}

	var out bytes.Buffer
	if err := run(args, &out); err != nil {
		t.Fatal(err)
	}

	if !bytes.Contains(out.Bytes(), []byte("UNQUALIFIED FIXTURE")) || !bytes.Contains(out.Bytes(), []byte(" 1.5\n")) {
		t.Fatalf("unexpected output %s", out.String())
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}

	out.Reset()

	if err := run(args, &out); err == nil || out.Len() != 0 {
		t.Fatal("missing cgroup accepted")
	}
}
