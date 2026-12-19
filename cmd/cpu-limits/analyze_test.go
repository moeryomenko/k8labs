package main

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestAnalyzeSyntheticAndUnqualifiedOutput(t *testing.T) {
	fixture := "../../testdata/migration/reference/synthetic/cpu-limits/confirmatory"
	dir := t.TempDir()

	paths := make([]string, 3)
	for i, name := range []string{blocksCsvFile, metricsCSVFile, cgroupsCSVFile} {
		paths[i] = filepath.Join(fixture, name)
	}

	args := func(dest string, synthetic bool) []string {
		a := []string{blocksFlag, paths[0], "--metrics", paths[1], "--cgroups", paths[2], outputDirFlag, dest}
		if synthetic {
			a = append(a, "--synthetic")
		}

		return a
	}
	dest := filepath.Join(dir, modeSynthetic)

	var out bytes.Buffer
	if err := analyzeCommand(args(dest, true), &out); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dest, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	var got struct {
		Synthetic bool              `json:"synthetic"`
		Cells     []json.RawMessage `json:"cells"`
		Contrasts []json.RawMessage `json:"contrasts"`
	}
	if err = json.Unmarshal(raw, &got); err != nil || !got.Synthetic || len(got.Cells) != 108 || len(got.Contrasts) != 16 {
		t.Fatalf("synthetic result %+v %v", got, err)
	}

	csvFile, err := os.Open(filepath.Join(dest, "summary.csv"))
	if err != nil {
		t.Fatal(err)
	}

	rows, err := csv.NewReader(csvFile).ReadAll()
	if closeErr := csvFile.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}

	if err != nil || len(rows) != 109 {
		t.Fatalf("csv rows=%d err=%v", len(rows), err)
	}

	if err := analyzeCommand(args(dest, true), &out); err == nil {
		t.Fatal("overwrote output")
	}

	for i, name := range []string{blocksCsvFile, metricsCSVFile, cgroupsCSVFile} {
		raw, err := os.ReadFile(filepath.Join(fixture, name))
		if err != nil {
			t.Fatal(err)
		}

		rows, err := csv.NewReader(bytes.NewReader(raw)).ReadAll()
		if err != nil {
			t.Fatal(err)
		}

		index := -1

		for j, h := range rows[0] {
			if h == modeSynthetic {
				index = j
			}
		}

		if index < 0 {
			t.Fatal("missing synthetic column")
		}

		for j := range rows {
			rows[j] = append(rows[j][:index], rows[j][index+1:]...)
		}

		var b bytes.Buffer

		w := csv.NewWriter(&b)
		if err = w.WriteAll(rows); err != nil {
			t.Fatal(err)
		}

		paths[i] = filepath.Join(dir, name)
		if err = os.WriteFile(paths[i], b.Bytes(), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	dest = filepath.Join(dir, "historical")
	if err = analyzeCommand(args(dest, false), &out); err != nil {
		t.Fatal(err)
	}

	raw, err = os.ReadFile(filepath.Join(dest, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	var historical struct {
		Status     string `json:"status"`
		Admissible bool   `json:"admissible"`
		Contrasts  []struct {
			Decision string   `json:"decision"`
			P        *float64 `json:"p_value"`
		} `json:"contrasts"`
	}
	if err = json.Unmarshal(raw, &historical); err != nil || historical.Status != statusUNQUALIFIED ||
		historical.Admissible ||
		len(historical.Contrasts) != 16 ||
		historical.Contrasts[0].Decision != "unqualified descriptive" ||
		historical.Contrasts[0].P != nil {
		t.Fatalf("historical output: %+v %v", historical, err)
	}
}
