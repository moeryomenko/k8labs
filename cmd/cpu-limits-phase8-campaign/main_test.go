package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflinePreviewAndRefusal(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "factors.json")
	output := filepath.Join(dir, "plan.json")
	if err := os.WriteFile(input, []byte(`{"cpu":[100,200],"workload":["http","compute"]}`), 0600); err != nil {
		t.Fatal(err)
	}
	var out, errout bytes.Buffer
	args := []string{"--factors", input, "--output", output, "--budget-cap", "2"}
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
