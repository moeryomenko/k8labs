package burst

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/attempt"
	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type fakeAdapter struct {
	binding   binding.Binding
	pods      []placement.Pod
	trace     []string
	marker    string
	failFence bool
}

func (f *fakeAdapter) Simulated() bool { return true }
func (f *fakeAdapter) ObservedBinding(context.Context) (binding.Binding, error) {
	f.trace = append(f.trace, "binding")
	return f.binding, nil
}

func (f *fakeAdapter) Prepare(context.Context, ownership.Store) error {
	f.trace = append(f.trace, "prepare")
	return nil
}

func (f *fakeAdapter) Profile(context.Context) (string, error) {
	f.trace = append(f.trace, "profile")
	return "least-allocated", nil
}

func (f *fakeAdapter) OpenWatch(context.Context) (Watch, error) {
	f.trace = append(f.trace, "watch")
	return fakeWatch{f}, nil
}

func (f *fakeAdapter) CreateOnce(context.Context) (map[string]string, error) {
	if _, e := os.Stat(f.marker); e != nil {
		return nil, errors.New("missing durable start")
	}

	f.trace = append(f.trace, "create")

	m := map[string]string{}
	for _, p := range f.pods {
		m[p.Metadata.Name] = p.Metadata.UID
	}

	return m, nil
}

func (f *fakeAdapter) Fence(context.Context) error {
	f.trace = append(f.trace, "fence")
	if f.failFence {
		return errors.New("fence failed")
	}

	return nil
}

func (f *fakeAdapter) Inspect(
	context.Context,
	ownership.Record,
) (resultOwner ownership.Identity, resultFound bool, resultData json.RawMessage, resultErr error) {
	return ownership.Identity{}, false, nil, errors.New("unexpected record")
}

func (f *fakeAdapter) Restore(context.Context, ownership.Record, string) error {
	return errors.New("unexpected restore")
}

type fakeWatch struct{ f *fakeAdapter }

func (w fakeWatch) Observe(_ context.Context, _ map[string]string) ([]placement.Observation, bool, error) {
	w.f.trace = append(w.f.trace, "observe")

	out := make([]placement.Observation, 11)
	for i := range out {
		out[i] = placement.Observation{At: time.Duration(i) * time.Second, Pods: w.f.pods}
	}

	return out, true, nil
}
func (w fakeWatch) Close() error { w.f.trace = append(w.f.trace, "close"); return nil }
func TestWatchBeforeOneShotAndVerifiedCleanup(t *testing.T) {
	b, e := os.ReadFile("../../../testdata/migration/reference/findings/placement.json")
	if e != nil {
		t.Fatal(e)
	}

	var fixture struct {
		Capacity struct {
			Observed []placement.Pod `json:"observed"`
		} `json:"capacity"`
	}
	if e = json.Unmarshal(b, &fixture); e != nil {
		t.Fatal(e)
	}

	dir := t.TempDir()
	h := strings.Repeat("a", 64)
	bound := binding.Binding{
		Format:       "k8labs.binding/v1",
		DesignDigest: h,
		ClusterUID:   "cluster",
		Workers: []binding.Worker{
			{Name: "w1", UID: "1", BootID: "boot1", Kernel: "k", CPUSet: "0"},
			{Name: "w2", UID: "2", BootID: "boot2", Kernel: "k", CPUSet: "0"},
			{Name: "w3", UID: "3", BootID: "boot3", Kernel: "k", CPUSet: "0"},
		},
		Images:         map[string]string{"image": h},
		Tools:          map[string]string{"tool": h},
		ClockSource:    "pod",
		ClockPrecision: "1s",
	}

	_, digest, e := binding.Freeze(bound)
	if e != nil {
		t.Fatal(e)
	}

	marker := filepath.Join(dir, "p01.started")

	lease, e := os.Create(filepath.Join(dir, "lease.lock"))
	if e != nil {
		t.Fatal(e)
	}

	defer func() { _ = lease.Close() }()

	a := &fakeAdapter{binding: bound, pods: fixture.Capacity.Observed, marker: marker}
	in := Input{
		Lease:            lease,
		CellID:           firstProfileID,
		MarkerDescriptor: json.RawMessage(`{"simulated":true}`),
		Journal:          ownership.Store{Path: filepath.Join(dir, "journal.json")},
		AttemptDir:       dir,
		Attempt: attempt.Attempt{
			Format:        "k8labs.attempt/v1",
			RunID:         "r",
			BlockID:       "b001",
			AttemptID:     "a",
			DesignDigest:  h,
			BindingDigest: digest,
			State:         "started",
		},
		PlannedCells: []string{firstProfileID, "p02"},
		Binding:      bound,
		Profile:      "least-allocated",
		Workers:      []string{"w1", "w2", "w3"},
	}

	result, e := Run(context.Background(), in, a)
	if e != nil {
		t.Fatal(e)
	}

	if result.Bound != 12 || result.Rejected != 3 {
		t.Fatalf("%+v", result)
	}

	want := []string{"binding", "prepare", "profile", "watch", "create", "observe", "close", "fence"}
	if !reflect.DeepEqual(a.trace, want) {
		t.Fatalf("order: %v", a.trace)
	}

	for _, bad := range [][]string{{"w1", "w2"}, {"w1", "w2", "foreign"}, {"w1", "w2", "w2"}} {
		broken := in

		broken.Workers = bad
		if _, e := Run(context.Background(), broken, a); e == nil {
			t.Fatal("invalid worker binding accepted")
		}

		if !reflect.DeepEqual(a.trace, want) {
			t.Fatal("invalid binding caused effects")
		}
	}

	if _, e = Run(context.Background(), in, a); e == nil {
		t.Fatal("attempt dispatched twice")
	}

	if !reflect.DeepEqual(a.trace, want) {
		t.Fatal("retry produced effects")
	}

	in.CellID = "p02"
	a.marker = filepath.Join(dir, "p02.started")

	a.failFence = true
	if _, e = Run(context.Background(), in, a); e == nil {
		t.Fatal("failed fencing accepted")
	}

	_, dirty, e := in.Journal.Read()
	if e != nil || !dirty {
		t.Fatalf("cleanup failure did not preserve dirty state: %v", e)
	}

	in.CellID = firstProfileID

	previous := append([]string(nil), a.trace...)
	if _, e = Run(context.Background(), in, a); e == nil {
		t.Fatal("dirty run accepted")
	}

	if !reflect.DeepEqual(previous, a.trace) {
		t.Fatal("dirty journal allowed effects")
	}
}
