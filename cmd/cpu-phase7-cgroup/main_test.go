package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func fixture(t *testing.T) string {
	t.Helper()

	d := t.TempDir()
	if err := os.Mkdir(filepath.Join(d, "group"), 0o700); err != nil {
		t.Fatal(err)
	}

	for name, text := range map[string]string{"cgroup.controllers": "cpu memory\n", "cgroup.subtree_control": "cpu\n", "group/cpu.max": "50000 100000\n", "group/cpu.weight": "100\n", "group/cpu.stat": "usage_usec 10\nuser_usec 5\nsystem_usec 5\n", "group/cpu.pressure": "some avg10=1.00 avg60=2.00 avg300=3.00 total=40\n"} {
		if err := os.WriteFile(filepath.Join(d, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return d
}

func TestInspectRootedFixture(t *testing.T) {
	root := fixture(t)

	v, err := inspect(root, "group")
	if err != nil {
		t.Fatal(err)
	}

	files := v["cpu_files"].(map[string]observation)
	if !files["cpu.max"].Supported || files["cpu.idle"].Supported {
		t.Fatal(files)
	}

	maxValue := files["cpu.max"].Value.(map[string]any)
	if *maxValue["quota"].(*uint64) != 50000 || *maxValue["cpu_cores"].(*float64) != 0.5 {
		t.Fatal(maxValue)
	}

	var out bytes.Buffer
	if err = run([]string{"--root", root, "--group", "group"}, &out); err != nil {
		t.Fatal(err)
	}
}

func TestRejectInvalidAndSymlink(t *testing.T) {
	root := fixture(t)
	for _, group := range []string{"../escape", "missing", "/abs", "."} {
		if _, err := inspect(root, group); err == nil {
			t.Fatalf("accepted %s", group)
		}
	}

	if err := os.Symlink(filepath.Join(root, "group"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}

	if _, err := inspect(root, "link"); err == nil {
		t.Fatal("accepted link")
	}

	if err := os.WriteFile(filepath.Join(root, "group", "cpu.max"), []byte("bogus 100000"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := inspect(root, "group"); err == nil {
		t.Fatal("accepted malformed cpu.max")
	}

	for _, v := range []string{"NaN", "101", "-1"} {
		if _, err := parse("cpu.uclamp.min", v); err == nil {
			t.Fatal("bad uclamp")
		}
	}
}

func TestDirectorySubstitutionFails(t *testing.T) {
	root := fixture(t)

	_, err := inspectWithHook(root, "group", func() error {
		if err := os.Rename(filepath.Join(root, "group"), filepath.Join(root, "old")); err != nil {
			return err
		}

		return os.Mkdir(filepath.Join(root, "group"), 0o700)
	})
	if err == nil {
		t.Fatal("group substitution accepted")
	}

	base := t.TempDir()
	original := fixture(t)

	root = filepath.Join(base, "root")
	if err := os.Rename(original, root); err != nil {
		t.Fatal(err)
	}

	_, err = inspectWithHook(root, "group", func() error {
		if err := os.Rename(root, filepath.Join(base, "old-root")); err != nil {
			return err
		}

		return os.Mkdir(root, 0o700)
	})
	if err == nil {
		t.Fatal("root substitution accepted")
	}
}
