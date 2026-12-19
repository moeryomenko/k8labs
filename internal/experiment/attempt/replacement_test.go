package attempt

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type testBaseline struct {
	snapshot binding.Binding
	owner    ownership.Identity
	err      error
}
type cancellingBaseline struct {
	testBaseline
	cancel context.CancelFunc
}

func (b cancellingBaseline) ObserveRestored(ctx context.Context) (binding.Binding, ownership.Identity, error) {
	b.cancel()
	return b.testBaseline.ObserveRestored(ctx)
}

type mutatingBaseline struct {
	testBaseline
	path string
}

func (b mutatingBaseline) ObserveRestored(ctx context.Context) (binding.Binding, ownership.Identity, error) {
	if err := os.WriteFile(b.path, []byte("changed"), 0o600); err != nil {
		return binding.Binding{}, ownership.Identity{}, err
	}

	return b.testBaseline.ObserveRestored(ctx)
}

func (b testBaseline) ObserveRestored(context.Context) (binding.Binding, ownership.Identity, error) {
	return b.snapshot, b.owner, b.err
}

type testRecovery struct{ owner ownership.Identity }

func (r testRecovery) Fence(context.Context) error { return nil }

func (r testRecovery) Inspect(
	context.Context,
	ownership.Record,
) (resultOwner ownership.Identity, resultFound bool, resultData json.RawMessage, resultErr error) {
	return r.owner, true, json.RawMessage(`{"restored":true}`), nil
}
func (r testRecovery) Restore(context.Context, ownership.Record, string) error { return nil }
func replacementFixture(t *testing.T, phase string) (string, testBaseline) {
	t.Helper()
	root := t.TempDir()

	dir := filepath.Join(root, "attempt-original")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(root, ".simulation-locks"), 0o700); err != nil {
		t.Fatal(err)
	}

	design, _ := json.Marshal(
		map[string]any{
			"format":      "k8labs.design/v1",
			"phase":       phase,
			"replacement": map[string]any{"rule": "whole-block-once", "max_replacements": 1},
			"blocks": []any{
				map[string]any{
					"id":            "b001",
					"ordered_cells": []any{map[string]any{"id": firstProfileID}, map[string]any{"id": secondProfileID}},
				},
			},
		},
	)
	frozen := binding.Simulated(hashBytes(design), strings.Repeat("a", 64), []string{"w1", "w2", "w3"})

	bound, bd, err := binding.Freeze(frozen)
	if err != nil {
		t.Fatal(err)
	}

	a := Attempt{
		Format:          attemptSchemaV1,
		RunID:           "attempt-original",
		BlockID:         "b001",
		AttemptID:       "1",
		DesignDigest:    hashBytes(design),
		BindingDigest:   bd,
		State:           statusInterrupted,
		CleanupVerified: true,
		Cells:           []Cell{{ID: firstProfileID, AttemptID: "1", State: statusInterrupted}},
	}

	raw, _ := json.Marshal(a)
	for name, data := range map[string][]byte{valueDesignJson: design, valueBindingJson: bound, attemptJsonFile: raw, "lease.lock": {}} {
		if err = os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	owner := ownership.Identity{
		Installation: "simulated",
		Network:      "simulated",
		ClusterUID:   "simulated-cluster",
		OwnerUID:     "simulated-owner",
		Generation:   1,
	}
	store := ownership.Store{Path: filepath.Join(dir, "fixture-journal.json")}

	rec := ownership.Record{
		Key:           firstProfileID,
		Action:        "simulated-profile",
		Owner:         owner,
		Before:        json.RawMessage(`{"profile":"baseline"}`),
		Preconditions: json.RawMessage(`{"fixture":"frozen"}`),
	}
	if err = store.Begin(rec); err != nil {
		t.Fatal(err)
	}

	if err = store.Advance(firstProfileID, ownership.Acknowledged, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}

	if err = store.Advance(firstProfileID, ownership.Verified, json.RawMessage(`{}`)); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err = store.Recover(ctx, testRecovery{owner}); err != nil {
		t.Fatal(err)
	}

	return dir, testBaseline{snapshot: frozen, owner: owner}
}

func evidenceCopy(t *testing.T, dir string) map[string]string {
	t.Helper()

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}

	out := map[string]string{}

	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}

		out[e.Name()] = hashBytes(b)
	}

	return out
}

func TestReplacementReservationOneShotAndImmutable(t *testing.T) {
	dir, observer := replacementFixture(t, "confirmatory")
	before := evidenceCopy(t, dir)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	r, err := ReserveReplacement(ctx, dir, observer)
	if err != nil {
		t.Fatal(err)
	}

	if r.ReplacementAttemptID == "" || r.ReplacementAttemptID == r.OriginalAttemptID ||
		!reflect.DeepEqual(r.OrderedCells, []string{firstProfileID, secondProfileID}) {
		t.Fatalf("invalid reservation %+v", r)
	}

	saved, err := ReadReservation(filepath.Dir(dir), r.RunID, r.BlockID)
	if err != nil || !reflect.DeepEqual(saved, r) {
		t.Fatalf("persisted reservation: %+v %v", saved, err)
	}

	if _, err = ReserveReplacement(ctx, dir, observer); err == nil {
		t.Fatal("second reservation accepted")
	}

	if !reflect.DeepEqual(before, evidenceCopy(t, dir)) {
		t.Fatal("original evidence changed")
	}
}

