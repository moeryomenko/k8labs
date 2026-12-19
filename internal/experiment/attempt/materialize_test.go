package attempt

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

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func TestS08ReplacementMaterializationRecoversWithoutMixing(t *testing.T) {
	for _, boundary := range []string{"stage", attemptJsonFile, valueDesignJson, valueBindingJson, "reservation.json", "ordered-cells.json", "renamed"} {
		t.Run(boundary, func(t *testing.T) {
			original, observer := replacementFixture(t, "confirmatory")
			before := evidenceCopy(t, original)

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			reservation, err := ReserveReplacement(ctx, original, observer)
			if err != nil {
				t.Fatal(err)
			}

			root := filepath.Dir(original)

			_, err = materializeReplacement(root, reservation.RunID, reservation.BlockID, func(at string) error {
				if at == boundary {
					return errors.New("injected crash")
				}

				return nil
			})
			if err == nil {
				t.Fatal("fault not observed")
			}

			next, err := MaterializeReplacement(root, reservation.RunID, reservation.BlockID)
			if err != nil {
				t.Fatal(err)
			}

			repeat, err := MaterializeReplacement(root, reservation.RunID, reservation.BlockID)
			if err != nil || repeat != next {
				t.Fatalf("retry: %s %v", repeat, err)
			}

			if !reflect.DeepEqual(before, evidenceCopy(t, original)) {
				t.Fatal("original evidence changed")
			}

			raw, err := os.ReadFile(filepath.Join(next, attemptJsonFile))
			if err != nil {
				t.Fatal(err)
			}

			var a Attempt
			if err = json.Unmarshal(raw, &a); err != nil {
				t.Fatal(err)
			}

			if a.State != statusReserved || a.AttemptID == reservation.OriginalAttemptID || len(a.Cells) != 0 ||
				Validate(a, reservation.OrderedCells) != nil {
				t.Fatalf("invalid fresh attempt %+v", a)
			}

			order, err := os.ReadFile(filepath.Join(next, "ordered-cells.json"))
			if err != nil {
				t.Fatal(err)
			}

			var cells []string
			if err = json.Unmarshal(order, &cells); err != nil ||
				!reflect.DeepEqual(cells, []string{firstProfileID, secondProfileID}) {
				t.Fatalf("order %v %v", cells, err)
			}

			mixed := a
			mixed.State = statusComplete
			mixed.CleanupVerified = true

			mixed.Cells = []Cell{
				{ID: firstProfileID, AttemptID: a.AttemptID, State: statusComplete},
				{ID: secondProfileID, AttemptID: reservation.OriginalAttemptID, State: statusComplete},
			}
			if Validate(mixed, cells) == nil {
				t.Fatal("mixed original and replacement cells accepted")
			}
		})
	}
}

// dispatchSynthetic is test-only: a durable marker prevents retries after any
// partial execution. No production dispatch or real observer is registered.
func dispatchSynthetic(dir string, r Reservation, failAfterFirst bool) error {
	marker, _ := json.Marshal(struct {
		Attempt string `json:"attempt"`
	}{r.ReplacementAttemptID})
	if err := ownership.StartMeasurement(filepath.Join(dir, "synthetic-dispatch.started"), marker); err != nil {
		return err
	}

	for i, id := range r.OrderedCells {
		data, _ := json.Marshal(Cell{ID: id, AttemptID: r.ReplacementAttemptID, State: statusComplete})
		if err := os.WriteFile(filepath.Join(dir, id+".synthetic.json"), data, 0o600); err != nil {
			return err
		}

		if failAfterFirst && i == 0 {
			return errors.New("injected interruption")
		}
	}

	return nil
}

