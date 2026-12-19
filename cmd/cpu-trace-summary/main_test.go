package main

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestCommandWritesSelectedTraceAndSummary(t *testing.T) {
	dir := t.TempDir()
	input := filepath.Join(dir, "trace.csv")

	raw := "timestamp,event,pid,next_pid\n100,sched_wakeup,77,123\n160,sched_switch,77,123\n200,sched_wakeup,77,999\n"
	if err := os.WriteFile(input, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}

	outdir := filepath.Join(dir, "result")

	var log bytes.Buffer

	args := []string{"--trace-csv", input, "--target-pid", "123", outputDirFlag, outdir}
	if err := run(args, &log); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(outdir, "trace-summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	var got output

	if err = json.Unmarshal(data, &got); err != nil || len(got.Delays) != 1 || got.Delays[0].Delay != 60 ||
		got.Qualification == "" {
		t.Fatalf("%s %v", data, err)
	}

	f, err := os.Open(filepath.Join(outdir, "filtered-trace.csv.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := f.Close(); err != nil {
			t.Error(err)
		}
	}()

	gz, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}

	defer func() {
		if err := gz.Close(); err != nil {
			t.Error(err)
		}
	}()

	rows, err := csv.NewReader(gz).ReadAll()
	if err != nil || len(rows) != 3 {
		t.Fatalf("%v %v", rows, err)
	}

	if err = run(args, io.Discard); err == nil {
		t.Fatal("overwrote output")
	}
}

func TestCommandRejectsMalformedWithoutOutput(t *testing.T) {
	dir := t.TempDir()

	input := filepath.Join(dir, "bad.csv")
	if err := os.WriteFile(input, []byte("event,ts_ns,pid\nsched_switch,bad,1\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "result")
	if err := run([]string{"--trace-csv", input, "--target-pid", "123", outputDirFlag, out}, io.Discard); err == nil {
		t.Fatal("bad input accepted")
	}

	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("partial output published")
	}
}
