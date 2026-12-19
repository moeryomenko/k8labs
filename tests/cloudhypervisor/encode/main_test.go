package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestEncodeRejectsBadInputAndExistingDestination(t *testing.T) {
	dir := t.TempDir()

	src, dst := filepath.Join(dir, "source"), filepath.Join(dir, "image")
	if err := os.WriteFile(src, []byte("short"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := encode(context.Background(), src, dst); err == nil {
		t.Fatal("short source accepted")
	}

	if err := os.Truncate(src, 32<<20); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(dst, []byte("untouched"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := encode(context.Background(), src, dst); err == nil {
		t.Fatal("existing destination accepted")
	}

	got, err := os.ReadFile(dst)
	if err != nil || string(got) != "untouched" {
		t.Fatalf("existing destination changed: %q, %v", got, err)
	}
}
