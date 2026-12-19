package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestArtifactsAreExplicitAndFresh(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "monitoring")

	var out bytes.Buffer
	if err := run([]string{"--output-dir", dir}, &out); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"promql-queries.json", "grafana-dashboard.json", "prometheus-alerts.yaml"} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}

		var v any
		if err = json.Unmarshal(raw, &v); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}

	q, err := os.ReadFile(filepath.Join(dir, "promql-queries.json"))
	if err != nil {
		t.Fatal(err)
	}

	var queries map[string]string
	if err = json.Unmarshal(q, &queries); err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{"container_cpu_cfs_throttled_periods_total", "container_cpu_cfs_periods_total", "> 0"} {
		if !strings.Contains(queries["throttled_period_fraction"], want) {
			t.Fatalf("missing %q", want)
		}
	}

	guide, err := os.ReadFile(filepath.Join(dir, "PROMETHEUS_GUIDE.md"))
	if err != nil || !strings.Contains(string(guide), "not the fraction of wall time") {
		t.Fatal("missing qualification")
	}

	if err = run([]string{"--output-dir", dir}, &out); err == nil {
		t.Fatal("overwrote output")
	}
}
