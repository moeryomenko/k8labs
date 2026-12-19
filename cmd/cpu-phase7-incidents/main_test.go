package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCLIPlanSimulationAndLiveRefusal(t *testing.T) {
	var out bytes.Buffer
	if err := run([]string{"--plan", "--scenarios", "spike,drain", "--drain-pdb"}, &out); err != nil ||
		!strings.Contains(out.String(), `"pdb_min_available": 2`) {
		t.Fatal(out.String(), err)
	}

	if err := run([]string{"--drain-node", "worker"}, &out); err == nil {
		t.Fatal("accepted live drain")
	}

	input := filepath.Join(t.TempDir(), "assumptions.json")

	raw := `{"unlimited_capacity_rps":4000,"limited_capacity_rps":1200,"replica_capacity_rps":400,"recovery_seconds":10,"hpa_replicas":[1,1,1,2,2,3,3]}`
	if err := os.WriteFile(input, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()

	if err := run([]string{"--simulate", input}, &out); err != nil ||
		!strings.Contains(out.String(), `"synthetic": true`) {
		t.Fatal(out.String(), err)
	}
}
