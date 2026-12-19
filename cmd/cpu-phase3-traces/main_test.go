package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTraceSummaryDistinguishesObservedAndClaimed(t *testing.T) {
	dir := t.TempDir()

	raw := "header\n100 worker 123 20\n200 worker 123 40\nTotal throttle events: 3\n"
	if err := os.WriteFile(filepath.Join(dir, "bpf-trace-cpu-bound.txt"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(t.TempDir(), "out")

	var log bytes.Buffer
	if err := run([]string{"--trace-dir", dir, "--output-dir", out, "--compare"}, &log); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(out, "cpu-bound-analysis.json"))
	if err != nil {
		t.Fatal(err)
	}

	var got summary
	if err = json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}

	if got.Observed != 2 || got.Claimed == nil || *got.Claimed != 3 || got.Total != 60 || got.Mean == nil ||
		*got.Mean != 30 {
		t.Fatalf("%+v", got)
	}

	report, err := os.ReadFile(filepath.Join(out, "comparison-report.md"))
	if err != nil || !strings.Contains(string(report), "unverified") {
		t.Fatalf("%s %v", report, err)
	}

	if err = run([]string{"--trace-dir", dir, "--output-dir", out}, &log); err == nil {
		t.Fatal("overwrote output")
	}
}

func TestTraceRejectsBadNamesAndDuplicateSummary(t *testing.T) {
	if _, err := parse("../bad", nil); err == nil {
		t.Fatal("unsafe name accepted")
	}

	if _, err := parse("cpu", []byte("Total throttle events: 1\nTotal throttle events: 2\n")); err == nil {
		t.Fatal("duplicate summary accepted")
	}

	s, err := parse("cpu", nil)
	if err != nil || s.Mean != nil || s.Min != nil || s.Max != nil {
		t.Fatalf("empty trace falsely measured: %+v %v", s, err)
	}
}
