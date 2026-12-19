package evidencefile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPublishDirFreshAndNoReplace(t *testing.T) {
	parent := t.TempDir()

	dst := filepath.Join(parent, "out")
	if err := PublishDir(dst, map[string][]byte{"b": []byte("two"), "a": []byte("one")}); err != nil {
		t.Fatal(err)
	}

	if err := PublishDir(dst, map[string][]byte{"a": []byte("changed")}); err == nil {
		t.Fatal("existing output replaced")
	}

	data, err := os.ReadFile(filepath.Join(dst, "a"))
	if err != nil || string(data) != "one" {
		t.Fatal("existing artifact changed")
	}

	link := filepath.Join(parent, "link")
	if err = os.Symlink(dst, link); err != nil {
		t.Fatal(err)
	}

	if err = PublishDir(link, map[string][]byte{"x": []byte("bad")}); err == nil {
		t.Fatal("symlink output replaced")
	}

	for _, name := range []string{"../escape", "a/b", ".", "..", ""} {
		if err = PublishDir(filepath.Join(parent, "new"), map[string][]byte{name: []byte("bad")}); err == nil {
			t.Fatalf("accepted %q", name)
		}
	}
}
