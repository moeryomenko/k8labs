package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	analysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
)

func TestMappingCommand(t *testing.T) {
	dir := t.TempDir()
	b := filepath.Join(dir, blocksCsvFile)
	c := filepath.Join(dir, cgroupsCSVFile)
	dst := filepath.Join(dir, "mapping.json")
	blocks := "protocol,run_id,block_id,cell_id,phase,status,workload,policy,condition\ncpu-limits-v1,r,b,solo-cpu-bound-fit,pilot,complete,cpu-bound,fit,solo\n"

	groups := "protocol,run_id,block_id,cell_id,level,window,key,value\ncpu-limits-v1,r,b,solo-cpu-bound-fit,container_leaf,end,cpu.weight,100\n"
	for path, body := range map[string]string{b: blocks, c: groups} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	args := []string{blocksFlag, b, "--cgroups", c, "--phase", "pilot", outputFlag, dst}

	var out bytes.Buffer
	if err := mappingCommand(args, &out); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}

	var rows []analysis.CgroupMapping
	if err = json.Unmarshal(raw, &rows); err != nil || len(rows) != 1 || rows[0].ContainerWeight != "100" {
		t.Fatalf("mapping: %s %v", raw, err)
	}

	if err := mappingCommand(args, &out); err == nil {
		t.Fatal("overwrote output")
	}

	after, err := os.ReadFile(dst)
	if err != nil || !bytes.Equal(raw, after) {
		t.Fatal("existing output changed")
	}
}
