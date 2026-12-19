package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/phase2run"
)

func TestReplayPublishesOnlyValidFixture(t *testing.T) {
	root := "../../research/cpu-limits/phase2/workloads"

	items, err := plan(root, []string{"cpu-bound-guaranteed"})
	if err != nil {
		t.Fatal(err)
	}

	w := items[0]
	id := phase2run.Identity{RunID: "run", PodUID: "uid", PodName: w.Name, Node: "worker", Container: w.Container}
	exitCode := 0

	f := replayFixture{
		Qualification: "fixture-only",
		Request: phase2run.Request{
			ExperimentID: "exp",
			WorkloadName: w.Name,
			WorkloadType: w.Type,
			QoS:          w.QoS,
			Identity:     id,
		},
		Completion: phase2run.Completion{ExitCode: &exitCode},
	}
	for i := 1; i <= 2; i++ {
		f.Snapshots = append(
			f.Snapshots,
			phase2run.Snapshot{
				Identity:  id,
				Timestamp: fmt.Sprintf("2026-01-01T00:00:0%dZ", i),
				CPUStat:   fmt.Sprintf("usage_usec %d\nnr_periods %d\nnr_throttled %d\nthrottled_usec %d\n", i, i, i, i),
				CPUMax:    "max 100000",
				CPUWeight: "100",
				NodeCPU: map[string]int64{
					"user":    int64(i),
					"nice":    int64(i),
					"system":  int64(i),
					"idle":    int64(i),
					"iowait":  int64(i),
					"irq":     int64(i),
					"softirq": int64(i),
					"steal":   int64(i),
				},
			},
		)
	}

	dir := t.TempDir()
	path := filepath.Join(dir, "fixture.json")
	write := func() {
		raw, err := json.Marshal(f)
		if err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write()

	dest := filepath.Join(dir, "result")
	args := []string{manifestDirFlag, root, "--workload", w.Name, "--fixture", path, "--output-dir", dest}

	var out bytes.Buffer
	if err := replay(args, &out); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dest, "evidence.json"))
	if err != nil {
		t.Fatal(err)
	}

	var result phase2run.Evidence
	if err = json.Unmarshal(raw, &result); err != nil || result.Qualification != "UNQUALIFIED" ||
		len(result.Samples) != 2 {
		t.Fatalf("evidence: %+v %v", result, err)
	}

	var retryOut bytes.Buffer
	if err := retry([]string{manifestDirFlag, root, evidenceFlag, filepath.Join(dest, "evidence.json"), "--min-samples", "3"}, &retryOut); err != nil ||
		!bytes.Contains(retryOut.Bytes(), []byte("insufficient samples")) {
		t.Fatalf("retry ingestion: %v %s", err, retryOut.String())
	}

	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "go", "run", "../cpu-phase2-report", "--evidence-dir", dest)

	cmd.Env = append(os.Environ(), "GOMAXPROCS=2")
	if output, err := cmd.CombinedOutput(); err != nil || !bytes.Contains(output, []byte("UNQUALIFIED")) {
		t.Fatalf("report ingestion: %v %s", err, output)
	}

	base, err := json.Marshal(f)
	if err != nil {
		t.Fatal(err)
	}

	for _, kind := range []string{"missing-completion", "null-exit", "missing-exit", "null-counter", "missing-counter"} {
		var doc map[string]any
		if err := json.Unmarshal(base, &doc); err != nil {
			t.Fatal(err)
		}

		switch kind {
		case "missing-completion":
			delete(doc, "completion")
		case "null-exit":
			doc["completion"].(map[string]any)["exit_code"] = nil
		case "missing-exit":
			delete(doc["completion"].(map[string]any), "exit_code")
		case "null-counter":
			doc["snapshots"].([]any)[0].(map[string]any)["node_cpu"].(map[string]any)["user"] = nil
		case "missing-counter":
			delete(doc["snapshots"].([]any)[0].(map[string]any)["node_cpu"].(map[string]any), "user")
		}

		mutated, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(path, mutated, 0o600); err != nil {
			t.Fatal(err)
		}

		badPath := filepath.Join(dir, kind)

		badArgs := append([]string(nil), args...)

		badArgs[len(badArgs)-1] = badPath
		if err = replay(badArgs, &out); err == nil {
			t.Fatalf("accepted %s", kind)
		}

		if _, err = os.Stat(badPath); !os.IsNotExist(err) {
			t.Fatalf("published %s", kind)
		}
	}

	write()

	if err = replay(args, &out); err == nil {
		t.Fatal("overwrote output")
	}

	f.Snapshots[1].Identity.PodUID = "replacement"

	write()

	bad := filepath.Join(dir, "bad")

	args[len(args)-1] = bad
	if err = replay(args, &out); err == nil {
		t.Fatal("accepted replacement")
	}

	if _, err = os.Stat(bad); !os.IsNotExist(err) {
		t.Fatal("published failed evidence")
	}
}
