package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPlotsCommandPublishesFreshFigures(t *testing.T) {
	dir := t.TempDir()

	input := filepath.Join(dir, "summary.json")
	if err := os.WriteFile(input, []byte(`{"cells":[],"contrasts":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "figures")

	var log bytes.Buffer

	args := []string{"plots", "--input", input, outputDirFlag, out}
	if err := run(context.Background(), args, &log); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(out, "performance-heatmap.svg"))
	if err != nil || !strings.Contains(string(raw), "NOT MEASURED") {
		t.Fatal("missing empty figure")
	}

	if err = run(context.Background(), args, &log); err == nil {
		t.Fatal("overwrote output")
	}
}

func TestPlotsRejectsInvalidWithoutPublication(t *testing.T) {
	dir := t.TempDir()

	input := filepath.Join(dir, "summary.json")
	if err := os.WriteFile(input, []byte(`{"cells":[],"cells":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "figures")
	if err := run(context.Background(), []string{"plots", "--summary", input, outputDirFlag, out}, &bytes.Buffer{}); err == nil {
		t.Fatal("duplicate summary accepted")
	}

	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("partial output published")
	}
}
