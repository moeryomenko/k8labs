package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const values = `{"CELL":"cpu-500m-balanced","MIX":"balanced","CPU_ITERATIONS":"20000","POSTGRES_POOL_SIZE":"16","REDIS_POOL_SIZE":"16","TRACE_SAMPLE_RATIO":"0.1","CPU_REQUEST":"250m","CPU_LIMIT":"500m","SIDECAR_CPU_REQUEST":"50m","SIDECAR_CPU_LIMIT":"100m"}`

func TestCommandWritesOnlyValidNewOutput(t *testing.T) {
	template := "../../research/cpu-limits/phase8/manifests/workload-template.yaml"
	out := filepath.Join(t.TempDir(), "cell.yaml")

	var stdout, stderr bytes.Buffer

	args := []string{"--values", "-", "--template", template, "--output", out}
	if status := run(args, strings.NewReader(values), &stdout, &stderr); status != 0 {
		t.Fatalf("status=%d error=%s", status, &stderr)
	}

	data, err := os.ReadFile(out)
	if err != nil || !bytes.Contains(data, []byte("cpu-limit-bench")) {
		t.Fatal("missing output", err)
	}

	if status := run(args, strings.NewReader(values), &stdout, &stderr); status != 1 {
		t.Fatal("existing output overwritten")
	}

	again, err := os.ReadFile(out)
	if err != nil || !bytes.Equal(again, data) {
		t.Fatal("existing output changed")
	}

	bad := filepath.Join(t.TempDir(), "bad.yaml")
	if status := run([]string{"--values", "-", "--template", template, "--output", bad}, strings.NewReader(strings.Replace(values, `"CPU_LIMIT":"500m"`, `"CPU_LIMIT":"10m"`, 1)), &stdout, &stderr); status != 1 {
		t.Fatal("invalid resource policy accepted")
	}

	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Fatal("invalid policy created output")
	}
}

func TestValuesRejectDuplicatesAndTrailingData(t *testing.T) {
	for _, input := range []string{`{"CELL":"x","CELL":"y"}`, `{} {}`, `[]`, `{"CELL":false}`} {
		if _, err := valuesFrom(strings.NewReader(input)); err == nil {
			t.Fatalf("accepted %s", input)
		}
	}
}
