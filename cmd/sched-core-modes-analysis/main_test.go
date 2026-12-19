package main

import (
	"encoding/csv"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoricalReferenceReports(t *testing.T) {
	raw, err := os.ReadFile("../../internal/experiment/analysis/modes/testdata/legacy-oracle.json")
	if err != nil {
		t.Fatal(err)
	}

	var f struct {
		Rows    []json.RawMessage `json:"rows"`
		Meta    json.RawMessage   `json:"meta"`
		Wide    []json.RawMessage `json:"wide"`
		Metrics []json.RawMessage `json:"metrics"`
		Pods    []json.RawMessage `json:"pods"`
	}
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	matrix, meta := filepath.Join(dir, "matrix"), filepath.Join(dir, "meta")

	lines := make([]string, 0, len(f.Rows))
	for _, row := range f.Rows {
		lines = append(lines, string(row))
	}

	if err = os.WriteFile(matrix, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(meta, f.Meta, 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "out")
	if err = run(matrix, meta, out); err != nil {
		t.Fatal(err)
	}

	for name, count := range map[string]int{"shares.csv": len(f.Wide), "metrics.csv": len(f.Metrics), "pods.csv": len(f.Pods)} {
		fd, e := os.Open(filepath.Join(out, name))
		if e != nil {
			t.Fatal(e)
		}

		records, e := csv.NewReader(fd).ReadAll()
		if ce := fd.Close(); e == nil {
			e = ce
		}

		if e != nil || len(records) != count+1 {
			t.Fatalf("%s: %d rows, %v", name, len(records), e)
		}
	}

	var summary struct {
		Wide             []json.RawMessage `json:"wide"`
		Metrics          []json.RawMessage `json:"metrics"`
		Pods             []json.RawMessage `json:"pods"`
		CampaignEligible bool              `json:"campaign_eligible"`
		Scope            string            `json:"scope"`
	}

	b, err := os.ReadFile(filepath.Join(out, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	if err = json.Unmarshal(b, &summary); err != nil {
		t.Fatal(err)
	}

	if len(summary.Wide) != len(f.Wide) || len(summary.Metrics) != len(f.Metrics) || summary.CampaignEligible ||
		summary.Scope != "historical-unverified" {
		t.Fatal("wrong report scope or row counts")
	}

	for _, pair := range []struct{ got, want []json.RawMessage }{{summary.Wide, f.Wide}, {summary.Metrics, f.Metrics}, {summary.Pods, f.Pods}} {
		if len(pair.got) != len(pair.want) {
			t.Fatal("wrong report row count")
		}

		for i := range pair.got {
			var got, want map[string]any
			if err = json.Unmarshal(pair.got[i], &got); err != nil {
				t.Fatal(err)
			}

			if err = json.Unmarshal(pair.want[i], &want); err != nil {
				t.Fatal(err)
			}

			if len(got) != len(want) {
				t.Fatalf("row %d: different fields", i)
			}

			for k, v := range want {
				actual, ok := got[k]
				if !ok {
					t.Fatalf("row %d: missing %s", i, k)
				}

				if n, ok := v.(float64); ok {
					a, ok := actual.(float64)
					if !ok || math.Abs(a-n) > 1e-8 {
						t.Fatalf("row %d %s: %v != %v", i, k, actual, v)
					}
				} else if actual != v {
					t.Fatalf("row %d %s: %v != %v", i, k, actual, v)
				}
			}
		}
	}

	for _, name := range []string{"summary.md", "mode-up.md", "mode-smp.md", "mode-concur.md", "mode-max.md", "mode-tasks.md"} {
		b, err = os.ReadFile(filepath.Join(out, name))
		if err != nil || !strings.Contains(string(b), "provenance unverified") {
			t.Fatalf("missing labeled report %s: %v", name, err)
		}
	}

	summaryMD, err := os.ReadFile(filepath.Join(out, "summary.md"))
	if err != nil {
		t.Fatal(err)
	}

	for _, heading := range []string{"## weighted_threads", "## qos_nested", "## quota", "## latency", "### Wakeup latency", "## Findings"} {
		if !strings.Contains(string(summaryMD), heading) {
			t.Errorf("missing heading %q", heading)
		}
	}

	if err = os.WriteFile(matrix, []byte(strings.Join(lines[:len(lines)-1], "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = run(matrix, meta, filepath.Join(dir, "truncated")); err == nil {
		t.Fatal("truncated matrix accepted")
	}

	if err = run(filepath.Join(dir, "missing"), meta, filepath.Join(dir, "missing-output")); err == nil {
		t.Fatal("missing matrix accepted")
	}
}
