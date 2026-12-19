package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	analysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
)

func TestAttachTraceChecksIdentityAndPreservesInteger(t *testing.T) {
	p := filepath.Join(t.TempDir(), "trace.json")

	raw := `{"protocol":"cpu-limits-v1","trace_rows":[{"run_id":"r","block":"b","cell_id":"c","event":"runqueue_delay","ts_ns":18446744073709551614,"pid":5,"latency_ns":2}]}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	cells := []analysis.Cell{{RunID: "r", BlockID: "b", CellID: "c"}}

	summary := map[string]json.RawMessage{}
	if err := attachTrace(p, cells, summary); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(summary["trace_rows"]), "18446744073709551614") {
		t.Fatal("lost timestamp precision")
	}

	if err := os.WriteFile(p, []byte(strings.Replace(raw, `"block":"b"`, `"block":"foreign"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := attachTrace(p, cells, map[string]json.RawMessage{}); err == nil {
		t.Fatal("joined foreign trace")
	}

	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := attachTrace(p, []analysis.Cell{{RunID: "r\x00b", BlockID: "c", CellID: "x"}}, map[string]json.RawMessage{}); err == nil {
		t.Fatal("invalid identity accepted")
	}
}
