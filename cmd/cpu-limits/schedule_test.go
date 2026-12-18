package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestSchedulePreservesPositionsUnderFilters(t *testing.T) {
	var all, filtered bytes.Buffer
	if err := run(context.Background(), []string{"schedule", "--blocks", "2", "--seed", "20261024"}, &all); err != nil {
		t.Fatal(err)
	}
	if err := run(context.Background(), []string{"schedule", "--blocks", "2", "--seed", "20261024", "--workload", "cpu-bound", "--condition", "solo"}, &filtered); err != nil {
		t.Fatal(err)
	}
	allLines := strings.Split(strings.TrimSpace(all.String()), "\n")
	if len(allLines) != 72 {
		t.Fatalf("got %d rows", len(allLines))
	}
	full := map[string]bool{}
	for _, line := range allLines {
		full[line] = true
	}
	lines := strings.Split(strings.TrimSpace(filtered.String()), "\n")
	if len(lines) != 8 {
		t.Fatalf("got %d filtered rows", len(lines))
	}
	for _, line := range lines {
		if !full[line] || !strings.Contains(line, "solo-cpu-bound-") {
			t.Fatalf("bad filtered row %s", line)
		}
	}
}
func TestScheduleRejectsInvalidWithoutOutput(t *testing.T) {
	for _, args := range [][]string{{"schedule", "--blocks", "0"}, {"schedule", "--workload", "bad"}, {"schedule", "--condition", "bad"}} {
		var out bytes.Buffer
		if err := run(context.Background(), args, &out); err == nil || out.Len() != 0 {
			t.Fatal("invalid schedule accepted")
		}
	}
}
