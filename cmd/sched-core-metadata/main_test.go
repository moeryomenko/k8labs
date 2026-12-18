package main

import (
	"strings"
	"testing"
)

func TestPortPreservesFirstEligibleEntry(t *testing.T) {
	value, err := port(strings.NewReader(`{"publish_table":{"entries":{"worker-md-x":{"22":111},"cp-z":{"22":222},"cp-a":{"22":333}}}}`))
	if err != nil || value != "222" {
		t.Fatalf("port %q: %v", value, err)
	}
}

func TestMetadata(t *testing.T) {
	path, got, err := metadata("modes", []string{"out", "run", "worker", "node", "ip", "kernel", "full", "3", "8", "2", "1", "quota,latency", "up,smp"})
	if err != nil || path != "out" || got["reps"] != 3 || got["duration_s"] != 8.0 || len(got["scenarios"].([]string)) != 2 {
		t.Fatalf("%q %+v %v", path, got, err)
	}
	if _, _, err = metadata("delta", []string{"too-few"}); err == nil {
		t.Fatal("invalid count accepted")
	}
	if _, err = number("NaN", false); err == nil {
		t.Fatal("nonfinite value accepted")
	}
}

func TestDeltaAndStealMetadata(t *testing.T) {
	_, delta, err := metadata("delta", []string{"out", "run", "stock", "b1", "node", "ip", "kernel", "full", "3", "8", "2", "1", "quota,wakeup", "10000"})
	if err != nil || delta["parent_weight"] != 10000 || delta["arm"] != "stock" || len(delta["scenarios"].([]string)) != 2 {
		t.Fatalf("delta %+v: %v", delta, err)
	}
	_, steal, err := metadata("steal", []string{"out", "run", "3", "2", "8", "2", "node", "2,4", "2", "1000", "500", "200", "data"})
	if err != nil {
		t.Fatal(err)
	}
	governor, ok := steal["governor"].(map[string]any)
	if !ok || governor["interval_ms"] != 1000 || governor["high_threshold"] != 500 || steal["scenarios"] != "steal" {
		t.Fatalf("steal %+v", steal)
	}
}
