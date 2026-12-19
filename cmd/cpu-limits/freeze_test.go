package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/freeze"
)

func makePilot(t *testing.T, root string) {
	t.Helper()

	dir := filepath.Join(root, "pilot")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	var blocks, groups strings.Builder
	blocks.WriteString("run_id,block_id,cell_id,workload,policy,status,phase,synthetic\n")
	groups.WriteString("run_id,block_id,cell_id,window,level,key,value\n")

	for i, w := range []string{"cpu-bound", "io-bound", "memory-bound", "hybrid"} {
		id := fmt.Sprintf("c%d", i)
		fmt.Fprintf(&blocks, "r,b,%s,%s,burstable-low,complete,pilot,false\n", id, w)

		for _, v := range []struct{ window, key, value string }{{"measurement_delta", "cpu.stat.nr_periods", "20"}, {"measurement_delta", "cpu.stat.nr_throttled", "5"}, {"end", "cpu.max.quota", "25000"}, {"end", "cpu.max.period", "100000"}} {
			fmt.Fprintf(&groups, "r,b,%s,%s,container_leaf,%s,%s\n", id, v.window, v.key, v.value)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, blocksCsvFile), []byte(blocks.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, cgroupsCSVFile), []byte(groups.String()), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFreezeProducesEvidenceAndNeverOverwrites(t *testing.T) {
	root := t.TempDir()
	makePilot(t, root)

	var out bytes.Buffer
	if err := run(context.Background(), []string{freezeLabel, dataRootFlag, root}, &out); err != nil {
		t.Fatal(err)
	}

	var p freeze.CPUPolicies
	if err := json.Unmarshal(out.Bytes(), &p); err != nil {
		t.Fatal(err)
	}

	if p.Status != statusPASS || len(p.Policies) != 4 {
		t.Fatalf("policy=%+v", p)
	}

	rendered := map[string]freeze.CPUValues{}
	for _, v := range p.Policies {
		rendered[v.Workload] = freeze.CPUValues{FitMillicores: v.FitMillicores, LowMillicores: v.LowMillicores}
	}

	if err := freeze.ValidateCPUPolicies(p, rendered); err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(filepath.Join(root, "policies.json"))
	if err != nil {
		t.Fatal(err)
	}

	if err = run(context.Background(), []string{freezeLabel, dataRootFlag, root}, io.Discard); err == nil {
		t.Fatal("overwrote prior freeze")
	}

	after, err := os.ReadFile(filepath.Join(root, "policies.json"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("prior freeze changed")
	}
}

func TestFreezeFailsClosedOnMissingAndSyntheticInputs(t *testing.T) {
	for _, tc := range []string{"missing", modeSynthetic, symlinkLabel} {
		t.Run(tc, func(t *testing.T) {
			root := t.TempDir()
			if tc != "missing" {
				makePilot(t, root)
			}

			if tc == modeSynthetic {
				p := filepath.Join(root, "pilot", blocksCsvFile)

				b, err := os.ReadFile(p)
				if err != nil {
					t.Fatal(err)
				}

				if err = os.WriteFile(p, []byte(strings.Replace(string(b), "pilot,false", "pilot,true", 1)), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			if tc == symlinkLabel {
				p := filepath.Join(root, "pilot", cgroupsCSVFile)
				if err := os.Remove(p); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(filepath.Join(root, "pilot", blocksCsvFile), p); err != nil {
					t.Fatal(err)
				}
			}

			var out bytes.Buffer
			if err := run(context.Background(), []string{freezeLabel, dataRootFlag, root}, &out); err == nil {
				t.Fatal("invalid pilot accepted")
			}

			var v struct {
				Status string `json:"status"`
			}
			if err := json.Unmarshal(out.Bytes(), &v); err != nil || v.Status != statusFAIL {
				t.Fatalf("out=%q err=%v", out.String(), err)
			}
		})
	}
}
