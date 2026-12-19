package worker

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/collector"
)

type fakeSystemSource struct {
	mu        sync.Mutex
	reads     int
	failAfter int
}

func (f *fakeSystemSource) Snapshot(context.Context) (SystemSnapshot, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	f.reads++
	if f.failAfter > 0 && f.reads > f.failAfter {
		return SystemSnapshot{}, errors.New("observation failed")
	}

	n := uint64(f.reads)
	v := collector.CPUTimes{Total: n * 100, Idle: n * 20, Steal: n * 10}

	preferred := firstCPUSet
	if f.reads > 1 {
		preferred = "0"
	}

	return SystemSnapshot{
		Stat:               collector.ProcStat{Aggregate: v, CPUs: map[int]collector.CPUTimes{0: v}, ContextSwitches: n * 4},
		Preferred:          preferred,
		PreferredSupported: true,
		Pressure:           .25,
	}, nil
}

func TestSystemSamplerWindowAndTransitions(t *testing.T) {
	source := &fakeSystemSource{}
	s := &SystemSampler{Source: source, Interval: 10 * time.Millisecond}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}

	out, err := s.Stop(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if out["steal_pct_total"] != 10.0 || out["preferred_changes"] != 1 || out["preferred_first"] != firstCPUSet ||
		out["preferred_last"] != "0" {
		t.Fatal(out)
	}
}

func TestSystemSamplerFailureCanAbort(t *testing.T) {
	source := &fakeSystemSource{failAfter: 1}
	s := &SystemSampler{Source: source, Interval: 10 * time.Millisecond}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := s.Start(ctx); err != nil {
		t.Fatal(err)
	}

	if _, err := s.Stop(ctx); err == nil {
		t.Fatal("missing final observation accepted")
	}

	if err := s.Abort(ctx); err != nil {
		t.Fatal(err)
	}
}
