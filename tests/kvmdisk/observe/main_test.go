//go:build linux

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestObserveUsesDisposableFiles(t *testing.T) {
	image := filepath.Join(t.TempDir(), "image.qcow2")
	if err := os.WriteFile(image, []byte("offline fixture"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := run(image); err != nil {
		t.Fatal(err)
	}
}
