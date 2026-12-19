package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModesAnalyzeCLIRequiresSyntheticAndExports(t *testing.T) {
	dir := t.TempDir()
	meta := []byte(
		`{"run_id":"test","node":"synthetic","kernel":"test","cpus":2,"reps":1,"rows":3,"modes":["smp"],"scenarios":["weighted_threads"],"duration_s":10,"warmup_s":1}`,
	)
	groups := []struct {
		name                   string
		weight, threads, usage int
	}{{"w400-t1", 400, 1, 400}, {"w200-t2", 200, 2, 200}, {"w100-t4", 100, 4, 100}}

	var matrix bytes.Buffer

	for _, g := range groups {
		row := map[string]any{
			"scenario":   "weighted_threads",
			"mode":       "smp",
			"group":      g.name,
			"kind":       "group",
			"rep":        1,
			"usage_usec": g.usage,
			"elapsed_s":  10,
			"weight":     g.weight,
			"threads":    g.threads,
			"cpus":       2,
		}
		if err := json.NewEncoder(&matrix).Encode(row); err != nil {
			t.Fatal(err)
		}
	}

	metaPath, matrixPath := filepath.Join(dir, "meta.json"), filepath.Join(dir, "matrix.jsonl")
	if err := os.WriteFile(metaPath, meta, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(matrixPath, matrix.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	invoke := func(extra ...string) (string, error) {
		var out bytes.Buffer

		c := New(&out, &bytes.Buffer{})
		c.SetArgs(append([]string{commandExperiment, "modes-analyze", "--matrix", matrixPath, "--meta", metaPath}, extra...))
		err := c.Execute()

		return out.String(), err
	}
	if _, err := invoke(); err == nil {
		t.Fatal("unlabeled input accepted")
	}

	if out, err := invoke("--synthetic"); err != nil || !strings.Contains(out, `"synthetic":true`) {
		t.Fatalf("json %s %v", out, err)
	}

	if out, err := invoke("--synthetic", "--format", "metrics-csv"); err != nil ||
		!strings.Contains(out, "relative_to_smp") {
		t.Fatalf("metrics csv %s %v", out, err)
	}
}
