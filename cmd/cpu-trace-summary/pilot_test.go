package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

func pilotFixture(t *testing.T) (fixtureRoot, bindingData, baseTime, cellID string) {
	t.Helper()
	root := t.TempDir()
	cell := cpulimits.Cells()[0].ID

	base := filepath.Join(root, "cells", "block-001", cell)
	if err := os.MkdirAll(filepath.Join(base, "trace", "raw"), 0o700); err != nil {
		t.Fatal(err)
	}

	status := `{"status":"complete","pod_uid":"pod-uid","started_at":"2026-01-01T00:00:00Z","finished_at":"2026-01-01T00:01:00Z","error":null,"teardown":"complete"}`
	if err := os.WriteFile(filepath.Join(base, "status.json"), []byte(status), 0o600); err != nil {
		t.Fatal(err)
	}

	trace := "protocol,run_id,block_id,cell_id,timestamp,event,pid,next_pid\ncpu-limits-v1,run-1,1," + cell + ",100,sched_wakeup,77,123\ncpu-limits-v1,run-1,1," + cell + ",160,sched_switch,77,123\n"
	if err := os.WriteFile(filepath.Join(base, "trace", "raw", "sched-trace.csv"), []byte(trace), 0o600); err != nil {
		t.Fatal(err)
	}

	bindings := filepath.Join(t.TempDir(), "bindings.json")

	data := `{"cells":[{"run_id":"run-1","block":"block-001","cell_id":"` + cell + `","pod_uid":"pod-uid","pids":[123]}]}`
	if err := os.WriteFile(bindings, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}

	return root, bindings, base, cell
}

func TestPilotBindsRunBlockCellAndUID(t *testing.T) {
	root, bindings, _, cell := pilotFixture(t)
	dest := filepath.Join(t.TempDir(), "out")

	var log bytes.Buffer
	if err := run([]string{"pilot", "--pilot-root", root, "--targets-json", bindings, outputDirFlag, dest}, &log); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(dest, "pilot-trace.json"))
	if err != nil {
		t.Fatal(err)
	}

	var got pilotOutput
	if err = json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}

	if len(got.Rows) != 1 || got.Rows[0].RunID != "run-1" || got.Rows[0].CellID != cell || got.Rows[0].Latency == nil ||
		*got.Rows[0].Latency != 60 ||
		!strings.Contains(got.Qualification, "Unqualified") {
		t.Fatalf("%+v", got)
	}

	if err = run([]string{"pilot", "--pilot-root", root, "--targets-json", bindings, outputDirFlag, dest}, &log); err == nil {
		t.Fatal("overwrote output")
	}
}

func TestPilotRejectsCrossRunAndDuplicateBindings(t *testing.T) {
	root, bindings, base, _ := pilotFixture(t)
	trace := filepath.Join(base, "trace", "raw", "sched-trace.csv")

	raw, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(trace, []byte(strings.ReplaceAll(string(raw), "run-1", "run-2")), 0o600); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(t.TempDir(), "out")

	var out bytes.Buffer
	if err = pilot(root, bindings, dest, &out); err == nil || out.Len() != 0 {
		t.Fatal("cross-run trace accepted")
	}

	if _, err = os.Stat(dest); !os.IsNotExist(err) {
		t.Fatal("partial output published")
	}

	if err = os.WriteFile(bindings, []byte(`{"cells":[],"cells":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = pilot(root, bindings, dest, &out); err == nil {
		t.Fatal("duplicate JSON accepted")
	}
}

func TestPilotRejectsUncleanStatusAndSymlinkTrace(t *testing.T) {
	for _, kind := range []string{statusFailedTeardown, "uid-mismatch", "linked-trace"} {
		t.Run(kind, func(t *testing.T) {
			root, bindings, base, _ := pilotFixture(t)
			statusPath := filepath.Join(base, "status.json")
			tracePath := filepath.Join(base, "trace", "raw", "sched-trace.csv")

			switch kind {
			case statusFailedTeardown, "uid-mismatch":
				raw, err := os.ReadFile(statusPath)
				if err != nil {
					t.Fatal(err)
				}

				s := string(raw)
				if kind == statusFailedTeardown {
					s = strings.Replace(s, `"teardown":"complete"`, `"teardown":"failed"`, 1)
				} else {
					s = strings.Replace(s, `"pod_uid":"pod-uid"`, `"pod_uid":"other"`, 1)
				}

				if err = os.WriteFile(statusPath, []byte(s), 0o600); err != nil {
					t.Fatal(err)
				}
			case "linked-trace":
				if err := os.Remove(tracePath); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(filepath.Join(t.TempDir(), "outside"), tracePath); err != nil {
					t.Fatal(err)
				}
			}

			dest := filepath.Join(t.TempDir(), "out")

			var out bytes.Buffer
			if err := pilot(root, bindings, dest, &out); err == nil || out.Len() != 0 {
				t.Fatal("invalid pilot evidence accepted")
			}
		})
	}
}
