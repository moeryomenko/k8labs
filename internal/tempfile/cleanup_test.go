package tempfile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCleanup(t *testing.T) {
	for _, path := range []string{"", ".", "..", "/", "a/..", "a/.", "a/b/..", "a/"} {
		if _, err := New(path, true); err == nil {
			t.Fatalf("accepted unsafe path %q", path)
		}
	}

	parent := t.TempDir()

	file, err := os.CreateTemp(parent, "file-")
	if err != nil {
		t.Fatal(err)
	}

	name := file.Name()
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}

	c, err := New(name, false)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Lstat(name); !os.IsNotExist(err) {
		t.Fatalf("file remains: %v", err)
	}

	dir, err := os.MkdirTemp(parent, "dir-")
	if err != nil {
		t.Fatal(err)
	}

	target := filepath.Join(parent, "target")
	if err := os.WriteFile(target, []byte("safe"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}

	c, err = New(dir, true)
	if err != nil {
		t.Fatal(err)
	}

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(target); err != nil {
		t.Fatalf("symlink target removed: %v", err)
	}

	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("directory remains: %v", err)
	}
}

func TestPublishedPreservesReplacement(t *testing.T) {
	dir := t.TempDir()

	f, err := os.CreateTemp(dir, "file-")
	if err != nil {
		t.Fatal(err)
	}

	name := f.Name()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	c, err := New(name, false)
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Rename(name, filepath.Join(dir, "published")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(name, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}

	c.Published()

	if err := c.Close(); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(name); err != nil {
		t.Fatal(err)
	}
}
