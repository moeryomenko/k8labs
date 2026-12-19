package ownership

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

type fakeRecovery struct {
	states map[string]bool
	order  []string
	fenced bool
	fail   bool
}

func (f *fakeRecovery) Fence(context.Context) error { f.fenced = true; return nil }

func (f *fakeRecovery) Inspect(
	_ context.Context,
	r Record,
) (owner Identity, complete bool, observed json.RawMessage, resultErr error) {
	return r.Owner, f.states[r.Key], json.RawMessage(`{"restored":true}`), nil
}

func (f *fakeRecovery) Restore(_ context.Context, r Record, key string) error {
	if !f.fenced || key != "restore/"+r.Key {
		return errors.New("unfenced or wrong key")
	}

	f.order = append(f.order, r.Key)

	f.states[r.Key] = true
	if f.fail {
		f.fail = false
		return errors.New("lost reply")
	}

	return nil
}

func TestRecoveryReverseAndLostReply(t *testing.T) {
	dir := t.TempDir()
	s := Store{Path: filepath.Join(dir, "journal")}

	for _, key := range []string{"a", "b"} {
		r := Record{
			Key:           key,
			Action:        "apply",
			Owner:         owner(),
			Before:        json.RawMessage(`{}`),
			Preconditions: json.RawMessage(`{}`),
		}
		if err := s.Begin(r); err != nil {
			t.Fatal(err)
		}

		if err := s.Advance(key, Acknowledged, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}

		if err := s.Advance(key, Verified, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	f := &fakeRecovery{states: map[string]bool{}, fail: true}
	if err := s.Recover(ctx, f); err == nil {
		t.Fatal("lost reply ignored")
	}

	_, dirty, err := s.Read()
	if err != nil || !dirty {
		t.Fatalf("dirty=%v err=%v", dirty, err)
	}

	if err = s.Recover(ctx, f); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(f.order, []string{"b", "a"}) {
		t.Fatalf("order %v", f.order)
	}

	_, dirty, err = s.Read()
	if err != nil || dirty {
		t.Fatalf("dirty=%v err=%v", dirty, err)
	}
}

func TestR06MeasurementOneShot(t *testing.T) {
	path := filepath.Join(t.TempDir(), "started")
	if err := StartMeasurement(path, json.RawMessage(`{"attempt":"1"}`)); err != nil {
		t.Fatal(err)
	}

	if err := StartMeasurement(path, json.RawMessage(`{"attempt":"1"}`)); err == nil {
		t.Fatal("measurement replay allowed")
	}
}
