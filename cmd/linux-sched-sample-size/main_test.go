package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const pilot = "block_id,scheduler,workload,metric,value,direction\nb1,eevdf,http,throughput_rps,100,higher-is-better\nb2,eevdf,http,throughput_rps,101,higher-is-better\nb3,eevdf,http,throughput_rps,99,higher-is-better\nb1,scx_bpfland,http,throughput_rps,103,higher-is-better\nb2,scx_bpfland,http,throughput_rps,104,higher-is-better\nb3,scx_bpfland,http,throughput_rps,102,higher-is-better\nb1,scx_lavd,http,throughput_rps,101,higher-is-better\nb2,scx_lavd,http,throughput_rps,102.5,higher-is-better\nb3,scx_lavd,http,throughput_rps,100.5,higher-is-better\n"

func TestHistoricalPilot(t *testing.T) {
	r, err := build([]byte(pilot))
	if err != nil {
		t.Fatal(err)
	}

	s := r["scenarios"].([]scenario)[0]
	if s.Raw != 3 || s.Floored != 5 || *s.Count != 6 || *s.Upper != 6 || len(s.Contrasts) != 2 ||
		s.Contrasts[0].SD != .000291 ||
		s.Contrasts[0].Upper != .001465 ||
		s.Contrasts[1].SD != .002856 ||
		s.Contrasts[1].Upper != .014367 ||
		s.Contrasts[1].RequiredUpper != 5 {
		t.Fatalf("%+v", s)
	}

	d, err := build([]byte(strings.ReplaceAll(pilot, "http", "mixed-http-ffmpeg")))
	if err != nil || d["scenarios"].([]scenario)[0].Count != nil {
		t.Fatal(d, err)
	}
}

func TestRejectInvalidPilot(t *testing.T) {
	for _, bad := range []string{pilot + "b1,eevdf,http,throughput_rps,100,higher-is-better\n", strings.Replace(pilot, "b1,eevdf,http,throughput_rps,100,higher-is-better\n", "", 1), strings.Replace(pilot, ",100,", ",NaN,", 1)} {
		if _, err := build([]byte(bad)); err == nil {
			t.Fatal("accepted invalid pilot")
		}
	}
}

func TestCLI(t *testing.T) {
	d := t.TempDir()

	in, out := filepath.Join(d, "pilot"), filepath.Join(d, "out")
	if err := os.WriteFile(in, []byte(pilot), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := run([]string{"--pilot-blocks", in, "--output", out}, &buf); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(out); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{"--pilot-blocks", in, "--output", in}, &buf); err == nil {
		t.Fatal("overwrote input")
	}
}
