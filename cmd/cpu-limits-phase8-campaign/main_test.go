package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflinePreviewAndRefusal(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "factors.json")
	output := filepath.Join(dir, "plan.json")

	if err := os.WriteFile(input, []byte(`{"cpu":[100,200],"workload":["http","compute"]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var out, errout bytes.Buffer

	args := make([]string, 0, 7)

	args = append(args, "--factors", input, "--output", output, "--budget-cap", "2")
	if status := run(args, &out, &errout); status != 2 {
		t.Fatalf("budget status %d: %s", status, errout.String())
	}

	if _, err := os.Stat(output); !os.IsNotExist(err) {
		t.Fatal("budget failure wrote output")
	}

	args = append(args, "--fractional-on-over-budget")
	if status := run(args, &out, &errout); status != 0 {
		t.Fatalf("status %d: %s", status, errout.String())
	}

	data, err := os.ReadFile(output)
	if err != nil || !strings.Contains(string(data), `"design": "fractional"`) {
		t.Fatalf("output: %s %v", data, err)
	}

	if status := run(args, &out, &errout); status != 1 {
		t.Fatal("existing output overwritten")
	}
}

func TestFactorJSONValidation(t *testing.T) {
	for _, raw := range []string{`{"x":[1,2],"x":[3,4]}`, `{"x":[1,2]} {}`, `{"x":1}`} {
		if _, err := factorsFrom(strings.NewReader(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}

type failedWriter struct{}

func (failedWriter) Write([]byte) (int, error) { return 0, errors.New("write failed") }

func TestPreviewReportsOutputWriteFailure(t *testing.T) {
	dir := t.TempDir()

	input := filepath.Join(dir, "factors.json")
	if err := os.WriteFile(input, []byte(`{"cpu":[100,200]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var errout bytes.Buffer
	if status := run([]string{"--factors", input, "--output", filepath.Join(dir, "plan.json")}, failedWriter{}, &errout); status != 1 {
		t.Fatalf("status %d, want 1: %s", status, errout.String())
	}
}
