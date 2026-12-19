package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

const good = "workload,cpu_limit,throttled_period_ratio,healthy\nhttp,750m,0.14,true\nffmpeg,2,0.12,true\npostgres,1500m,0.18,yes\nstress-ng,1,0.25,1\nmixed-http-ffmpeg,1750m,0.11,true\n"

func TestFreeze(t *testing.T) {
	r, err := build([]byte(good))
	if err != nil {
		t.Fatal(err)
	}

	q := r["quotas"].([]map[string]any)
	if len(q) != 5 || q[0]["workload"] != "http" || q[0]["cpu_limit"] != "750m" {
		t.Fatal(q)
	}

	for _, bad := range []string{strings.Replace(good, "0.14", "0.04", 1), strings.Replace(good, "0.14", "0.98", 1), strings.Replace(good, "0.18,yes", "0.18,false", 1), good + "http,1,0.2,true\n", strings.Replace(good, "mixed-http-ffmpeg,1750m,0.11,true\n", "", 1), strings.Replace(good, "0.14", "NaN", 1)} {
		if _, err := build([]byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}

	if _, err := build([]byte(strings.Replace(good, "0.25", "0.98", 1))); err != nil {
		t.Fatal(err)
	}
}

func TestCLI(t *testing.T) {
	dir := t.TempDir()

	in, out := filepath.Join(dir, "cal.csv"), filepath.Join(dir, "sub", "out.json")
	if err := os.WriteFile(in, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := run([]string{"--calibrations", in, "--output", out, "--json"}, &buf); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}

	var record map[string]any
	if err = json.Unmarshal(raw, &record); err != nil || record["kind"] != "frozen-cpu-quotas" ||
		!strings.Contains(buf.String(), "manifest sha256:") {
		t.Fatalf("%s %v", raw, err)
	}
}

func TestPublicationProtectsInputAndSymlinks(t *testing.T) {
	dir := t.TempDir()
	in := filepath.Join(dir, "input")
	out := filepath.Join(dir, "out")

	if err := os.WriteFile(in, []byte(good), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := evidencefile.Publish(in, []byte("bad"), in); err == nil {
		t.Fatal("accepted input as output")
	}

	link := filepath.Join(dir, "link")
	if err := os.Symlink(in, link); err != nil {
		t.Fatal(err)
	}

	if err := evidencefile.Publish(link, []byte("bad"), in); err == nil {
		t.Fatal("accepted symlink")
	}

	hard := filepath.Join(dir, "hard")
	if err := os.Link(in, hard); err != nil {
		t.Fatal(err)
	}

	if err := evidencefile.Publish(hard, []byte("bad"), in); err == nil {
		t.Fatal("accepted input hardlink")
	}

	if err := os.WriteFile(out, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := evidencefile.Publish(out, []byte("new"), in); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(out)
	if err != nil || string(got) != "new" {
		t.Fatalf("%q %v", got, err)
	}

	got, err = os.ReadFile(in)
	if err != nil || string(got) != good {
		t.Fatalf("input changed %v", err)
	}
}
