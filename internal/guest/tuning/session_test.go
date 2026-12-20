package tuning

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

type fakeEnv struct {
	owner       ownership.Identity
	boot        string
	values      map[Resource]json.RawMessage
	writes      []string
	failRestore bool
	fenced      bool
}

func (f *fakeEnv) Inspect(_ context.Context, r Resource) (Observed, error) {
	v, ok := f.values[r]
	if !ok {
		return Observed{}, errors.New("unknown inventory")
	}

	return Observed{Owner: f.owner, BootID: f.boot, Value: v}, nil
}

func (f *fakeEnv) Write(_ context.Context, r Resource, expected, v json.RawMessage, key string) error {
	if !equal(f.values[r], expected) {
		return errors.New("stale precondition")
	}

	f.writes = append(f.writes, key)
	if f.failRestore && strings.HasPrefix(key, "restore/") {
		return errors.New("restore failed")
	}

	f.values[r] = append(json.RawMessage(nil), v...)

	return nil
}
func (f *fakeEnv) Fence(context.Context) error { f.fenced = true; return nil }
func makeSession(t *testing.T) (Session, *fakeEnv) {
	t.Helper()

	owner := ownership.Identity{
		Installation: "lab",
		Network:      "net",
		ClusterUID:   "cluster",
		OwnerUID:     "node",
		Generation:   1,
	}
	f := &fakeEnv{
		owner: owner,
		boot:  bootLabel,
		values: map[Resource]json.RawMessage{
			{Kind: Mode}:                      json.RawMessage(`"tasks"`),
			{Kind: CPUMask}:                   json.RawMessage(`"0-3"`),
			{Kind: Cgroup, Name: statusOwned}: json.RawMessage(`"absent"`),
			{Kind: Cgroup, Name: "other"}:     json.RawMessage(`"present"`),
			{Kind: HostAffinity}:              json.RawMessage(`"0-3"`),
			{Kind: Governor}: json.RawMessage(
				`{"loaded":true,"interval_ms":100,"high_threshold":80,"low_threshold":20}`,
			),
		},
	}

	return Session{
		Store:  ownership.Store{Path: filepath.Join(t.TempDir(), "journal")},
		Env:    f,
		Owner:  owner,
		BootID: bootLabel,
	}, f
}

func TestS04InterruptedRestoresActualModeAndOwnedGroup(t *testing.T) {
	s, f := makeSession(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	if err := s.Apply(ctx, "mode", Resource{Kind: Mode}, json.RawMessage(`"smp"`)); err != nil {
		t.Fatal(err)
	}

	if err := s.Apply(ctx, "mask", Resource{Kind: CPUMask}, json.RawMessage(`"0-1"`)); err != nil {
		t.Fatal(err)
	}

	if err := s.Apply(ctx, "group", Resource{Kind: Cgroup, Name: statusOwned}, json.RawMessage(`"present"`)); err != nil {
		t.Fatal(err)
	}

	cancel()

	cleanup, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()

	if err := s.Restore(cleanup); err != nil {
		t.Fatal(err)
	}

	if !f.fenced || string(f.values[Resource{Kind: Mode}]) != `"tasks"` ||
		string(f.values[Resource{Kind: CPUMask}]) != `"0-3"` ||
		string(f.values[Resource{Kind: Cgroup, Name: statusOwned}]) != `"absent"` ||
		string(f.values[Resource{Kind: Cgroup, Name: "other"}]) != `"present"` {
		t.Fatalf("unexpected restored state %v", f.values)
	}

	tail := strings.Join(f.writes[len(f.writes)-3:], ",")
	if tail != "restore/group,restore/mask,restore/mode" {
		t.Fatalf("restore order %s", tail)
	}
}

func TestS05FailedRestoreBlocksNewWrites(t *testing.T) {
	s, f := makeSession(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := s.Apply(ctx, "affinity", Resource{Kind: HostAffinity}, json.RawMessage(`"1"`)); err != nil {
		t.Fatal(err)
	}

	if err := s.Apply(ctx, "governor", Resource{Kind: Governor}, json.RawMessage(`{"loaded":false}`)); err != nil {
		t.Fatal(err)
	}

	f.failRestore = true

	if err := s.Restore(ctx); err == nil {
		t.Fatal("failed restoration accepted")
	}

	if err := s.Apply(ctx, "next", Resource{Kind: Mode}, json.RawMessage(`"up"`)); err == nil {
		t.Fatal("dirty state allowed write")
	}

	f.failRestore = false

	if err := s.Restore(ctx); err != nil {
		t.Fatal(err)
	}

	if string(f.values[Resource{Kind: HostAffinity}]) != `"0-3"` ||
		!strings.Contains(string(f.values[Resource{Kind: Governor}]), `"loaded":true`) {
		t.Fatal("baseline not restored")
	}
}

func TestChangedBootBlocksWrite(t *testing.T) {
	s, f := makeSession(t)
	f.boot = "new"

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := s.Apply(ctx, "op", Resource{Kind: Mode}, json.RawMessage(`"up"`)); err == nil || len(f.writes) != 0 {
		t.Fatal("changed boot allowed write")
	}
}

func TestInvalidGovernorStateLeavesJournalAndGovernorUntouched(t *testing.T) {
	s, f := makeSession(t)
	r := Resource{Kind: Governor}
	before := string(f.values[r])

	for _, invalid := range []string{
		`null`,
		`{}`,
		`{"loaded":null}`,
		`{"loaded":false,"interval_ms":100}`,
		`{"loaded":false,"typo":1}`,
	} {
		if err := s.Apply(t.Context(), "invalid-governor", r, json.RawMessage(invalid)); err == nil {
			t.Fatalf("accepted %s", invalid)
		}
	}

	records, dirty, err := s.Store.Read()
	if err != nil || dirty || len(records) != 0 || len(f.writes) != 0 || string(f.values[r]) != before {
		t.Fatalf("invalid input changed fixture or journal: records=%d dirty=%v writes=%v err=%v",
			len(records), dirty, f.writes, err)
	}
}

func TestUnexpectedDriftBlocksRestore(t *testing.T) {
	s, f := makeSession(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := s.Apply(ctx, "mode", Resource{Kind: Mode}, json.RawMessage(`"smp"`)); err != nil {
		t.Fatal(err)
	}

	f.values[Resource{Kind: Mode}] = json.RawMessage(`"max"`)

	count := len(f.writes)
	if err := s.Restore(ctx); err == nil || len(f.writes) != count {
		t.Fatal("unexpected drift was overwritten")
	}

	_, dirty, err := s.Store.Read()
	if err != nil || !dirty {
		t.Fatalf("dirty=%v err=%v", dirty, err)
	}
}
