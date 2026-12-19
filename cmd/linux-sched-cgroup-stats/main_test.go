package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/cgroupstats"
)

const (
	before = "usage_usec 100\nuser_usec 75\nsystem_usec 25\nnr_periods 10\nnr_throttled 2\nthrottled_usec 40\n"
	after  = "usage_usec 190\nuser_usec 135\nsystem_usec 55\nnr_periods 20\nnr_throttled 5\nthrottled_usec 100\n"
)

func TestSnapshots(t *testing.T) {
	b, err := cgroupstats.Parse(strings.NewReader(before))
	if err != nil {
		t.Fatal(err)
	}

	a, err := cgroupstats.Parse(strings.NewReader(after))
	if err != nil {
		t.Fatal(err)
	}

	d, err := cgroupstats.Delta(b, a)
	if err != nil {
		t.Fatal(err)
	}

	if d["usage_usec"] != uint64(90) || d["nr_periods"] != uint64(10) || d["nr_throttled"] != uint64(3) ||
		d["throttled_usec"] != uint64(60) ||
		d["throttled_period_ratio"] != 0.3 {
		t.Fatalf("%v", d)
	}

	total, err := cgroupstats.Sum(map[string]map[string]uint64{"a": b, "b": a})
	if err != nil || total["nr_periods"] != 30 {
		t.Fatalf("%v %v", total, err)
	}

	if _, err = cgroupstats.Delta(a, b); err == nil {
		t.Fatal("accepted regression")
	}

	if _, err = cgroupstats.Delta(b, b); err == nil {
		t.Fatal("accepted zero periods")
	}

	for _, input := range []string{"usage_usec 1\nnr_periods 1\nthrottled_usec 1\n", before + "nr_periods 10\n", before + "nr_periods bad extra\n", strings.Replace(before, "nr_periods 10", "nr_periods -1", 1)} {
		if _, err = cgroupstats.Parse(strings.NewReader(input)); err == nil {
			t.Fatal("accepted invalid snapshot")
		}
	}

	impossible := map[string]uint64{}
	for k, v := range a {
		impossible[k] = v
	}

	impossible["nr_throttled"] = 100
	if _, err = cgroupstats.Delta(b, impossible); err == nil {
		t.Fatal("accepted impossible ratio")
	}
}

func TestCLI(t *testing.T) {
	dir := t.TempDir()

	b, a := filepath.Join(dir, "before"), filepath.Join(dir, "after")
	if err := os.WriteFile(b, []byte(before), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(a, []byte(after), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--before", b, "--after", a, "--json"}, &out); err != nil {
		t.Fatal(err)
	}

	var got map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil || got["throttled_period_ratio"] != 0.3 {
		t.Fatalf("%s %v", out.String(), err)
	}

	out.Reset()

	if err := run([]string{"--before", b, "--after", a, "--ratio-full"}, &out); err != nil || out.String() != "0.3\n" {
		t.Fatalf("%q %v", out.String(), err)
	}

	fifo := filepath.Join(dir, "fifo")
	if err := unix.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := read(fifo); err == nil {
		t.Fatal("accepted FIFO")
	}
}
