package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflineModesAndNoArgs(t *testing.T) {
	var out bytes.Buffer
	if err := run(nil, &out); err == nil || !strings.Contains(err.Error(), "aggregate or events") ||
		!strings.Contains(err.Error(), inputFlag) {
		t.Fatal("missing guidance")
	}

	dir := t.TempDir()
	p := filepath.Join(dir, "aggregate.txt")

	raw := `{"duration_ms":1000,"wakeups":3,"switches_in":3,"switches_out":2,"waits_measured":2,"waits_without_wakeup":1,"wait_total_us":11,"wait_mean_us":5.5,"wait_max_us":8}`
	if err := os.WriteFile(p, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{aggregateLabel, inputFlag, p}, &out); err != nil ||
		!bytes.Contains(out.Bytes(), []byte("UNQUALIFIED")) {
		t.Fatalf("aggregate %s %v", out.String(), err)
	}

	csv := filepath.Join(dir, "events.csv")
	if err := os.WriteFile(csv, []byte("timestamp,event,cpu,pid,comm,prev_state,next_pid,next_comm,runtime_ns,cgroup_id\n100,sched_wakeup,0,77,waker,,123,worker,,1\n160,sched_switch,0,77,waker,0,123,worker,,1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out.Reset()

	if err := run([]string{eventsLabel, inputFlag, csv, "--pid", "123"}, &out); err != nil ||
		!bytes.Contains(out.Bytes(), []byte("UNQUALIFIED")) {
		t.Fatalf("events %s %v", out.String(), err)
	}

	out.Reset()

	if err := run([]string{eventsLabel, inputFlag, csv}, &out); err == nil || out.Len() != 0 {
		t.Fatal("accepted missing PID")
	}
}
