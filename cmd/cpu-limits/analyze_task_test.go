package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestAnalyzeTaskUsesUnqualifiedGoOutput(t *testing.T) {
	task, err := exec.LookPath("task")
	if err != nil {
		t.Skip("task executable unavailable")
	}

	base := t.TempDir()
	root := filepath.Join(base, "research", "cpu-limits")

	dir := filepath.Join(root, "confirmatory")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{blocksCsvFile, metricsCSVFile, cgroupsCSVFile} {
		raw, err := os.ReadFile(
			filepath.Join("..", "..", "testdata", "migration", "reference", modeSynthetic, "cpu-limits", "confirmatory", name),
		)
		if err != nil {
			t.Fatal(err)
		}

		rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
		if err != nil {
			t.Fatal(err)
		}

		idx := -1

		for i, h := range rows[0] {
			if h == modeSynthetic {
				idx = i
			}
		}

		if idx < 0 {
			t.Fatal("missing fixture column")
		}

		for i := range rows {
			rows[i] = append(rows[i][:idx], rows[i][idx+1:]...)
		}

		var buf bytes.Buffer

		w := csv.NewWriter(&buf)
		if err = w.WriteAll(rows); err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	for _, name := range []string{"policies.json", "sample-size.json"} {
		if err = os.WriteFile(filepath.Join(root, name), []byte("{}"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, task, "--taskfile", "../../research/cpu-limits/Taskfile.yml", "cpu-limits-analyze")

	cmd.Env = append(os.Environ(), "K8LABS_RESEARCH_DATA_ROOT="+base, "GOMAXPROCS=2")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("task %v: %s", err, out)
	}

	raw, err := os.ReadFile(filepath.Join(root, "analysis", "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	var s struct {
		Status     string            `json:"status"`
		Admissible bool              `json:"admissible"`
		Cells      []json.RawMessage `json:"cells"`
	}
	if err = json.Unmarshal(raw, &s); err != nil || s.Status != statusUNQUALIFIED || s.Admissible || len(s.Cells) != 108 {
		t.Fatalf("unexpected summary %v %+v", err, s)
	}
}
