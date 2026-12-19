package dataview

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestUsageAndPrunePreviewAreReadOnly(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "attempt-invalid"), 0o700); err != nil {
		t.Fatal(err)
	}

	file := filepath.Join(root, "attempt-invalid", "data")
	if err := os.WriteFile(file, []byte("hello"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(t.TempDir(), filepath.Join(root, "external")); err != nil {
		t.Fatal(err)
	}

	usage, err := Measure(root)
	if err != nil || usage.Files != 1 || usage.Bytes != 5 || usage.SkippedSymlinks != 1 {
		t.Fatalf("usage %+v: %v", usage, err)
	}

	first, err := Preview(root)
	if err != nil {
		t.Fatal(err)
	}

	second, err := Preview(root)
	if err != nil || !reflect.DeepEqual(first, second) || len(first) != 0 {
		t.Fatalf("preview %v: %v", second, err)
	}

	if data, err := os.ReadFile(file); err != nil || string(data) != "hello" {
		t.Fatalf("artifact changed: %s %v", data, err)
	}

	if _, err = Measure("relative"); err == nil {
		t.Fatal("relative root accepted")
	}

	if _, err = Measure(filepath.Join(root, "external")); err == nil {
		t.Fatal("symlink root accepted")
	}
}
