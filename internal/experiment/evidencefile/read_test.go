package evidencefile

import (
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
)

func TestReadRejectsUnsafeAndOversize(t *testing.T) {
	dir := t.TempDir()

	regular := filepath.Join(dir, "a")
	if err := os.WriteFile(regular, []byte("abc"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got, err := Read(regular, 3); err != nil || string(got) != "abc" {
		t.Fatalf("%q %v", got, err)
	}

	if _, err := Read(regular, 2); err == nil {
		t.Fatal("oversize accepted")
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(regular, link); err != nil {
		t.Fatal(err)
	}

	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{link, fifo, dir} {
		if _, err := Read(p, 10); err == nil {
			t.Fatalf("accepted %s", p)
		}
	}
}

func TestReadBeneathRejectsTraversalAndLinks(t *testing.T) {
	root := t.TempDir()

	dir := filepath.Join(root, "dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("ok"), 0o600); err != nil {
		t.Fatal(err)
	}

	if got, err := ReadBeneath(root, "dir/a", 2); err != nil || string(got) != "ok" {
		t.Fatalf("%q %v", got, err)
	}

	if err := os.Symlink(dir, filepath.Join(root, "alias")); err != nil {
		t.Fatal(err)
	}

	for _, p := range []string{"../outside", "dir/../dir/a", "alias/a", "/etc/passwd"} {
		if _, err := ReadBeneath(root, p, 100); err == nil {
			t.Fatalf("accepted %s", p)
		}
	}
}
