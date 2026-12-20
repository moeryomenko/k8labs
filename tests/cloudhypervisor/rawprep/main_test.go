//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCopyAndVerifyPreservesTrailingSpace(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "target"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	if err := f.Truncate(16); err != nil {
		t.Fatal(err)
	}

	if err := copyAndVerify(strings.NewReader("disk"), f, 4); err != nil {
		t.Fatal(err)
	}

	got := make([]byte, 16)
	if _, err := f.ReadAt(got, 0); err != nil {
		t.Fatal(err)
	}

	if string(got[:4]) != "disk" || strings.Trim(string(got[4:]), "\x00") != "" {
		t.Fatalf("destination %q", got)
	}
}

func TestCopyAndVerifyRejectsShortSource(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "target"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()

	if err := copyAndVerify(strings.NewReader("short"), f, 16); err == nil {
		t.Fatal("short disk accepted")
	}
}

func TestOpenDiskRejectsHostFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "ordinary-file")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := openDisk(path, true, targetSize); err == nil {
		t.Fatal("ordinary file accepted as virtual disk")
	}
}
