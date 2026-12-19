package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestSimulationAndLiveGate(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--family", "modes"}, &out); err == nil {
		t.Fatal("live dispatch accepted")
	}

	if err := run([]string{"--simulate", "--family", "modes"}, &out); err != nil {
		t.Fatal(err)
	}

	var result struct {
		Scope    string `json:"scope"`
		Eligible bool   `json:"campaign_eligible"`
		Rows     []any  `json:"rows"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || result.Scope != "synthetic" || result.Eligible ||
		len(result.Rows) == 0 {
		t.Fatal(result, err)
	}
}
