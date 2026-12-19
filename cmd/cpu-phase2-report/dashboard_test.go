package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDashboardObservedRatesAndEscaping(t *testing.T) {
	dir := t.TempDir()

	rows := []string{
		`{"workload_type":"cpu<script>","qos_class":"best","experiment_id":"one","workload_exit_code":0,"workload_logs":"cpu 11854 120.02 453.95 0.14 98.76 26.10"}`,
		`{"workload_type":"cpu<script>","qos_class":"best","experiment_id":"two","workload_exit_code":1,"workload_logs":"cpu 11854 120.02 453.95 0.14 20.00 26.10"}`,
		`{"workload_type":"other","qos_class":"best","experiment_id":"three"}`,
	}
	for i, row := range rows {
		if err := os.WriteFile(filepath.Join(dir, string(rune('a'+i))+".json"), []byte(row), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	var out bytes.Buffer
	if err := dashboard(dir, &out); err != nil {
		t.Fatal(err)
	}

	s := out.String()
	for _, want := range []string{"cpu&lt;script&gt;", "98.76", statusUnavailable, "width:100.00%"} {
		if !strings.Contains(s, want) {
			t.Fatalf("missing %q in %s", want, s)
		}
	}

	if strings.Contains(s, "cpu<script>") || strings.Contains(s, "20.00") || strings.Contains(s, "ZgotmplZ") {
		t.Fatal("unsafe or wrong dashboard")
	}
}

func TestDashboardRejectsInvalidEvidence(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := dashboard(dir, &out); err == nil || out.Len() != 0 {
		t.Fatal("invalid evidence accepted")
	}
}