func TestS08SyntheticDispatchNeverRetriesPartialBlock(t *testing.T) {
	original, observer := replacementFixture(t, "confirmatory")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	r, err := ReserveReplacement(ctx, original, observer)
	if err != nil {
		t.Fatal(err)
	}

	next, err := MaterializeReplacement(filepath.Dir(original), r.RunID, r.BlockID)
	if err != nil {
		t.Fatal(err)
	}

	if err = dispatchSynthetic(next, r, true); err == nil {
		t.Fatal("interruption missing")
	}

	if err = dispatchSynthetic(next, r, false); err == nil {
		t.Fatal("partial block redispatched")
	}

	if _, err = os.Stat(filepath.Join(next, "p02.synthetic.json")); !os.IsNotExist(err) {
		t.Fatalf("second cell dispatched: %v", err)
	}

	b, err := os.ReadFile(filepath.Join(next, "p01.synthetic.json"))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(b), r.ReplacementAttemptID) || strings.Contains(string(b), `"attempt_id":"1"`) {
		t.Fatal("wrong attempt evidence")
	}
}

func TestS08SyntheticDispatchPublishesEachReplacementCellOnce(t *testing.T) {
	original, observer := replacementFixture(t, "confirmatory")
	before := evidenceCopy(t, original)

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	r, err := ReserveReplacement(ctx, original, observer)
	if err != nil {
		t.Fatal(err)
	}

	next, err := MaterializeReplacement(filepath.Dir(original), r.RunID, r.BlockID)
	if err != nil {
		t.Fatal(err)
	}

	if err = dispatchSynthetic(next, r, false); err != nil {
		t.Fatal(err)
	}

	if err = dispatchSynthetic(next, r, false); err == nil {
		t.Fatal("complete block redispatched")
	}

	result := Attempt{
		Format:          attemptSchemaV1,
		RunID:           filepath.Base(next),
		BlockID:         r.BlockID,
		AttemptID:       r.ReplacementAttemptID,
		DesignDigest:    r.DesignDigest,
		BindingDigest:   r.BindingDigest,
		State:           statusComplete,
		CleanupVerified: true,
	}
	for _, id := range r.OrderedCells {
		data, e := os.ReadFile(filepath.Join(next, id+".synthetic.json"))
		if e != nil {
			t.Fatal(e)
		}

		var cell Cell
		if e = json.Unmarshal(data, &cell); e != nil {
			t.Fatal(e)
		}

		result.Cells = append(result.Cells, cell)
	}

	if err = Validate(result, r.OrderedCells); err != nil {
		t.Fatal(err)
	}

	if !reflect.DeepEqual(before, evidenceCopy(t, original)) {
		t.Fatal("original evidence changed")
	}
}

func TestReplacementRejectsTamperedReservationOrder(t *testing.T) {
	original, observer := replacementFixture(t, "confirmatory")

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	r, err := ReserveReplacement(ctx, original, observer)
	if err != nil {
		t.Fatal(err)
	}

	r.OrderedCells[0], r.OrderedCells[1] = r.OrderedCells[1], r.OrderedCells[0]

	raw, _ := json.Marshal(r)
	if err = os.WriteFile(filepath.Join(filepath.Dir(original), reservationName(r.RunID, r.BlockID)), raw, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = MaterializeReplacement(filepath.Dir(original), r.RunID, r.BlockID); err == nil ||
		!strings.Contains(err.Error(), "order differs") {
		t.Fatalf("tampered order accepted: %v", err)
	}
}

func TestReplacementRejectsSymlinkDestinations(t *testing.T) {
	for _, prefix := range []string{"attempt-", ".replacement-stage-"} {
		t.Run(prefix, func(t *testing.T) {
			original, observer := replacementFixture(t, "confirmatory")

			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()

			r, err := ReserveReplacement(ctx, original, observer)
			if err != nil {
				t.Fatal(err)
			}

			outside := t.TempDir()
			if err = os.Symlink(outside, filepath.Join(filepath.Dir(original), prefix+r.ReplacementAttemptID)); err != nil {
				t.Fatal(err)
			}

			if _, err = MaterializeReplacement(filepath.Dir(original), r.RunID, r.BlockID); err == nil {
				t.Fatal("symlink replacement path accepted")
			}

			entries, err := os.ReadDir(outside)
			if err != nil || len(entries) != 0 {
				t.Fatalf("outside changed: %v %v", entries, err)
			}
		})
	}
}
