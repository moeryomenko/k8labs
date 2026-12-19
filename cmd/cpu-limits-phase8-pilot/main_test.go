package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const fixture = `{"format":"k8labs.phase8-pilot-input/v1","node_capacity_millicores":1000,"min_limit_millicores":50,"max_limit_millicores":250,"growth":2,"max_cells":2,"slo":{"max_p99_latency_ms":100,"min_throughput_rps":40,"max_error_ratio":0,"min_availability_ratio":0.99},"measurements":[{"limit_millicores":50,"before":{"at_seconds":1,"nr_periods":1,"nr_throttled":1,"throttled_usec":0,"usage_usec":0},"after":{"at_seconds":2,"nr_periods":2,"nr_throttled":2,"throttled_usec":100,"usage_usec":1000},"load":{"p50_latency_ms":5,"p99_latency_ms":150,"achieved_rate_rps":50,"error_ratio":0,"completed":100,"errors":0,"valid":true},"target_reached":true},{"limit_millicores":100,"before":{"at_seconds":1,"nr_periods":1,"nr_throttled":1,"throttled_usec":0,"usage_usec":0},"after":{"at_seconds":2,"nr_periods":2,"nr_throttled":2,"throttled_usec":100,"usage_usec":1000},"load":{"p50_latency_ms":5,"p99_latency_ms":40,"achieved_rate_rps":50,"error_ratio":0,"completed":100,"errors":0,"valid":true},"target_reached":true}]}`

func TestOfflinePilotCLI(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.json")
	out := filepath.Join(dir, "out.json")

	if err := os.WriteFile(input, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer

	args := []string{inputFlag, input, outFlag, out}
	if status := run(args, &stderr); status != 0 {
		t.Fatalf("status %d: %s", status, stderr.String())
	}

	data, err := os.ReadFile(out)
	if err != nil || !strings.Contains(string(data), `"passing_millicores": 100`) {
		t.Fatalf("%s %v", data, err)
	}

	if status := run(args, &stderr); status != 1 {
		t.Fatal("overwrote output")
	}
}

func TestPilotRejectsMissingEvidenceAndLiveDispatch(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "input.json")
	out := filepath.Join(dir, "out.json")

	if err := os.WriteFile(input, []byte(strings.Replace(fixture, `"nr_throttled":1,`, "", 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	var stderr bytes.Buffer
	if status := run([]string{inputFlag, input, outFlag, out}, &stderr); status != 2 {
		t.Fatalf("status %d", status)
	}

	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("invalid evidence wrote output")
	}

	if status := run([]string{inputFlag, input, outFlag, out, "--kubeconfig", "anything"}, &stderr); status != 2 {
		t.Fatal("accepted live dispatch")
	}
}
