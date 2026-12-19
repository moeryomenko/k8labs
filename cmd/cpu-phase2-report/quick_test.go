package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQuickReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, summaryJsonFile)

	data := `[{"workload_name":"cpu-fit","qos_class":"guaranteed","workload_type":"cpu-bound","duration_seconds":10,"baseline_cgroup":{"cpu_stat":"usage_usec 100\nnr_periods 10\nnr_throttled 2\nthrottled_usec 20","cpu_max":"100000 100000"},"final_cgroup":{"cpu_stat":"usage_usec 2000100\nnr_periods 30\nnr_throttled 7\nthrottled_usec 1000020","cpu_max":"100000 100000"},"cgroup_samples":[{},{}]}]`
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := quickReport(path, &out); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"CPU Used: 2.0s (0.20x", "Throttled: 1.0s", "Throttle Events: 5/20 periods (25.0%)", "CPU Limit: 1.0 cores", "Samples: 2"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("missing %q in %s", want, out.String())
		}
	}
}

func TestQuickRejectsIncompleteEvidence(t *testing.T) {
	for _, data := range []string{`[]`, `[{"workload_name":"cpu","qos_class":"best","workload_type":"cpu","duration_seconds":1,"baseline_cgroup":{"cpu_stat":"usage_usec 1"}}]`, `[{"workload_name":"cpu","qos_class":"best","workload_type":"cpu","duration_seconds":1,"baseline_cgroup":{"cpu_stat":"usage_usec 1"},"final_cgroup":{"cpu_stat":"usage_usec 2"}}]`} {
		path := filepath.Join(t.TempDir(), summaryJsonFile)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		if err := quickReport(path, &out); err == nil || out.Len() != 0 {
			t.Fatalf("accepted %s", data)
		}
	}
}

func TestQuickReportsExplicitMissingFinalAlongsideValidRow(t *testing.T) {
	valid := `{"workload_name":"cpu-burstable","qos_class":"burstable","workload_type":"cpu-bound","duration_seconds":120,"baseline_cgroup":{"cpu_stat":"usage_usec 100\nnr_periods 10\nnr_throttled 2\nthrottled_usec 20","cpu_max":"50000 100000"},"final_cgroup":{"cpu_stat":"usage_usec 2000100\nnr_periods 30\nnr_throttled 7\nthrottled_usec 1000020","cpu_max":"50000 100000"}}`
	missing := `{"workload_name":"cpu-guaranteed","qos_class":"guaranteed","workload_type":"cpu-bound","duration_seconds":120,"baseline_cgroup":{"cpu_stat":"usage_usec 912345\nnr_periods 14\nnr_throttled 13\nthrottled_usec 70000","cpu_max":"50000 100000"},"final_cgroup":null}`

	path := filepath.Join(t.TempDir(), summaryJsonFile)
	if err := os.WriteFile(path, []byte("["+valid+","+missing+"]"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := quickReport(path, &out); err != nil {
		t.Fatal(err)
	}

	text := out.String()
	if !strings.Contains(text, "Experiment: cpu-burstable") ||
		!strings.Contains(text, "Throttle Events: 5/20 periods (25.0%)") ||
		!strings.Contains(
			text,
			"Experiment: cpu-guaranteed\n  QoS Class: guaranteed\n  Workload Type: cpu-bound\n  Duration: 120.0s\n  Cgroup data: unavailable",
		) {
		t.Fatal(text)
	}
}

func TestQuickRejectsMalformedExplicitMissingPair(t *testing.T) {
	for _, data := range []string{`[{"workload_name":"cpu","qos_class":"best","workload_type":"cpu","duration_seconds":1,"baseline_cgroup":{"cpu_stat":"usage_usec 1"},"final_cgroup":null}]`, `[{"workload_name":"cpu","qos_class":"best","workload_type":"cpu","duration_seconds":1,"baseline_cgroup":null}]`, `[{"workload_name":"cpu","qos_class":"best","workload_type":"cpu","duration_seconds":1,"baseline_cgroup":null,"final_cgroup":17}]`, `[{"workload_name":"cpu","qos_class":"best","workload_type":"cpu","duration_seconds":1,"baseline_cgroup":{"cpu_stat":null},"final_cgroup":null}]`, `[{"workload_name":"cpu","qos_class":"best","workload_type":"cpu","duration_seconds":1,"baseline_cgroup":{"cpu_stat":"usage_usec 1\nnr_periods 1\nnr_throttled 0\nthrottled_usec 0","cpu_max":null},"final_cgroup":null}]`} {
		path := filepath.Join(t.TempDir(), summaryJsonFile)
		if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}

		var out bytes.Buffer
		if err := quickReport(path, &out); err == nil || out.Len() != 0 {
			t.Fatalf("accepted %s", data)
		}
	}
}
