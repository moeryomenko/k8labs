package pilot

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

type fakeBackend struct {
	calls      []string
	cancel     context.CancelFunc
	cleanupErr error
	sample     int
}

func (f *fakeBackend) Prepare(context.Context, Cell) error {
	f.calls = append(f.calls, "prepare")
	return nil
}

func (f *fakeBackend) Ready(context.Context, Cell) (Identity, error) {
	f.calls = append(f.calls, "ready")
	return Identity{"pod", "uid", "node", 1000}, nil
}

func (f *fakeBackend) Warm(context.Context, Cell, Identity) (bool, error) {
	f.calls = append(f.calls, "warm")
	return true, nil
}

func (f *fakeBackend) Sample(ctx context.Context, _ Identity) (CgroupSample, error) {
	f.calls = append(f.calls, "sample")
	f.sample++

	return CgroupSample{AtSeconds: float64(f.sample), UsageUsec: uint64(f.sample) * 1000}, ctx.Err()
}

func (f *fakeBackend) Load(ctx context.Context, _ Cell, _ Identity) (LoadReport, error) {
	f.calls = append(f.calls, "load")
	if f.cancel != nil {
		f.cancel()
		return LoadReport{}, ctx.Err()
	}

	return LoadReport{
		P50LatencyMS:    new(float64(5)),
		P99LatencyMS:    new(float64(40)),
		AchievedRateRPS: new(float64(50)),
		ErrorRatio:      new(float64(0)),
		Completed:       100,
		Valid:           true,
	}, nil
}

func (f *fakeBackend) Cleanup(ctx context.Context, _ Cell) error {
	f.calls = append(f.calls, "cleanup")

	if ctx.Err() != nil {
		return ctx.Err()
	}

	if _, ok := ctx.Deadline(); !ok {
		return errors.New("cleanup lacks deadline")
	}

	return f.cleanupErr
}

func TestMeasureWithInjectedBackend(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	f := new(fakeBackend)

	got, err := Measure(
		ctx,
		f,
		Cell{ID: fieldCell, LimitMillicores: 500, RequestMillicores: 100, Mix: httpProtocol},
		SLO{100, 40, 0, .99},
		.5,
	)
	if err != nil || got.Outcome != phase8.MeetsSLO ||
		!reflect.DeepEqual(f.calls, []string{"prepare", "ready", "warm", "sample", "load", "sample", "cleanup"}) {
		t.Fatalf("%+v %v %v", got, err, f.calls)
	}
}

func TestMeasureCancellationAndCleanupFailure(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	f := &fakeBackend{cancel: cancel, cleanupErr: errors.New("cleanup failure")}

	_, err := Measure(
		ctx,
		f,
		Cell{ID: fieldCell, LimitMillicores: 500, RequestMillicores: 100, Mix: httpProtocol},
		SLO{100, 40, 0, .99},
		.5,
	)
	if !errors.Is(err, context.Canceled) || err == nil || f.calls[len(f.calls)-1] != "cleanup" {
		t.Fatalf("%v %v", err, f.calls)
	}

	f = new(fakeBackend)
	if _, err = Measure(context.Background(), f, Cell{ID: fieldCell, LimitMillicores: 500, RequestMillicores: 100, Mix: httpProtocol}, SLO{100, 40, 0, .99}, .5); err == nil ||
		len(f.calls) > 0 {
		t.Fatal("accepted missing deadline")
	}
}