func TestReplacementRejectsSmokeDriftAndDirtyCleanup(t *testing.T) {
	t.Run("smoke", func(t *testing.T) {
		dir, obs := replacementFixture(t, "smoke")

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err := ReserveReplacement(ctx, dir, obs); err == nil {
			t.Fatal("smoke replacement accepted")
		}
	})
	t.Run("no preregistered rule", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")
		designPath, attemptPath := filepath.Join(dir, valueDesignJson), filepath.Join(dir, attemptJsonFile)

		data, err := os.ReadFile(designPath)
		if err != nil {
			t.Fatal(err)
		}

		var design map[string]any
		if err = json.Unmarshal(data, &design); err != nil {
			t.Fatal(err)
		}

		delete(design, "replacement")

		data, _ = json.Marshal(design)
		if err = os.WriteFile(designPath, data, 0o600); err != nil {
			t.Fatal(err)
		}

		raw, err := os.ReadFile(attemptPath)
		if err != nil {
			t.Fatal(err)
		}

		var a Attempt
		if err = json.Unmarshal(raw, &a); err != nil {
			t.Fatal(err)
		}

		a.DesignDigest = hashBytes(data)

		raw, _ = json.Marshal(a)
		if err = os.WriteFile(attemptPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err = ReserveReplacement(ctx, dir, obs); err == nil || !strings.Contains(err.Error(), "does not permit") {
			t.Fatalf("missing rule accepted: %v", err)
		}
	})
	t.Run("ambiguous frozen rule", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")
		designPath, attemptPath := filepath.Join(dir, valueDesignJson), filepath.Join(dir, attemptJsonFile)

		data, err := os.ReadFile(designPath)
		if err != nil {
			t.Fatal(err)
		}

		changed := strings.Replace(string(data), `"phase":"confirmatory"`, `"phase":"confirmatory","phase":"pilot"`, 1)
		if changed == string(data) {
			t.Fatal("fixture phase missing")
		}

		if err = os.WriteFile(designPath, []byte(changed), 0o600); err != nil {
			t.Fatal(err)
		}

		raw, err := os.ReadFile(attemptPath)
		if err != nil {
			t.Fatal(err)
		}

		var a Attempt
		if err = json.Unmarshal(raw, &a); err != nil {
			t.Fatal(err)
		}

		a.DesignDigest = hashBytes([]byte(changed))

		raw, _ = json.Marshal(a)
		if err = os.WriteFile(attemptPath, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err = ReserveReplacement(ctx, dir, obs); err == nil || !strings.Contains(err.Error(), "duplicate JSON") {
			t.Fatalf("ambiguous rule accepted: %v", err)
		}
	})
	t.Run("binding drift", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")
		obs.snapshot.ClusterUID = "different"

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err := ReserveReplacement(ctx, dir, obs); err == nil {
			t.Fatal("binding drift accepted")
		}
	})
	t.Run("dirty", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")

		store := ownership.Store{Path: filepath.Join(dir, "fixture-journal.json")}
		if err := store.SetDirty(true); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err := ReserveReplacement(ctx, dir, obs); err == nil {
			t.Fatal("dirty cleanup accepted")
		}
	})
	t.Run("observer failure", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")
		obs.err = errors.New("unverified baseline")

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err := ReserveReplacement(ctx, dir, obs); err == nil {
			t.Fatal("unverified baseline accepted")
		}
	})
	t.Run("mixed cells", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")
		path := filepath.Join(dir, attemptJsonFile)

		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		var a Attempt
		if err = json.Unmarshal(raw, &a); err != nil {
			t.Fatal(err)
		}

		a.Cells[0].AttemptID = "other"

		raw, _ = json.Marshal(a)
		if err = os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err = ReserveReplacement(ctx, dir, obs); err == nil {
			t.Fatal("mixed-attempt cell accepted")
		}
	})
	t.Run("cancelled after observation", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err := ReserveReplacement(ctx, dir, cancellingBaseline{obs, cancel}); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancellation ignored: %v", err)
		}

		if _, err := ReadReservation(filepath.Dir(dir), "attempt-original", "b001"); !os.IsNotExist(err) {
			t.Fatalf("cancelled attempt left reservation: %v", err)
		}
	})
	t.Run("partial reservation blocks retry", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")

		root := filepath.Dir(dir)
		if err := os.WriteFile(filepath.Join(root, reservationName("attempt-original", "b001")), []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err := ReserveReplacement(ctx, dir, obs); err == nil {
			t.Fatal("partial reservation allowed another attempt")
		}

		if _, err := ReadReservation(root, "attempt-original", "b001"); err == nil {
			t.Fatal("partial reservation accepted")
		}
	})
	t.Run("evidence changes during observation", func(t *testing.T) {
		dir, obs := replacementFixture(t, "confirmatory")

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		if _, err := ReserveReplacement(ctx, dir, mutatingBaseline{obs, filepath.Join(dir, attemptJsonFile)}); err == nil ||
			!strings.Contains(err.Error(), "evidence changed") {
			t.Fatalf("changed evidence accepted: %v", err)
		}
	})
}

func TestReplacementConcurrentReservationHasSingleWinner(t *testing.T) {
	dir, obs := replacementFixture(t, "confirmatory")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	var wg sync.WaitGroup

	results := make(chan error, 2)
	start := make(chan struct{})

	for range 2 {
		wg.Go(func() { ; <-start; _, err := ReserveReplacement(ctx, dir, obs); results <- err })
	}

	close(start)
	wg.Wait()
	close(results)

	wins := 0

	for err := range results {
		if err == nil {
			wins++
		}
	}

	if wins != 1 {
		t.Fatalf("got %d reservations", wins)
	}
}
