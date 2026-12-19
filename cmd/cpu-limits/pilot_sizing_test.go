package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestPilotSizingUnqualified(t *testing.T) {
	dir := t.TempDir()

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

		for i, col := range rows[0] {
			if col == modeSynthetic {
				index = i
			}
		}

		if index < 0 {
			t.Fatal("missing fixture column")
		}

		for i := range rows {
			rows[i] = append(rows[i][:index], rows[i][index+1:]...)
		}

		var b bytes.Buffer

		w := csv.NewWriter(&b)
		if err := w.WriteAll(rows); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(dir, name), b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := pilotSizing([]string{evidenceDirFlag, dir}, &out); err != nil {
		t.Fatal(err)
	}

	var result struct {
		Status     string `json:"status"`
		Admissible bool   `json:"admissible"`
		Estimate   struct {
			Status string `json:"status"`
		} `json:"estimate"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}

	if result.Status != statusUNQUALIFIED || result.Admissible || result.Estimate.Status != "COMPLETE" {
		t.Fatalf("unexpected result: %+v", result)
	}

	sizingFile := filepath.Join(dir, "unqualified-sizing.json")
	if err := pilotSizing([]string{evidenceDirFlag, dir, outputFlag, sizingFile}, &out); err != nil {
		t.Fatal(err)
	}

	if err := pilotSizing([]string{evidenceDirFlag, dir, outputFlag, sizingFile}, &out); err == nil {
		t.Fatal("overwrote sizing output")
	}

	out.Reset()

	if err := pilotAnalysis([]string{evidenceDirFlag, dir}, &out); err != nil {
		t.Fatal(err)
	}

	var report struct {
		Status     string `json:"status"`
		Admissible bool   `json:"admissible"`
		Contrasts  []struct {
			Decision string `json:"decision"`
		} `json:"contrasts"`
	}
	if err := json.Unmarshal(out.Bytes(), &report); err != nil {
		t.Fatal(err)
	}

	if report.Status != statusUNQUALIFIED || report.Admissible || len(report.Contrasts) != 16 ||
		report.Contrasts[0].Decision != "pilot descriptive" {
		t.Fatalf("unexpected descriptive analysis: %+v", report)
	}

	summary := filepath.Join(dir, "summary.json")
	if err := os.WriteFile(summary, out.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()

	if err := pilotReport([]string{"--summary-json", summary}, &out); err != nil ||
		!bytes.Contains(out.Bytes(), []byte(statusUNQUALIFIED)) {
		t.Fatalf("pilot report: %v %s", err, out.String())
	}

	if err := os.Remove(filepath.Join(dir, metricsCSVFile)); err != nil {
		t.Fatal(err)
	}

	out.Reset()

	if err := pilotSizing([]string{evidenceDirFlag, dir}, &out); err == nil || out.Len() != 0 {
		t.Fatalf("missing input: err=%v output=%q", err, out.String())
	}
}
