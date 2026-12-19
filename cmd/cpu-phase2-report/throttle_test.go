package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestThrottleReport(t *testing.T) {
	dir := t.TempDir()

	data := `{"workload_name":"cpu-fit","workload_type":"cpu-bound","qos_class":"guaranteed","duration_seconds":10,"cgroup_samples":[{"timestamp":"2026-01-01T00:00:00Z","cpu_weight":"100","cpu_max":"100000 100000","cpu_stat":"nr_periods 10\nnr_throttled 2\nthrottled_usec 20"},{"timestamp":"2026-01-01T00:00:02Z","cpu_weight":null,"cpu_max":null,"cpu_stat":"nr_periods 30\nnr_throttled 7\nthrottled_usec 1000020"}]}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := throttleReport(dir, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"Throttle events: 5", "Throttled time: 1000.0ms", "cpu.weight: 100", "25.0% of observed periods", "2.50 events/s", "QoS Class Comparison"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}
}

func TestThrottleRejectsResetsAndBadTimes(t *testing.T) {
	for _, second := range []string{`{"timestamp":"2026-01-01T00:00:02Z","cpu_stat":"nr_periods 5\nnr_throttled 2\nthrottled_usec 20"}`, `{"timestamp":"2025-01-01T00:00:00Z","cpu_stat":"nr_periods 30\nnr_throttled 7\nthrottled_usec 30"}`} {
		dir := t.TempDir()

		data := `{"workload_name":"cpu","workload_type":"cpu","qos_class":"best","duration_seconds":10,"cgroup_samples":[{"timestamp":"2026-01-01T00:00:00Z","cpu_stat":"nr_periods 10\nnr_throttled 2\nthrottled_usec 20"},` + second + `]}`
		if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		if err := throttleReport(dir, &out); err == nil || out.Len() != 0 {
			t.Fatal("invalid evidence accepted")
		}
	}
}

func TestCPUWeightRepresentations(t *testing.T) {
	for _, tc := range []struct {
		raw     string
		valid   bool
		missing bool
	}{{`"100"`, true, false}, {`100`, true, false}, {`null`, true, true}, {`"0"`, false, false}, {`100.5`, false, false}, {`"0100"`, false, false}, {`true`, false, false}} {
		t.Run(tc.raw, func(t *testing.T) {
			v, err := parseWeight([]byte(tc.raw))
			if (err == nil) != tc.valid {
				t.Fatalf("value=%v error=%v", v, err)
			}

			if tc.valid && ((v == nil) != tc.missing || v != nil && *v != 100) {
				t.Fatalf("value=%v", v)
			}
		})
	}
}
