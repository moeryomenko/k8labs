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

func TestSampleSizeTaskDoesNotCreateAdmissionArtifact(t *testing.T) {
	task, err := exec.LookPath("task")
	if err != nil {
		t.Skip("task executable unavailable")
	}

	base := t.TempDir()
	root := filepath.Join(base, "research", "cpu-limits")

	dir := filepath.Join(root, "pilot")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{blocksCsvFile, metricsCSVFile, cgroupsCSVFile} {
		raw, err := os.ReadFile(
			filepath.Join("..", "..", "testdata", "migration", "reference", modeSynthetic, "cpu-limits", "pilot", name),
		)
		if err != nil {
			t.Fatal(err)
		}

		rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
		if err != nil {
			t.Fatal(err)
		}

		index := -1

		for i, h := range rows[0] {
			if h == modeSynthetic {
				index = i
			}
		}

		if index < 0 {
			t.Fatal("fixture lacks synthetic column")
		}

		for i := range rows {
			rows[i] = append(rows[i][:index], rows[i][index+1:]...)
		}

		var b bytes.Buffer

		w := csv.NewWriter(&b)
		if err = w.WriteAll(rows); err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err = os.WriteFile(filepath.Join(root, "policies.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, task, "--taskfile", "../../research/cpu-limits/Taskfile.yml", "cpu-limits-sample-size")

	cmd.Env = append(os.Environ(), "K8LABS_RESEARCH_DATA_ROOT="+base, "GOMAXPROCS=2")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("task: %v %s", err, out)
	}

	raw, err := os.ReadFile(filepath.Join(root, "pilot-sizing-unqualified.json"))
	if err != nil {
		t.Fatal(err)
	}

	var result struct {
		Status     string `json:"status"`
		Admissible bool   `json:"admissible"`
	}
	if err = json.Unmarshal(raw, &result); err != nil || result.Status != statusUNQUALIFIED || result.Admissible {
		t.Fatalf("result %s: %v", raw, err)
	}

	if _, err = os.Stat(filepath.Join(root, "sample-size.json")); !os.IsNotExist(err) {
		t.Fatal("task created confirmatory admission artifact")
	}
}
