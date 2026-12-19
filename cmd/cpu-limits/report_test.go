package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestReportCommandSyntheticAndFreshOutput(t *testing.T) {
	dir := t.TempDir()
	md := filepath.Join(dir, "summary.md")
	dst := filepath.Join(dir, "report.md")

	if err := os.WriteFile(md, []byte("Summary"), 0o600); err != nil {
		t.Fatal(err)
	}

	args := []string{
		"--summary-json",
		"../../testdata/migration/reference/synthetic/cpu-limits/analysis/summary.json",
		"--summary-md",
		md,
		outputFlag,
		dst,
	}

	var out bytes.Buffer
	if err := reportCommand(args, &out); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(dst)
	if err != nil || !bytes.Contains(raw, []byte("SYNTHETIC")) || !bytes.Contains(raw, []byte("## Limitations")) {
		t.Fatalf("report: %s %v", raw, err)
	}

	if err := reportCommand(args, &out); err == nil {
		t.Fatal("report overwrote output")
	}
}
