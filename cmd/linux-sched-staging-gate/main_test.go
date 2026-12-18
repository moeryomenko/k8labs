package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestStagingGate(t *testing.T) {
	root := t.TempDir()
	scx := filepath.Join(root, "scx")
	script := filepath.Join(root, "research/linux-sched/experiments/stage-scx.sh")
	if err := os.MkdirAll(filepath.Dir(script), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(script, nil, 0600); err != nil {
		t.Fatal(err)
	}
	r, ok := check(root, scx)
	if ok || !r.StagingScript || len(r.Binaries) != 3 {
		t.Fatal(r)
	}
	dir := filepath.Join(scx, "target/release")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, n := range schedulers {
		if err := os.WriteFile(filepath.Join(dir, n), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	r, ok = check(root, scx)
	if !ok {
		t.Fatal(r)
	}
}
