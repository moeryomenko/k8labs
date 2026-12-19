package collectorcli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"
)

func TestOfflineMetric(t *testing.T) {
	p := filepath.Join(t.TempDir(), "wrk.txt")
	if err := os.WriteFile(p, []byte(" 99.000% 2ms\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{Use: "experiment", SilenceErrors: true, SilenceUsage: true}
	Register(cmd)

	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{valueCollector, "metric", "--source", "wrk2-p99-ms", rawFlag, p, "--duration", "30"})

	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), `"Value": 2`) {
		t.Fatalf("%s %v", out.String(), err)
	}

	cmd.SetArgs([]string{valueCollector, "metric", "--source", "wrk2-p99-ms", rawFlag, "relative", "--duration", "30"})

	if err := cmd.Execute(); err == nil {
		t.Fatal("relative path accepted")
	}
}

func TestFIFORejected(t *testing.T) {
	p := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(p, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := read(p, 1024); err == nil {
		t.Fatal("FIFO accepted")
	}
}

func TestOfflineTrace(t *testing.T) {
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace.csv")
	quality := filepath.Join(dir, "quality.json")

	if err := os.WriteFile(trace, []byte("ts_ns,cpu,pid,comm,event,target_pid,target_comm,prio\n10,0,1,foo,sched_wakeup,42,work,120\n30,0,1,foo,sched_switch,42,work,120\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(quality, []byte(`{"Capabilities":{"BPF":true,"PERFMON":true},"Events":{"sched_wakeup":true,"sched_wakeup_new":true,"sched_switch":true,"sched_migrate_task":true},"Loss":0}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := &cobra.Command{Use: "experiment", SilenceErrors: true, SilenceUsage: true}
	Register(cmd)

	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetArgs([]string{valueCollector, "trace", rawFlag, trace, "--quality", quality, "--pids", "42"})

	if err := cmd.Execute(); err != nil || !strings.Contains(out.String(), "20") {
		t.Fatalf("%s %v", out.String(), err)
	}
}
