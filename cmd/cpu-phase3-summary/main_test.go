package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestHistoricalParsers(t *testing.T) {
	h, e := parse(histogramLabel, "[0, 1) 3 |@@@| 4\nTotal scheduling events: 4\nAverage latency: 5 us\n")
	if e != nil {
		t.Fatal(e)
	}

	if h["buckets"].(map[string]uint64)["[0-1)"] != 4 {
		t.Fatal(h)
	}

	s, e := parse(fieldSwitches, "Voluntary switches (sleep): 2\nInvoluntary switches: 5\nSwitches in: 8\n")
	if e != nil {
		t.Fatal(e)
	}

	v := s["counters"].(map[string]uint64)
	if v["voluntary"] != 2 || v["involuntary"] != 5 || v["switches_in"] != 8 {
		t.Fatal(v)
	}

	for _, x := range []string{"", "Voluntary switches: bad", "Voluntary switches: 1\nVoluntary switches: 2", "[2,1) 2 |@@|"} {
		kind := fieldSwitches
		if x != "" && x[0] == '[' {
			kind = histogramLabel
		}

		if _, e := parse(kind, x); e == nil {
			t.Fatalf("accepted %q", x)
		}
	}
}

func TestReadOnlyInputs(t *testing.T) {
	d := t.TempDir()

	p := filepath.Join(d, "data")
	if err := os.WriteFile(p, []byte("Switches in: 8\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--kind", fieldSwitches, "--input", p}, &out); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(p, filepath.Join(d, "link")); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{"--kind", fieldSwitches, "--input", filepath.Join(d, "link")}, &out); err == nil {
		t.Fatal("accepted symlink")
	}
}
