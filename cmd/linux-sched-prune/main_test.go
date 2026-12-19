package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func makeBlock(t *testing.T, root, scenario string, n int) {
	t.Helper()

	dir := filepath.Join(root, scenario, fmt.Sprintf("block-%02d", n))
	if err := os.MkdirAll(filepath.Join(dir, "observer-eevdf"), 0o700); err != nil {
		t.Fatal(err)
	}

	for name, data := range map[string]string{"metadata.json": "record", "perf.data.gz": "bulk", "observer-eevdf/runqlat.txt": "small", "observer-eevdf/sched-trace.csv.gz": "bulk"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPlanAndApply(t *testing.T) {
	root := t.TempDir()

	for _, sc := range []string{"pilot/http", "pilot/postgres", "legacy"} {
		for i := 1; i <= 3; i++ {
			makeBlock(t, root, sc, i)
		}
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}

	p, err := planPrune(r, 2)
	if closeErr := r.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}

	if err != nil || len(p.scenarios) != 3 || len(p.files) != 6 || p.kept == 0 {
		t.Fatal(p, err)
	}

	var out bytes.Buffer
	if err := run([]string{dataRootFlag, root, keepBlocksFlag, "2"}, &out); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(root, "pilot", "http", "block-01", "perf.data.gz")
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{dataRootFlag, root, keepBlocksFlag, "2", "--apply"}, &out); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("old file not removed")
	}

	for _, name := range []string{"metadata.json", "observer-eevdf/runqlat.txt"} {
		if _, err := os.Stat(filepath.Join(root, "pilot", "http", "block-01", name)); err != nil {
			t.Fatal(err)
		}
	}

	if _, err := os.Stat(filepath.Join(root, "pilot", "http", "block-03", "perf.data.gz")); err != nil {
		t.Fatal(err)
	}
}

func TestProtectsAnalysisSymlinksAndChangedFiles(t *testing.T) {
	root := t.TempDir()
	makeBlock(t, root, "http", 1)

	block := filepath.Join(root, "http", "block-01")
	if err := os.Mkdir(filepath.Join(block, analysisLabel), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(block, analysisLabel, "perf.data"), []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, filepath.Join(block, "perf.data.link")); err != nil {
		t.Fatal(err)
	}

	r, err := os.OpenRoot(root)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if err := r.Close(); err != nil {
			t.Error(err)
		}
	})

	p, err := planPrune(r, 0)
	if err != nil || len(p.files) != 2 {
		t.Fatal(p, err)
	}

	target := filepath.Join(root, p.files[0].path)
	if err = os.Rename(target, target+".old"); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(target, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = removeCandidate(r, p.files[0]); err == nil {
		t.Fatal("removed replacement")
	}

	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "keep" {
		t.Fatal(string(data), err)
	}
}

func TestInvalid(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{dataRootFlag, filepath.Join(t.TempDir(), "missing")}, &out); err == nil {
		t.Fatal("missing accepted")
	}

	if err := run([]string{dataRootFlag, t.TempDir(), keepBlocksFlag, "-1"}, &out); err == nil {
		t.Fatal("negative accepted")
	}

	if !strings.HasSuffix(human(2048), "KiB") {
		t.Fatal(human(2048))
	}
}
