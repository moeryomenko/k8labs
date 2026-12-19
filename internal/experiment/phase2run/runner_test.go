package phase2run

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type fake struct {
	rows                  []Snapshot
	failAt                int
	fences                int
	beginErr, cleanupFail bool
	cleaned               bool
	exit                  int
}

func (f *fake) Begin(context.Context, Request) error {
	if f.beginErr {
		return errors.New("lost reply")
	}

	return nil
}

func (f *fake) Fence(context.Context, Identity) error {
	f.fences++
	if f.fences == f.failAt {
		return errors.New("fence denied")
	}

	return nil
}

func (f *fake) Capture(_ context.Context, _ Identity, i int) (Snapshot, error) { return f.rows[i], nil }

func (f *fake) Complete(context.Context, Identity) (Completion, error) {
	return Completion{ExitCode: &f.exit, Logs: "recorded"}, nil
}

func (f *fake) Cleanup(context.Context, Identity) (bool, error) {
	f.cleaned = true
	return !f.cleanupFail, nil
}

func fixture() (Request, []Snapshot) {
	id := Identity{RunID: "run", PodUID: uidKey, PodName: "pod", Node: "node", Container: "app"}
	r := Request{ExperimentID: "exp", WorkloadName: "workload", WorkloadType: "cpu-bound", QoS: "Burstable", Identity: id}

	rows := []Snapshot{}
	for i := 1; i <= 3; i++ {
		rows = append(
			rows,
			Snapshot{
				Identity:  id,
				Timestamp: fmt.Sprintf("2026-01-01T00:00:0%dZ", i),
				CPUStat:   fmt.Sprintf("usage_usec %d\nnr_periods %d\nnr_throttled %d\nthrottled_usec %d\n", i, i, i, i),
				CPUMax:    "50000 100000",
				CPUWeight: "100",
				NodeCPU: map[string]int64{
					"user":    int64(i),
					"nice":    int64(i),
					"system":  int64(i),
					"idle":    int64(i),
					"iowait":  int64(i),
					"irq":     int64(i),
					"softirq": int64(i),
					"steal":   int64(i),
				},
			},
		)
	}

	return r, rows
}

func TestCollectFixtureAndFenceFailures(t *testing.T) {
	req, rows := fixture()

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	f := &fake{rows: rows}

	result, err := Collect(ctx, req, 3, f)
	if err != nil || result.Qualification != "UNQUALIFIED" || len(result.Samples) != 3 || result.Duration != 2 ||
		!f.cleaned {
		t.Fatalf("result=%+v err=%v", result, err)
	}

	for _, stage := range []int{1, 2, 3, 6, 7} {
		f = &fake{rows: rows, failAt: stage}

		result, err := Collect(ctx, req, 3, f)
		if err == nil || result.ExperimentID != "" || !f.cleaned {
			t.Fatalf("fence %d accepted: %+v %v", stage, result, err)
		}
	}

	for _, mode := range []string{uidKey, "counter", "cleanup", "begin", "cpu-max", "cpu-drift", "node-missing", "node-regression"} {
		_, rows = fixture()
		f = &fake{rows: rows}

		switch mode {
		case uidKey:
			f.rows[1].Identity.PodUID = "other"
		case "counter":
			f.rows[1].CPUStat = "usage_usec 0\nnr_periods 0\nnr_throttled 0\nthrottled_usec 0\n"
		case "cleanup":
			f.cleanupFail = true
		case "begin":
			f.beginErr = true
		case "cpu-max":
			f.rows[1].CPUMax = "max 0"
		case "cpu-drift":
			f.rows[1].CPUWeight = "200"
		case "node-missing":
			delete(f.rows[1].NodeCPU, "steal")
		case "node-regression":
			f.rows[1].NodeCPU["user"] = 0
		}

		result, err := Collect(ctx, req, 3, f)
		if err == nil || result.ExperimentID != "" || !f.cleaned {
			t.Fatalf("%s accepted: %+v %v", mode, result, err)
		}
	}
}
