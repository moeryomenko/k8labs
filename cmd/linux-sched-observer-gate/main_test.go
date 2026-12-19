package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGate(t *testing.T) {
	if r := check("../.."); !r.Manifest || !r.Validator {
		t.Fatal(r)
	}

	dir := t.TempDir()
	if r := check(dir); r.Manifest || r.Validator {
		t.Fatal(r)
	}

	p := filepath.Join(dir, "research", "linux-sched", "observers", "observer-daemonset.yaml")
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(p, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if r := check(dir); !r.Manifest || r.Validator {
		t.Fatal(r)
	}
}
