package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHistoricalMatrix(t *testing.T) {
	dir := filepath.Join("..", "..", "research", "cpu-limits", "evidence", "phase7", "kernel-comparison")

	var out bytes.Buffer

	err := run(
		[]string{
			inputFlag,
			filepath.Join(dir, "cfs-rows-20261026T212246Z.jsonl"),
			inputFlag,
			filepath.Join(dir, "scx_lavd-performance-rows-20261026T212246Z.jsonl"),
		},
		&out,
	)
	if err != nil {
		t.Fatal(err)
	}

	var result struct {
		Verified bool      `json:"provenance_verified"`
		Verdict  bool      `json:"campaign_verdict"`
		Summary  []summary `json:"summary"`
	}
	if err = json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}

	if result.Verified || result.Verdict || len(result.Summary) != 110 {
		t.Fatalf("unexpected result %d", len(result.Summary))
	}

	found := false

	for _, v := range result.Summary {
		if v.Arm == "cfs" && v.Scenario == "weighted_threads" && v.Mode == "up" && v.Group == "w400-t1" {
			found = true

			if v.Reps != 2 || v.ShareMean == nil || *v.ShareMean != 0.2243 || v.CPUSecondsMean != 6.1997 {
				t.Fatalf("unexpected summary %+v", v)
			}
		}
	}

	if !found {
		t.Fatal("missing cfs group")
	}
}

func TestRejectInvalidAndUnqualifiedInputs(t *testing.T) {
	if err := run(nil, &bytes.Buffer{}); err == nil {
		t.Fatal("live operation accepted")
	}

	dir := t.TempDir()

	path := filepath.Join(dir, "rows")
	for _, data := range []string{"", `{"run_id":"x"}` + "\n", `{"run_id":"x","run_id":"y"}` + "\n", strings.Repeat("a", 1<<20+1)} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		if err := run([]string{inputFlag, path}, &bytes.Buffer{}); err == nil {
			t.Fatal("accepted invalid data")
		}
	}

	if err := os.Symlink(path, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{inputFlag, filepath.Join(dir, "link")}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted symlink")
	}
}

func TestRejectIncompleteAndDuplicateRows(t *testing.T) {
	usage, throttle := uint64(10), uint64(0)

	r := row{
		Run:       "x",
		Arm:       "cfs",
		Node:      "node",
		Kernel:    "kernel",
		CPUs:      2,
		Elapsed:   1,
		Scenario:  "quota",
		Mode:      "smp",
		Group:     "limited",
		Kind:      "group",
		CPUMax:    "50000 100000",
		Rep:       1,
		Weight:    100,
		Threads:   2,
		Usage:     &usage,
		Throttled: &throttle,
	}
	if _, err := reduce([]row{r}); err == nil {
		t.Fatal("accepted incomplete cell")
	}

	open := r
	open.Group = "open"
	open.CPUMax = "max 100000"

	result, err := reduce([]row{r, open})
	if err != nil || len(result) != 2 || result[0].ShareMean == nil || *result[0].ShareMean != 0.5 {
		t.Fatalf("%v %v", result, err)
	}

	if _, err = reduce([]row{r, open, r}); err == nil {
		t.Fatal("accepted duplicate row")
	}

	open.Synthetic = true
	if _, err = reduce([]row{r, open}); err == nil {
		t.Fatal("accepted synthetic row")
	}
}
