package syntheticgen

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func compareValue(path string, a, b any) error {
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		if !ok || math.Abs(x-y) > 1e-9*math.Max(1, math.Max(math.Abs(x), math.Abs(y))) {
			return fmt.Errorf("%s numbers differ %v %v", path, a, b)
		}
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok || len(x) != len(y) {
			return fmt.Errorf("%s object shape differs", path)
		}

		for k, v := range x {
			w, ok := y[k]
			if !ok {
				return fmt.Errorf("%s missing %s", path, k)
			}

			if err := compareValue(path+"/"+k, v, w); err != nil {
				return err
			}
		}
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return fmt.Errorf("%s array shape differs", path)
		}

		for i := range x {
			if err := compareValue(fmt.Sprintf("%s/%d", path, i), x[i], y[i]); err != nil {
				return err
			}
		}
	default:
		if !reflect.DeepEqual(a, b) {
			return fmt.Errorf("%s differs %v %v", path, a, b)
		}
	}

	return nil
}

func compareJSON(t *testing.T, got, want []byte) {
	t.Helper()

	var a, b any
	if err := json.Unmarshal(got, &a); err != nil {
		t.Fatal(err)
	}

	if err := json.Unmarshal(want, &b); err != nil {
		t.Fatal(err)
	}

	if err := compareValue("$", a, b); err != nil {
		t.Fatal(err)
	}
}

func TestGeneratedArtifactsMatchLegacy(t *testing.T) {
	root := filepath.Join("..", "..", "..", "testdata", "migration", "reference", modeSynthetic)

	for _, tc := range []struct {
		name           string
		injected, full bool
	}{{"null", false, false}, {"injected", true, false}, {"full", true, true}} {
		t.Run("linux-"+tc.name, func(t *testing.T) {
			got, err := LinuxArtifact(tc.injected, tc.full)
			if err != nil {
				t.Fatal(err)
			}

			want, err := os.ReadFile(filepath.Join(root, "linux-"+tc.name+".json"))
			if err != nil {
				t.Fatal(err)
			}

			compareJSON(t, got, want)
		})
	}

	artifacts, err := CPUArtifacts()
	if err != nil {
		t.Fatal(err)
	}

	if len(artifacts) != 9 {
		t.Fatalf("artifact count %d", len(artifacts))
	}

	for name, got := range artifacts {
		t.Run("cpu/"+name, func(t *testing.T) {
			want, err := os.ReadFile(filepath.Join(root, "cpu-limits", name))
			if err != nil {
				t.Fatal(err)
			}

			if strings.HasSuffix(name, ".json") {
				compareJSON(t, got, want)
				return
			}

			if name != "analysis/summary.csv" {
				if !bytes.Equal(got, want) {
					t.Fatalf("source CSV differs")
				}

				return
			}

			a, err := csv.NewReader(bytes.NewReader(got)).ReadAll()
			if err != nil {
				t.Fatal(err)
			}

			b, err := csv.NewReader(bytes.NewReader(want)).ReadAll()
			if err != nil {
				t.Fatal(err)
			}

			if len(a) != len(b) {
				t.Fatal("CSV row count differs")
			}

			for i := range a {
				if len(a[i]) != len(b[i]) {
					t.Fatal("CSV column count differs")
				}

				for j, x := range a[i] {
					y := b[i][j]
					if x == y {
						continue
					}

					if j == 13 && i > 0 {
						compareJSON(t, []byte(x), []byte(y))
						continue
					}

					u, e1 := strconv.ParseFloat(x, 64)

					v, e2 := strconv.ParseFloat(y, 64)
					if e1 != nil || e2 != nil || math.Abs(u-v) > 1e-9*math.Max(1, math.Max(math.Abs(u), math.Abs(v))) {
						t.Fatalf("row=%d col=%d got=%q want=%q", i, j, x, y)
					}
				}
			}
		})
	}
}

func TestLegacyPlansRegenerated(t *testing.T) {
	plans, err := LegacyPlans()
	if err != nil {
		t.Fatal(err)
	}

	if len(plans) != 7 {
		t.Fatalf("plans %d", len(plans))
	}

	for name, plan := range plans {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(plan)
			if err != nil {
				t.Fatal(err)
			}

			want, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "migration", "reference", "plans", name))
			if err != nil {
				t.Fatal(err)
			}

			compareJSON(t, got, want)
		})
	}
}

func TestSyntheticFindingsRegenerated(t *testing.T) {
	findings, err := Findings(context.Background())
	if err != nil {
		t.Fatal(err)
	}

	for name, value := range findings {
		t.Run(name, func(t *testing.T) {
			got, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}

			want, err := os.ReadFile(filepath.Join("..", "..", "..", "testdata", "migration", "reference", "findings", name))
			if err != nil {
				t.Fatal(err)
			}

			compareJSON(t, got, want)
		})
	}
}
