package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestLocalSimulationAndNoReplay(t *testing.T) {
	cc, err := exec.LookPath("gcc")
	if err != nil {
		t.Skip("gcc unavailable")
	}

	dir := t.TempDir()
	if err = os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(dir, "cpu")

	cmd := exec.Command(cc, "-O2", "-pthread", "../../research/sched-core-modes/experiments/cpu_burn.c", "-o", binary)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v: %s", err, out)
	}

	raw, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	digest := fmt.Sprintf("%x", sha256.Sum256(raw))

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var out bytes.Buffer
	if err = run(ctx, dir, binary, digest, "one", .1, &out); err != nil {
		t.Fatal(err)
	}

	var result struct {
		Synthetic bool             `json:"synthetic"`
		Eligible  bool             `json:"campaign_eligible"`
		Cgroup    bool             `json:"cgroup_attached"`
		Rows      []map[string]any `json:"rows"`
	}
	if err = json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}

	if !result.Synthetic || result.Eligible || result.Cgroup || len(result.Rows) != 1 {
		t.Fatalf("result %+v", result)
	}

	if err = run(ctx, dir, binary, digest, "one", .1, &out); err == nil {
		t.Fatal("replay accepted")
	}
}
