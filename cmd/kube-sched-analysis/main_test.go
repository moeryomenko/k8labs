package main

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

func TestPlacementReduction(t *testing.T) {
	if _, err := readPods(strings.NewReader("block_id,profile,pod\nb,x,p\n")); err == nil {
		t.Fatal("missing columns accepted")
	}

	rows, err := readPods(
		strings.NewReader(
			"block_id,profile,pod,latency_ms,unschedulable,correct\nb1,least-allocated,p1,10,0,1\nb1,least-allocated,p2,20,0,1\nb1,least-allocated,p3,30,0,0\nb1,least-allocated,p4,9999,1,1\n",
		),
	)
	if err != nil {
		t.Fatal(err)
	}

	metrics := blockMetrics(rows)
	if len(metrics) != 2 || math.Abs(metrics[0].value-29.8) > 1e-9 || metrics[1].value != .75 {
		t.Fatalf("metrics = %+v", metrics)
	}

	if _, err = percentile(nil, 50); err == nil {
		t.Fatal("empty percentile accepted")
	}

	for _, tc := range []struct {
		lo, hi, p float64
		want      string
	}{{.01, .1, math.Log(1.05), "improvement"}, {-.1, -.01, -math.Log(1.05), "regression"}, {-.01, .01, 0, "equivalent"}, {-.2, .2, 0, "inconclusive"}} {
		if got := decision(tc.lo, tc.hi, tc.p); got != tc.want {
			t.Fatalf("decision %s, expected %s", got, tc.want)
		}
	}
}

func TestHistoricalSummaryGolden(t *testing.T) {
	out := t.TempDir()
	if err := run("testdata/pods.csv", out); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"summary.csv", summaryJsonFile} {
		want, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}

		got, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}

		if name == summaryJsonFile {
			var a, b any
			if err = json.Unmarshal(want, &a); err != nil {
				t.Fatal(err)
			}

			if err = json.Unmarshal(got, &b); err != nil {
				t.Fatal(err)
			}

			if !reflect.DeepEqual(a, b) {
				t.Fatalf("%s differs from historical reference", name)
			}
		} else if !bytes.Equal(got, want) {
			t.Fatalf("%s differs from historical reference", name)
		}
	}
}

func TestMissingControlAndUnscheduled(t *testing.T) {
	rows := []pod{{"b", "treatment", 10, false, true}, {"b", "treatment", 9999, true, true}}

	m := blockMetrics(rows)
	if m[0].value != 10 || m[1].value != 1 {
		t.Fatalf("metrics = %+v", m)
	}

	r, err := compare(m)
	if err != nil || len(r.Comparisons) != 0 || len(r.Skipped) != 2 || r.Skipped[0].Reason != "no control profile" {
		t.Fatalf("result %+v: %v", r, err)
	}
}

func TestNoComparisonStillWritesArtifacts(t *testing.T) {
	dir := t.TempDir()

	input := filepath.Join(dir, "pods.csv")
	if err := os.WriteFile(input, []byte("block_id,profile,pod,latency_ms,unschedulable,correct\nb1,least-allocated,p1,2,0,1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "out")
	if err := run(input, out); err == nil {
		t.Fatal("insufficient blocks accepted")
	}

	for _, name := range []string{"summary.csv", summaryJsonFile} {
		if _, err := os.Stat(filepath.Join(out, name)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPairedAndSkipped(t *testing.T) {
	rows := make([]metric, 0, 6)
	for _, b := range []string{"1", "2", "3"} {
		rows = append(rows, metric{b, control, latency, 100}, metric{b, "most-allocated", latency, 80})
	}

	r, err := compare(rows)
	if err != nil || len(r.Comparisons) != 1 || r.Comparisons[0].Ratio != 1.25 ||
		r.Comparisons[0].Decision != "improvement" {
		t.Fatalf("result %+v, %v", r, err)
	}

	if _, err = compare(append(rows, rows[0])); err == nil {
		t.Fatal("duplicate accepted")
	}

	r, err = compare(rows[:4])
	if err != nil || len(r.Skipped) != 1 || *r.Skipped[0].Shared != 2 {
		t.Fatalf("skip %+v %v", r, err)
	}
}
