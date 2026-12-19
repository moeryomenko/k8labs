package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestEnvironmentGate(t *testing.T) {
	var e environment

	e.Node = "node"
	e.Kernel = "kernel"
	e.Boot = "boot"
	e.KernelMode.SMP = true
	e.KernelMode.Online = []int{0, 1}
	e.KernelMode.Max = 2
	e.Cgroup.Version = 2
	e.Cgroup.CPU = true
	e.Cgroup.Max = true
	e.Cgroup.Stat = true
	e.BPF.BTF = true
	e.BPF.Trace = true
	e.BPF.Bpftrace = "v1"
	e.BPF.Bpftool = "v1"
	e.BPF.Runqlat = true
	e.BPF.Runqlen = true

	e.BPF.Events = []string{"sched_switch", "sched_wakeup", "sched_stat_runtime"}
	if got := envGate(e); !got.Passed || got.ProvenanceVerified {
		t.Fatal(got)
	}

	e.KernelMode.Online = []int{0, 0}
	if envGate(e).Passed {
		t.Fatal("duplicate cpu accepted")
	}

	e.KernelMode.Online = []int{0, 1}

	e.BPF.Events = nil
	if envGate(e).Passed {
		t.Fatal("missing tracepoints accepted")
	}
}

func TestCgroupPropagation(t *testing.T) {
	req, lim := "500m", "1"
	weight, quota, period, usage, periods, throttled := uint64(
		20,
	), uint64(
		100000,
	), uint64(
		100000,
	), uint64(
		100,
	), uint64(
		8,
	), uint64(
		2,
	)

	g := group{
		Pod:       "pod",
		Namespace: "ns",
		Container: "c",
		ID:        "id",
		Path:      "/sys/fs/cgroup/kubepods.slice/a",
		Request:   &req,
		Limit:     &lim,
		Weight:    &weight,
		Quota:     &quota,
		Period:    &period,
		Usage:     &usage,
		Periods:   &periods,
		Throttled: &throttled,
	}
	if got := groupGate([]group{g}); !got.Passed {
		t.Fatal(got)
	}

	quota = 50000

	if groupGate([]group{g}).Passed {
		t.Fatal("quota mismatch accepted")
	}

	quota = 100000

	if groupGate([]group{g, g}).Passed {
		t.Fatal("duplicate accepted")
	}

	other := g
	other.Container = "other"

	other.ID = "other-id"
	if groupGate([]group{g, other}).Passed {
		t.Fatal("duplicate path accepted")
	}

	other.Path = "/sys/fs/cgroup/kubepods.slice/b"

	other.ID = g.ID
	if groupGate([]group{g, other}).Passed {
		t.Fatal("duplicate container ID accepted")
	}

	req = "2"

	if groupGate([]group{g}).Passed {
		t.Fatal("request exceeds limit")
	}

	req = "999999999999999999999999999999999999999999999"

	if groupGate([]group{g}).Passed {
		t.Fatal("overflow quantity accepted")
	}

	req = "500m"
	period = 999

	if groupGate([]group{g}).Passed {
		t.Fatal("short period accepted")
	}

	period = 100000

	g.Path = "/sys/fs/cgroup/../else"
	if groupGate([]group{g}).Passed {
		t.Fatal("path traversal accepted")
	}
}

func TestCLIRejectsUnqualifiedAndMalformed(t *testing.T) {
	if err := run(nil, &bytes.Buffer{}); err == nil {
		t.Fatal("live accepted")
	}

	d := t.TempDir()

	p := filepath.Join(d, "e.json")
	if err := os.WriteFile(p, []byte(`{"node_name":"x","node_name":"y"}`), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := run([]string{"--kind", "environment", "--input", p}, &bytes.Buffer{}); err == nil {
		t.Fatal("duplicate JSON accepted")
	}

	raw, _ := json.Marshal([]group{})
	if err := os.WriteFile(p, raw, 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{"--kind", "cgroups", "--input", p}, &out); err == nil {
		t.Fatal("empty inventory accepted")
	}

	if !json.Valid(out.Bytes()) {
		t.Fatal("no failed result")
	}
}
