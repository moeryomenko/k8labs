package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const histdata = "Tracing\n usecs : count distribution\n 0 -> 1 : 364 |***|\n 2 -> 3 : 268 |**|\n"

func TestHistogramAndSVG(t *testing.T) {
	b, err := histogram(histdata)
	if err != nil || len(b) != 2 || b[0].name != "0 -> 1" || b[0].count != 364 {
		t.Fatal(b, err)
	}

	a, err := svg("t<&>", "subtitle", "v", []string{"a"}, map[string][]float64{"arm": {1}})
	if err != nil {
		t.Fatal(err)
	}

	c, err := svg("t<&>", "subtitle", "v", []string{"a"}, map[string][]float64{"arm": {1}})
	if err != nil || !bytes.Equal(a, c) || !strings.Contains(string(a), "&lt;&amp;&gt;") {
		t.Fatal(string(a), err)
	}
}

func TestPlots(t *testing.T) {
	dir := t.TempDir()

	root := filepath.Join(dir, "data")
	if err := os.MkdirAll(root, 0o700); err != nil {
		t.Fatal(err)
	}

	csv := "block_id,scheduler,workload,metric,value,direction\n1,eevdf,postgres,tps,101,higher-is-better\n1,scx_lavd,postgres,tps,121,higher-is-better\n2,eevdf,postgres,tps,102,higher-is-better\n2,scx_lavd,postgres,tps,122,higher-is-better\n3,eevdf,postgres,tps,1,higher-is-better\n"
	if err := os.WriteFile(filepath.Join(root, "blocks.csv"), []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}

	block := filepath.Join(root, "postgres", "block-01")
	for _, arm := range []string{"eevdf", "scx_lavd"} {
		p := filepath.Join(block, "observer-"+arm)
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(filepath.Join(p, "runqlat.txt"), []byte(histdata), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(block, "runqlat.txt"), []byte(histdata), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--data-root", root, "--output-dir", dir}, &out); err != nil {
		t.Fatal(err)
	}

	primary, err := os.ReadFile(filepath.Join(dir, "plots", "primary-postgres-tps.svg"))
	if err != nil {
		t.Fatal(err)
	}

	for _, v := range []string{"block 1", "block 2", "eevdf", "scx_lavd"} {
		if !strings.Contains(string(primary), v) {
			t.Fatal(v)
		}
	}

	if strings.Contains(string(primary), "block 3") {
		t.Fatal("incomplete block plotted")
	}

	queue, err := os.ReadFile(filepath.Join(dir, "plots", "runqlat-postgres-block-01.svg"))
	if err != nil || !strings.Contains(string(queue), "scx_lavd") || strings.Contains(string(queue), "arm not recorded") {
		t.Fatal(string(queue), err)
	}
}

func TestBadInput(t *testing.T) {
	if _, err := readRows([]byte("block_id,scheduler,workload,metric,value\n")); err == nil {
		t.Fatal("accepted empty table")
	}

	if _, err := readRows([]byte("block_id,scheduler,workload,metric,value\n1,x,../evil,m,1\n")); err == nil {
		t.Fatal("accepted path traversal")
	}
}

func TestLegacyRunQueueFallback(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "postgres", "block-01")

	out := t.TempDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(dir, "runqlat.txt"), []byte(histdata), 0o600); err != nil {
		t.Fatal(err)
	}

	paths, err := runq(root, out)
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}

	data, err := os.ReadFile(paths[0])
	if err != nil || !strings.Contains(string(data), "arm not recorded") {
		t.Fatal(string(data), err)
	}
}
