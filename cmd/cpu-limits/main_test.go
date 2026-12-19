package main

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestDesignLegacyOrderAndValidation(t *testing.T) {
	var out bytes.Buffer
	if err := run(context.Background(), []string{designLabel, "--validate", jsonFlag}, &out); err != nil {
		t.Fatal(err)
	}

	var validation struct {
		Valid bool `json:"valid"`
		Count int  `json:"cell_count"`
	}
	if err := json.Unmarshal(out.Bytes(), &validation); err != nil || !validation.Valid || validation.Count != 36 {
		t.Fatalf("validation=%q err=%v", out.String(), err)
	}

	out.Reset()

	if err := run(context.Background(), []string{designLabel, planFlag, jsonFlag, blocksFlag, "2", seedFlag, "20261024"}, &out); err != nil {
		t.Fatal(err)
	}

	want, err := os.ReadFile("../../testdata/migration/reference/plans/cpu-limits.json")
	if err != nil {
		t.Fatal(err)
	}

	var a, b any
	if err = json.Unmarshal(out.Bytes(), &a); err != nil {
		t.Fatal(err)
	}

	if err = json.Unmarshal(want, &b); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(a, b) {
		t.Fatal("historical order differs")
	}

	for _, args := range [][]string{{designLabel}, {designLabel, planFlag, "--validate"}, {designLabel, planFlag, blocksFlag, "0"}} {
		if err := run(context.Background(), args, io.Discard); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestSyntheticDryRunWritesMarkedReportWithoutOverwrite(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "dry-run")

	var out bytes.Buffer
	if err := run(context.Background(), []string{"dry-run", outputDirFlag, dest}, &out); err != nil {
		t.Fatal(err)
	}

	for _, phase := range []string{"pilot", "confirmatory"} {
		for _, file := range []string{blocksCsvFile, cgroupsCSVFile, metricsCSVFile} {
			f, err := os.Open(filepath.Join(dest, phase, file))
			if err != nil {
				t.Fatal(err)
			}

			rows, err := csv.NewReader(f).ReadAll()
			if err != nil {
				t.Fatal(err)
			}

			if err = f.Close(); err != nil {
				t.Fatal(err)
			}

			if len(rows) < 2 || rows[0][len(rows[0])-1] != modeSynthetic {
				t.Fatal("missing synthetic marker")
			}

			for _, r := range rows[1:] {
				if r[len(r)-1] != "true" {
					t.Fatal("unmarked synthetic row")
				}
			}
		}
	}

	b, err := os.ReadFile(filepath.Join(dest, "analysis", "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	before := append([]byte(nil), b...)

	var summary struct {
		Synthetic bool `json:"synthetic"`
		Cells     []struct {
			Synthetic bool `json:"synthetic"`
		} `json:"cells"`
	}
	if err = json.Unmarshal(b, &summary); err != nil || !summary.Synthetic || len(summary.Cells) != 108 {
		t.Fatalf("summary %v %d %v", summary.Synthetic, len(summary.Cells), err)
	}

	for _, c := range summary.Cells {
		if !c.Synthetic {
			t.Fatal("unmarked cell")
		}
	}

	for _, name := range []string{"summary.md", "report.md"} {
		b, err = os.ReadFile(filepath.Join(dest, "analysis", name))
		if err != nil || !strings.Contains(string(b), "SYNTHETIC DATA ONLY") {
			t.Fatalf("%s: %v", name, err)
		}
	}

	b, err = os.ReadFile(filepath.Join(dest, "analysis", "figures", "performance-heatmap.svg"))
	if err != nil {
		t.Fatal(err)
	}

	var doc struct{ XMLName xml.Name }
	if err = xml.Unmarshal(b, &doc); err != nil || doc.XMLName.Local != "svg" {
		t.Fatalf("SVG: %v", err)
	}

	decoder := xml.NewDecoder(bytes.NewReader(b))
	cells := 0

	for {
		token, e := decoder.Token()
		if errors.Is(e, io.EOF) {
			break
		}

		if e != nil {
			t.Fatal(e)
		}

		if start, ok := token.(xml.StartElement); ok && start.Name.Local == "rect" {
			for _, a := range start.Attr {
				if a.Name.Local == "class" && a.Value == "contrast-cell" {
					cells++
				}
			}
		}
	}

	if cells != 16 || !bytes.Contains(b, []byte("ratio")) || !bytes.Contains(b, []byte("cpu-bound")) {
		t.Fatalf("heatmap lacks labeled data cells: %d", cells)
	}

	report, err := os.ReadFile(filepath.Join(dest, "analysis", "report.md"))
	if err != nil || !bytes.Contains(report, []byte("108 synthetic cells and 16 contrasts")) ||
		!bytes.Contains(report, []byte("underpowered")) {
		t.Fatalf("report=%q error=%v", report, err)
	}

	if err = run(context.Background(), []string{"dry-run", outputDirFlag, dest}, io.Discard); err == nil {
		t.Fatal("existing output accepted")
	}

	after, err := os.ReadFile(filepath.Join(dest, "analysis", "summary.json"))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatal("existing output changed")
	}
}

func TestSyntheticDryRunCancelledDoesNotPublish(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	dest := filepath.Join(t.TempDir(), "cancelled")
	if err := dryRun(ctx, dest); err == nil {
		t.Fatal("cancelled generation accepted")
	}

	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("cancelled output exists")
	}
}
