package main

import (
	"context"
	"testing"
)

func TestRejectInvalidBeforeInClusterAccess(t *testing.T) {
	for _, args := range [][]string{{}, {"--cgroup-root", "/tmp", "--namespace", "cpu-limits", "--node", "node", "--run-id", "run", "--inventory", "/tmp/i", "--listen", "0.0.0.0:9100"}} {
		if err := run(context.Background(), args); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}
