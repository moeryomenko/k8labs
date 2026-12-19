package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineAnalysis(t *testing.T) {
	dir := t.TempDir()

	input := filepath.Join(dir, "wrk.txt")
	if err := os.WriteFile(input, []byte("---WRK_RESULTS_START---\nlatency_p99_us,2000\n---WRK_RESULTS_END---"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{kindFlag, "wrk", inputFlag, input}, &out); err != nil ||
		!strings.Contains(out.String(), `"latency_p99_ms": 2`) {
		t.Fatal(out.String(), err)
	}

	if err := run([]string{kindFlag, "trace", inputFlag, input}, &out); err == nil {
		t.Fatal("accepted unpaired trace")
	}
}

func TestTraceRequiresCompletePairedCounters(t *testing.T) {
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace.csv")
	before := filepath.Join(dir, "before.json")

	after := filepath.Join(dir, "after.json")
	for path, content := range map[string]string{trace: "timestamp_ns,event,pid,comm\n100,switch,42,app\n1000000100,wakeup,42,app\n", before: `{"usage_usec":10,"throttled_usec":10,"nr_throttled":1}`, after: `{"usage_usec":110,"throttled_usec":110,"nr_throttled":2}`} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer

	args := []string{kindFlag, "trace", inputFlag, trace, "--before", before, "--after", after}
	if err := run(args, &out); err != nil || !strings.Contains(out.String(), `"throttled_share": 0.5`) {
		t.Fatalf("%s %v", out.String(), err)
	}

	if err := os.WriteFile(after, []byte(`{"usage_usec":0,"throttled_usec":110,"nr_throttled":2}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := run(args, &out); err == nil {
		t.Fatal("accepted reset")
	}
}
