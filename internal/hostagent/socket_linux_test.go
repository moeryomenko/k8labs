//go:build linux

package hostagent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSocketRootMustBeOwnedDirectory(t *testing.T) {
	root := t.TempDir()
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}

	if err := CheckSocketRoot(root); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(root, link); err != nil {
		t.Fatal(err)
	}

	if err := CheckSocketRoot(link); err == nil {
		t.Fatal("symlink accepted")
	}

	if err := os.Chmod(root, 0o777); err != nil {
		t.Fatal(err)
	}

	if err := CheckSocketRoot(root); err == nil {
		t.Fatal("world-writable directory accepted")
	}

	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := CheckSocketRoot(file); err == nil {
		t.Fatal("regular file accepted")
	}
}
