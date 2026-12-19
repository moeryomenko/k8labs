package syntheticgen

import (
	"bytes"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestPythonRandomAndGauss(t *testing.T) {
	r := New(11)
	for i, w := range []float64{0.4523795535098186, 0.559772386080496, 0.9242105840237294, 0.4656500700997733, 0.5078412730622711} {
		if got := r.Float64(); got != w {
			t.Fatalf("random[%d]=%.17g", i, got)
		}
	}

	r = New(11)
	for i, w := range []float64{-1.224072675713965, 0.3775881983015979, 0.9949996276709397, -0.5132099485894354, -1.328979200686309} {
		if got := r.Gauss(0, 1); math.Abs(got-w) > 1e-14 {
			t.Fatalf("gauss[%d]=%.17g", i, got)
		}
	}
}

func TestLinuxRowsMatchCapturedInputs(t *testing.T) {
	for _, tc := range []struct {
		name           string
		injected, full bool
	}{{"null", false, false}, {"injected", true, false}, {"full", true, true}} {
		t.Run(tc.name, func(t *testing.T) {
			b, err := os.ReadFile(
				filepath.Join("..", "..", "..", "testdata/migration/reference/synthetic/linux-"+tc.name+".json"),
			)
			if err != nil {
				t.Fatal(err)
			}

			var fixture struct {
				Rows []map[string]string `json:"rows"`
			}
			if err = json.Unmarshal(b, &fixture); err != nil {
				t.Fatal(err)
			}

			got := LinuxRows(tc.injected, tc.full)
			if !reflect.DeepEqual(got, fixture.Rows) {
				for i := range got {
					if i >= len(fixture.Rows) || !reflect.DeepEqual(got[i], fixture.Rows[i]) {
						t.Fatalf("row %d got=%v want=%v", i, got[i], fixture.Rows[i])
					}
				}

				t.Fatalf("row counts got=%d want=%d", len(got), len(fixture.Rows))
			}
		})
	}
}

func TestCPUPhaseMatchesCapturedSourceRows(t *testing.T) {
	for _, phase := range []string{modePilot, modeConfirmatory} {
		t.Run(phase, func(t *testing.T) {
			blocks, cgroups, metrics, err := CPUPhase(phase)
			if err != nil {
				t.Fatal(err)
			}

			for _, tc := range []struct {
				name    string
				columns []string
				rows    []map[string]string
			}{{valueBlocks, cpuBlockColumns(), blocks}, {"cgroups", cpuCgroupColumns(), cgroups}, {"metrics", cpuMetricColumns(), metrics}} {
				var out bytes.Buffer
				if err := WriteCSV(&out, tc.columns, tc.rows); err != nil {
					t.Fatal(err)
				}

				want, err := os.ReadFile(
					filepath.Join(
						"..",
						"..",
						"..",
						"testdata",
						"migration",
						"reference",
						modeSynthetic,
						"cpu-limits",
						phase,
						tc.name+".csv",
					),
				)
				if err != nil {
					t.Fatal(err)
				}

				if !bytes.Equal(out.Bytes(), want) {
					gotLines := strings.Split(out.String(), "\n")

					wantLines := strings.Split(string(want), "\n")
					for i := range gotLines {
						if i >= len(wantLines) || gotLines[i] != wantLines[i] {
							t.Fatalf("%s row %d got=%q want=%q", tc.name, i, gotLines[i], wantLines[i])
						}
					}

					t.Fatalf("%s row count mismatch", tc.name)
				}
			}
		})
	}
}
