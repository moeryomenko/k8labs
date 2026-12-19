package worker

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

type fakeBackend struct {
	events     []string
	failSecond bool
}
type fakeProcess struct {
	parent *fakeBackend
	id     string
}

func (f *fakeBackend) Allows(string) bool { return true }

func (f *fakeBackend) Start(_ context.Context, group, _ string, _ []string) (Process, error) {
	f.events = append(f.events, "start-"+group)
	if f.failSecond && len(f.events) == 2 {
		return nil, errors.New("injected start failure")
	}

	return &fakeProcess{f, group}, nil
}

func (f *fakeBackend) Release(_ context.Context, path string) error {
	f.events = append(f.events, "release-"+path)
	return nil
}

func (p *fakeProcess) Wait(context.Context) ([]byte, error) {
	p.parent.events = append(p.parent.events, "wait-"+p.id)
	return []byte(`{"iterations":100,"threads":1}`), nil
}

func (p *fakeProcess) Stop(context.Context) error {
	p.parent.events = append(p.parent.events, "stop-"+p.id)
	return nil
}

func workload() Workload {
	return Workload{
		Kind:         fieldCpu,
		Binary:       tmpCpuPath,
		Output:       valueTmpOut,
		LoadBarrier:  valueTmpLoad,
		ProbeBarrier: "/tmp/probe",
		Threads:      1,
		Duration:     2,
		CPUs:         2,
	}
}

func TestBatchLifecycle(t *testing.T) {
	cell, env := fixture(t)
	backend := &fakeBackend{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	second := workload()
	second.Output = tmpOut2Path

	rows, err := (Batch{Cell: cell, Backend: backend, Workloads: []Workload{workload(), second}}).Run(ctx)
	if err != nil || len(rows) != 2 || rows[0]["iterations_per_s"] != 50.0 || !env.fenced {
		t.Fatalf("rows=%v err=%v", rows, err)
	}

	want := []string{
		startOwnedLabel,
		startOwnedLabel,
		"release-/tmp/load",
		"release-/tmp/probe",
		"wait-owned",
		"wait-owned",
		valueStopOwned,
		valueStopOwned,
	}
	if !reflect.DeepEqual(backend.events, want) {
		t.Fatalf("events %v", backend.events)
	}
}

func TestBatchStartFailureStopsAndRestores(t *testing.T) {
	cell, env := fixture(t)
	backend := &fakeBackend{failSecond: true}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	second := workload()
	second.Output = tmpOut2Path

	_, err := (Batch{Cell: cell, Backend: backend, Workloads: []Workload{workload(), second}}).Run(ctx)
	if err == nil || !env.fenced ||
		!reflect.DeepEqual(backend.events, []string{startOwnedLabel, startOwnedLabel, valueStopOwned}) {
		t.Fatalf("events %v err %v", backend.events, err)
	}
}

type fakeCounters struct {
	calls int
	reset bool
}

func (f *fakeCounters) ReadCounters(_ context.Context, group string) (tuning.CPUStat, error) {
	if group != statusOwned {
		return nil, errors.New("wrong group")
	}

	f.calls++

	n := uint64(10)
	if f.calls == 2 && !f.reset {
		n = 16
	}

	if f.calls == 2 && f.reset {
		n = 1
	}

	return tuning.CPUStat{"usage_usec": n, "user_usec": n, "system_usec": n}, nil
}

func TestMeasuredBatchReadsCountersAndRejectsReset(t *testing.T) {
	for _, reset := range []bool{false, true} {
		t.Run(fmt.Sprint(reset), func(t *testing.T) {
			cell, env := fixture(t)
			backend := &fakeBackend{}
			w := workload()
			w.Duration = .01

			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()

			report, err := (Batch{Cell: cell, Backend: backend, Workloads: []Workload{w}}).RunMeasured(
				ctx,
				&fakeCounters{reset: reset},
			)
			if reset {
				if err == nil || !env.fenced {
					t.Fatal("counter reset did not fail and restore")
				}

				return
			}

			if err != nil || report.Counters["usage_usec"] != 6 || report.Elapsed <= 0 || len(report.Rows) != 1 {
				t.Fatalf("report %+v: %v", report, err)
			}
		})
	}
}

func TestBatchOwnsAndRestoresMultipleFlatGroups(t *testing.T) {
	cell, env := fixture(t)
	cell.Groups = []string{statusOwned, secondLabel}
	env.values[tuning.Resource{Kind: tuning.Cgroup, Name: secondLabel}] = json.RawMessage(`"absent"`)
	first, second := workload(), workload()
	second.Output = tmpOut2Path
	second.Group = secondLabel
	backend := &fakeBackend{}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	rows, err := (Batch{Cell: cell, Backend: backend, Workloads: []Workload{first, second}}).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if len(rows) != 2 || rows[0]["group"] != statusOwned || rows[1]["group"] != secondLabel ||
		string(env.values[tuning.Resource{Kind: tuning.Cgroup, Name: secondLabel}]) != `"absent"` {
		t.Fatalf("rows=%v state=%v", rows, env.values)
	}

	if !reflect.DeepEqual(backend.events[:2], []string{startOwnedLabel, "start-second"}) {
		t.Fatalf("events %v", backend.events)
	}
}

type multiCounters struct{ calls map[string]int }

func (m *multiCounters) ReadCounters(_ context.Context, group string) (tuning.CPUStat, error) {
	m.calls[group]++
	v := uint64(m.calls[group] * 10)

	return tuning.CPUStat{"usage_usec": v, "user_usec": v, "system_usec": v}, nil
}

func TestMeasuredMultiGroupCounters(t *testing.T) {
	cell, env := fixture(t)
	cell.Groups = []string{statusOwned, secondLabel}
	env.values[tuning.Resource{Kind: tuning.Cgroup, Name: secondLabel}] = json.RawMessage(`"absent"`)
	first, second := workload(), workload()
	first.Duration = .01
	second.Duration = .01
	second.Output = tmpOut2Path
	second.Group = secondLabel
	counters := &multiCounters{calls: map[string]int{}}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	report, err := (Batch{Cell: cell, Backend: &fakeBackend{}, Workloads: []Workload{first, second}}).RunMeasured(
		ctx,
		counters,
	)
	if err != nil {
		t.Fatal(err)
	}

	if report.GroupCounters[statusOwned]["usage_usec"] != 10 || report.GroupCounters[secondLabel]["usage_usec"] != 10 ||
		counters.calls[statusOwned] != 2 ||
		counters.calls[secondLabel] != 2 {
		t.Fatalf("report=%v calls=%v", report, counters.calls)
	}
}
