package reconcile

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestOwnedEffectLostReplyAndOwnerChange(t *testing.T) {
	id := ownership.Identity{Installation: "k8labs", Network: "n", ClusterUID: "c", OwnerUID: "m", Generation: 1}
	current := id
	applied := false
	writes := 0

	e := OwnedEffect{
		Journal: ownership.Store{Path: filepath.Join(t.TempDir(), "journal")},
		Record: ownership.Record{
			Key:           "stable-key",
			Action:        commandApply,
			Owner:         id,
			Before:        json.RawMessage(`{ "value": 0 }`),
			Preconditions: json.RawMessage(`{ "generation": 1 }`),
		},
		Inspect: func(context.Context) (ownership.Identity, bool, json.RawMessage, error) {
			return current, applied, json.RawMessage(`{"value":1}`), nil
		},
		Apply: func(_ context.Context, key string) (json.RawMessage, error) {
			writes++

			if key != "stable-key" {
				t.Fatal(key)
			}

			applied = true

			return nil, errors.New("lost reply")
		},
	}
	if _, err := e.Step(context.Background()); err == nil {
		t.Fatal("lost reply not reported")
	}

	current.OwnerUID = "foreign"

	if _, err := e.Step(context.Background()); err == nil {
		t.Fatal("foreign owner accepted")
	}

	if writes != 1 {
		t.Fatal("wrote after owner change")
	}

	current = id

	done, err := e.Step(context.Background())
	if err != nil || !done || writes != 1 {
		t.Fatalf("done=%v err=%v writes=%d", done, err, writes)
	}

	records, _, err := e.Journal.Read()
	if err != nil || len(records) != 1 || records[0].State != ownership.Verified {
		t.Fatalf("records=%v err=%v", records, err)
	}
}

func TestCanceledBeforeEffect(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	called := false

	e := OwnedEffect{Inspect: func(context.Context) (ownership.Identity, bool, json.RawMessage, error) {
		called = true
		return ownership.Identity{}, false, nil, nil
	}, Apply: func(context.Context, string) (json.RawMessage, error) { called = true; return nil, nil }}
	if _, err := e.Step(ctx); !errors.Is(err, context.Canceled) || called {
		t.Fatalf("err=%v called=%v", err, called)
	}
}

type restoredAdapter struct{}

func (restoredAdapter) Fence(context.Context) error { return nil }

func (restoredAdapter) Inspect(
	_ context.Context,
	r ownership.Record,
) (owner ownership.Identity, complete bool, observed json.RawMessage, resultErr error) {
	return r.Owner, true, json.RawMessage(`{}`), nil
}

func (restoredAdapter) Restore(context.Context, ownership.Record, string) error {
	return errors.New("unexpected restore")
}

func TestRestoredIntentCannotReplay(t *testing.T) {
	id := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	store := ownership.Store{Path: filepath.Join(t.TempDir(), "journal")}

	old := ownership.Record{
		Key:           "old",
		Action:        commandApply,
		Owner:         id,
		Before:        json.RawMessage(`{}`),
		Preconditions: json.RawMessage(`{}`),
	}
	if err := store.Begin(old); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := store.Recover(ctx, restoredAdapter{}); err != nil {
		t.Fatal(err)
	}

	if err := store.Advance("old", ownership.Acknowledged, json.RawMessage(`{}`)); err == nil {
		t.Fatal("advanced restored record")
	}

	writes := 0

	e := OwnedEffect{
		Journal: store,
		Record:  old,
		Inspect: func(context.Context) (ownership.Identity, bool, json.RawMessage, error) {
			return id, false, json.RawMessage(`{}`), nil
		},
		Apply: func(context.Context, string) (json.RawMessage, error) { writes++; return json.RawMessage(`{}`), nil },
	}
	if _, err := e.Step(ctx); err == nil || writes != 0 {
		t.Fatal("replayed restored operation")
	}

	e.Record.Key = "new"
	if _, err := e.Step(ctx); err != nil || writes != 1 {
		t.Fatalf("fresh operation: writes=%d err=%v", writes, err)
	}
}
