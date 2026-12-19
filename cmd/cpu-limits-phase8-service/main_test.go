package main

import (
	"context"
	"strings"
	"testing"
)

func TestInvalidConfigFailsBeforeDependencyConnection(t *testing.T) {
	t.Setenv("WORKLOAD_MIX", "unknown")
	t.Setenv("REDIS_URL", "not a URL")

	if err := run(context.Background()); err == nil || !strings.Contains(err.Error(), "service configuration") {
		t.Fatalf("unexpected error: %v", err)
	}
}
