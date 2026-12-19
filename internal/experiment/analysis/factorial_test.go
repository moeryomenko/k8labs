package analysis

import (
	"encoding/json"
	"math"
	"os"
	"testing"
)

func TestFactorialSyntheticCorpus(t *testing.T) {
	for _, name := range []string{"linux-null", "linux-injected", "linux-full"} {
		t.Run(name, func(t *testing.T) {
			b, e := os.ReadFile("../../../testdata/migration/reference/synthetic/" + name + ".json")
			if e != nil {
				t.Fatal(e)
			}

			var f struct {
				Rows     []FactorialRow `json:"rows"`
				Expected struct {
					Verdicts []FactorialVerdict `json:"verdicts"`
					Skipped  []FactorialSkip    `json:"skipped"`
				} `json:"expected"`
			}
			if e = json.Unmarshal(b, &f); e != nil {
				t.Fatal(e)
			}

			got, e := AnalyzeFactorial(f.Rows)
			if e != nil {
				t.Fatal(e)
			}

			var reference struct {
				Expected struct {
					Verdicts []map[string]any `json:"verdicts"`
					Skipped  []map[string]any `json:"skipped"`
				} `json:"expected"`
			}
			if e = json.Unmarshal(b, &reference); e != nil {
				t.Fatal(e)
			}

			encoded, e := json.Marshal(got)
			if e != nil {
				t.Fatal(e)
			}

			var actual struct {
				Verdicts []map[string]any `json:"verdicts"`
				Skipped  []map[string]any `json:"skipped"`
			}
			if e = json.Unmarshal(encoded, &actual); e != nil {
				t.Fatal(e)
			}

			checkKeys := func(got, want []map[string]any) {
				t.Helper()

				if len(got) != len(want) {
					t.Fatalf("row counts %d != %d", len(got), len(want))
				}

				for i := range want {
					if len(got[i]) != len(want[i]) {
						t.Fatalf("row %d keys: %v != %v", i, got[i], want[i])
					}

					for key, value := range want[i] {
						actualValue, ok := got[i][key]
						if !ok || (value == nil && actualValue != nil) {
							t.Fatalf("row %d key %q: %v != %v", i, key, actualValue, value)
						}
					}
				}
			}
			checkKeys(actual.Verdicts, reference.Expected.Verdicts)
			checkKeys(actual.Skipped, reference.Expected.Skipped)

			if len(got.Verdicts) != len(f.Expected.Verdicts) || len(got.Skipped) != len(f.Expected.Skipped) {
				t.Fatalf(
					"verdicts %d/%d skips %d/%d",
					len(got.Verdicts),
					len(f.Expected.Verdicts),
					len(got.Skipped),
					len(f.Expected.Skipped),
				)
			}

			for i, w := range f.Expected.Skipped {
				if got.Skipped[i] != w {
					t.Fatalf("skip %d: %+v != %+v", i, got.Skipped[i], w)
				}
			}

			for i, w := range f.Expected.Verdicts {
				g := got.Verdicts[i]
				if g.Workload != w.Workload || g.Metric != w.Metric || g.Scheduler != w.Scheduler || g.Contrast != w.Contrast ||
					g.Family != w.Family ||
					g.Policy != w.Policy ||
					g.Blocks != w.Blocks ||
					g.Effect != w.Effect ||
					g.Descriptive != w.Descriptive ||
					g.Decision != w.Decision ||
					math.Abs(g.Ratio-w.Ratio) > 1e-9 ||
					math.Abs(g.CILow-w.CILow) > 1e-9 ||
					math.Abs(g.CIHigh-w.CIHigh) > 1e-9 ||
					math.Abs(g.BootstrapLow-w.BootstrapLow) > 1e-9 ||
					math.Abs(g.BootstrapHigh-w.BootstrapHigh) > 1e-9 {
					t.Fatalf("row %d: got %+v want %+v", i, g, w)
				}
			}
		})
	}
}

func TestFactorialRejectsUnknownArm(t *testing.T) {
	_, err := AnalyzeFactorial(
		[]FactorialRow{
			{
				Block:     "b1",
				Workload:  "http",
				Metric:    "throughput",
				Scheduler: "unknown",
				Policy:    modeUnlimited,
				Direction: "higher-is-better",
				Value:     "1",
			},
		},
	)
	if err == nil {
		t.Fatal("unknown scheduler accepted")
	}
}
