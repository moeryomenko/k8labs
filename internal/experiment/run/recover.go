package run

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/attempt"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type simulatedRecovery struct{}

func recoveryOwner() ownership.Identity {
	return ownership.Identity{
		Installation: modeSimulated,
		Network:      modeSimulated,
		ClusterUID:   "simulated-cluster",
		OwnerUID:     "simulated-owner",
		Generation:   1,
	}
}

func (simulatedRecovery) Fence(context.Context) error { return nil }

func (simulatedRecovery) Inspect(
	_ context.Context,
	r ownership.Record,
) (resultOwner ownership.Identity, resultFound bool, resultData json.RawMessage, resultErr error) {
	if r.Owner != recoveryOwner() || r.Action != simulatedProfileLabel || string(r.Before) != `{"profile":"baseline"}` {
		return ownership.Identity{}, false, nil, errors.New("unexpected simulated recovery record")
	}

	return recoveryOwner(), true, json.RawMessage(`{"profile":"baseline"}`), nil
}

func (simulatedRecovery) Restore(context.Context, ownership.Record, string) error {
	return errors.New("synthetic fixture state unexpectedly persisted")
}

// RecoverSimulation only recovers simulated in-process fixtures. It refuses to
// run while the suite still holds its inherited lease and never replays a cell.
func RecoverSimulation(ctx context.Context, dir string) (Inspection, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return Inspection{}, err
	}

	rootLock, err := lockRoot(filepath.Dir(dir))
	if err != nil {
		return Inspection{}, err
	}
	defer unlockRoot(rootLock)

	resourceLease, err := acquireSyntheticLease(ctx, filepath.Dir(dir))
	if err != nil {
		return Inspection{}, err
	}
	defer resourceLease.Release()

	fd, err := syscall.Open(filepath.Join(dir, "lease.lock"), syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return Inspection{}, err
	}

	lease := os.NewFile(uintptr(fd), "simulation-lease")
	defer func() { _ = lease.Close() }()

	if err = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return Inspection{}, fmt.Errorf("simulation lease is busy: %w", err)
	}
	defer func() { _ = syscall.Flock(fd, syscall.LOCK_UN) }()

	status, err := Inspect(dir)
	if err != nil {
		return Inspection{}, err
	}

	if status.State == statusComplete {
		return status, nil
	}

	if err := ctx.Err(); err != nil {
		return Inspection{}, err
	}

	store := ownership.Store{Path: filepath.Join(dir, "fixture-journal.json")}

	return recoverSimulationAttempt(ctx, dir, store)
}

func recoverSimulationAttempt(ctx context.Context, dir string, store ownership.Store) (Inspection, error) {
	records, _, err := store.Read()
	if err != nil {
		return Inspection{}, err
	}

	if err := validateRecoveryRecords(records); err != nil {
		return Inspection{}, err
	}

	cleanup, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	if err := store.Recover(cleanup, simulatedRecovery{}); err != nil {
		return Inspection{}, err
	}

	raw, err := os.ReadFile(filepath.Join(dir, "attempt.json"))
	if err != nil {
		return Inspection{}, err
	}

	var a attempt.Attempt
	if err := json.Unmarshal(raw, &a); err != nil {
		return Inspection{}, err
	}

	if a.State == statusDirty || a.State == "invalid" {
		a.State = "invalid"
	} else {
		a.State = "interrupted"
	}

	a.CleanupVerified = true
	if err := attempt.Validate(a, []string{firstProfileID, secondProfileID}); err != nil {
		return Inspection{}, err
	}

	if err := evidence.WriteJSON(filepath.Join(dir, "attempt.json"), a); err != nil {
		return Inspection{}, err
	}

	return Inspect(dir)
}

func validateRecoveryRecords(records []ownership.Record) error {
	for recordIndex := range records {
		r := &records[recordIndex]
		if r.Owner != recoveryOwner() || r.Action != simulatedProfileLabel ||
			(r.Key != firstProfileID && r.Key != secondProfileID) ||
			string(r.Before) != `{"profile":"baseline"}` {
			return errors.New("unexpected simulated journal identity")
		}
	}

	return nil
}
