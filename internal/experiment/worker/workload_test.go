package worker

import (
	"math"
	"reflect"
	"testing"
)

func TestWorkloadCommands(t *testing.T) {
	base := Workload{
		Binary:       tmpCpuPath,
		Output:       valueTmpOut,
		LoadBarrier:  valueTmpLoad,
		ProbeBarrier: "/tmp/probe",
		Threads:      2,
		Duration:     8,
		Warmup:       2,
		CPUs:         2,
	}
	base.Kind = fieldCpu

	got, err := base.Command()
	if err != nil {
		t.Fatal(err)
	}

	want := []string{
		tmpCpuPath,
		valueThreads,
		"2",
		durationFlag,
		"10.5",
		waitFileFlag,
		valueTmpLoad,
		"--output",
		valueTmpOut,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}

	base.Kind = modePeriodic
	base.PeriodUS = 2000

	base.BurnUS = 200
	if _, err = base.Command(); err != nil {
		t.Fatal(err)
	}

	base.Kind = workloadPingpong

	got, err = base.Command()
	if err != nil || !containsPair(got, "--pin", "1") {
		t.Fatalf("%v %v", got, err)
	}

	base.Duration = math.NaN()
	if _, err = base.Command(); err == nil {
		t.Fatal("NaN duration accepted")
	}
}

func containsPair(args []string, k, v string) bool {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == k && args[i+1] == v {
			return true
		}
	}

	return false
}

func TestCollectWorkloadObservations(t *testing.T) {
	row := map[string]any{"elapsed_s": 2.0}

	got, err := Collect(row, fieldCpu, []byte(`{"iterations":100,"threads":2}`))
	if err != nil || got["iterations_per_s"] != 50.0 || got["cpu_threads"] != int64(2) {
		t.Fatalf("%v %v", got, err)
	}

	got, err = Collect(
		row,
		modePeriodic,
		[]byte(`{"samples":9,"missed_periods":1,"thread_cv":0.25,"thread_iters":[1,2],"p99_us":100}`),
	)
	if err != nil || got["missed_period_rate_pct"] != 10.0 {
		t.Fatalf("%v %v", got, err)
	}

	got, err = Collect(row, workloadPingpong, []byte(`{"round_trips_per_s":6250,"pinned":1,"failed":0}`))
	if err != nil || got["round_trips_per_s"] != 6250.0 {
		t.Fatalf("%v %v", got, err)
	}

	got, err = Collect(row, workloadChurn, []byte(`{"tasks_per_s":200,"completion_p99_us":10}`))
	if err != nil || got["tasks_per_s"] != 200.0 {
		t.Fatalf("%v %v", got, err)
	}

	for _, bad := range []string{`{"iterations":-1}`, `{"iterations":1.5}`, `{"iterations":1} garbage`, `null`} {
		if _, err = Collect(row, fieldCpu, []byte(bad)); err == nil {
			t.Fatalf("accepted %s", bad)
		}
	}

	if _, ok := row["iterations"]; ok {
		t.Fatal("input row mutated")
	}
}
