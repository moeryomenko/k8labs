package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestGuideUsesObservedEvidence(t *testing.T) {
	dir := t.TempDir()

	data := `{"workload_type":"cpu|bound","qos_class":"guaranteed","experiment_id":"x","duration_seconds":10,"workload_exit_code":0,"workload_logs":"cpu 11854 120.02 453.95 0.14 98.76 26.10","baseline_cgroup":{"cpu_stat":"nr_periods 10\nnr_throttled 2\nthrottled_usec 20"},"final_cgroup":{"cpu_stat":"nr_periods 30\nnr_throttled 7\nthrottled_usec 1000020"}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := guide(dir, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{`cpu\|bound`, `98.76`, `5/20`, `1.000`, `Missing observations are unavailable`} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}
}

func TestGuideRejectsCounterResetWithoutOutput(t *testing.T) {
	dir := t.TempDir()

	data := `{"workload_type":"cpu","qos_class":"best","experiment_id":"x","baseline_cgroup":{"cpu_stat":"nr_periods 10\nnr_throttled 2\nthrottled_usec 20"},"final_cgroup":{"cpu_stat":"nr_periods 9\nnr_throttled 2\nthrottled_usec 20"}}`
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := guide(dir, &out); err == nil || out.Len() != 0 {
		t.Fatal("reset accepted")
	}
}

func TestGuideEscapesEvidenceAndRejectsOneSided(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.json")

	data := `{"workload_type":"<script>&","qos_class":"best","experiment_id":"[click](https://bad.invalid)","baseline_cgroup":null,"final_cgroup":null}`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := guide(dir, &out); err != nil {
		t.Fatal(err)
	}

	s := out.String()
	for _, want := range []string{`&lt;script&gt;&amp;`, `\[click\]\(https://bad.invalid\)`, statusUnavailable} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in %s", want, s)
		}
	}

	for _, data := range []string{`{"workload_type":"cpu","qos_class":"best","experiment_id":"x","baseline_cgroup":{}}`, `{"workload_type":"cpu","qos_class":"best","experiment_id":"x","final_cgroup":{}}`} {
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		out.Reset()

		if err := guide(dir, &out); err == nil || out.Len() != 0 {
			t.Fatal("one-sided accepted")
		}
	}
}

func TestGuideReportsMixedExplicitMissingFinal(t *testing.T) {
	dir := t.TempDir()
	valid := `{"workload_type":"cpu-bound","qos_class":"burstable","experiment_id":"valid","baseline_cgroup":{"cpu_stat":"nr_periods 10\nnr_throttled 2\nthrottled_usec 20"},"final_cgroup":{"cpu_stat":"nr_periods 30\nnr_throttled 7\nthrottled_usec 1000020"}}`

	missing := `{"workload_type":"cpu-bound","qos_class":"guaranteed","experiment_id":"missing","baseline_cgroup":{"cpu_stat":"nr_periods 14\nnr_throttled 13\nthrottled_usec 70000"},"final_cgroup":null}`
	for name, data := range map[string]string{"a.json": valid, "b.json": missing} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := guide(dir, &out); err != nil {
		t.Fatal(err)
	}

	text := out.String()
	if !strings.Contains(text, "5/20") ||
		!strings.Contains(
			text,
			"| missing | cpu-bound | guaranteed | unavailable | unavailable | unavailable | unavailable | unavailable |",
		) {
		t.Fatal(text)
	}
}
