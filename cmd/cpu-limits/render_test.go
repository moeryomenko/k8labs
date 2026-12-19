package main

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
)

func TestRenderCommand(t *testing.T) {
	args := []string{
		"render",
		"--manifest",
		filepath.Join("..", "..", "research", "cpu-limits", "workloads", "manifests.yaml"),
		workloadFlag,
		"hybrid",
		"--policy",
		"burstable-low",
		"--node",
		"worker-a",
		"--run-id",
		"run-17",
		"--fit-cpu",
		"1000m",
		"--low-cpu",
		"250m",
	}

	var out bytes.Buffer
	if err := run(context.Background(), args, &out); err != nil {
		t.Fatal(err)
	}

	if strings.Count(out.String(), "cpu: \"250m\"") != 2 {
		t.Fatal("both containers must receive the limit")
	}

	out.Reset()

	args[len(args)-1] = "invalid"
	if err := run(context.Background(), args, &out); err == nil || out.Len() != 0 {
		t.Fatal("invalid render must fail without output")
	}
}
