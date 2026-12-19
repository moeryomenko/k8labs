// Package burst provides an isolated simulated one-shot burst coordinator.
// Live adapters are deliberately rejected until fixture and recovery qualify.
package burst

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/attempt"
	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type Watch interface {
	Observe(context.Context, map[string]string) ([]placement.Observation, bool, error)
	Close() error
}
type Adapter interface {
	Simulated() bool
	ObservedBinding(context.Context) (binding.Binding, error)
	Prepare(context.Context, ownership.Store) error
	Profile(context.Context) (string, error)
	OpenWatch(context.Context) (Watch, error)
	CreateOnce(context.Context) (map[string]string, error)
	ownership.RecoveryAdapter
}
type Input struct {
	Lease            *os.File
	CellID           string
	MarkerDescriptor json.RawMessage
	Journal          ownership.Store
	AttemptDir       string
	Attempt          attempt.Attempt
	PlannedCells     []string
	Binding          binding.Binding
	Profile          string
	Workers          []string
}

// Run uses an inherited lease, verifies frozen identity, prepares the fixture, opens
// the watch before dispatch, and persists the one-shot marker before creation.
// Cleanup fences writers and verifies restoration under a fresh deadline.
func Run(ctx context.Context, in Input, adapter Adapter) (result placement.Result, err error) {
	if adapter == nil || !adapter.Simulated() {
		return result, errors.New("live burst adapter is not qualified")
	}

	ctx, cancel := context.WithTimeout(ctx, 120*time.Second)
	defer cancel()

	marker, err := validateBurstInputs(in)
	if err != nil {
		return result, err
	}

	if err := verifyBurstBinding(ctx, adapter, in.Binding); err != nil {
		return result, err
	}
	// Recovery is registered before preparation so partial setup is also fenced.
	defer func() { err = joinBurstCleanup(err, recoverBurstCleanup(in.Journal, adapter)) }()

	if err := adapter.Prepare(ctx, in.Journal); err != nil {
		return result, err
	}

	if err := validateBurstProfile(ctx, adapter, in.Profile); err != nil {
		return result, err
	}

	watch, err := adapter.OpenWatch(ctx)
	if err != nil {
		return result, err
	}
	defer func() { err = closeBurstWatch(watch, err) }()

	result, err = dispatchBurstStage(ctx, adapter, watch, marker, in)
	if err != nil {
		return result, err
	}

	return result, nil
}

func recoverBurstCleanup(journal ownership.Store, adapter Adapter) error {
	cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if e := journal.Recover(cleanup, adapter); e != nil {
		return fmt.Errorf("cleanup unverified: %w", e)
	}

	return nil
}

func joinBurstCleanup(err, cleanupErr error) error {
	if cleanupErr == nil {
		return err
	}

	return errors.Join(err, cleanupErr)
}

func closeBurstWatch(watch Watch, err error) error {
	if e := watch.Close(); e != nil {
		return errors.Join(err, e)
	}

	return err
}

func validateBurstInputs(in Input) (string, error) {
	if err := validateBurstPaths(in); err != nil {
		return "", err
	}

	if err := validateBurstAttemptState(in); err != nil {
		return "", err
	}

	if err := validateBurstWorkers(in); err != nil {
		return "", err
	}

	if err := validateBurstLeasePlan(in); err != nil {
		return "", err
	}

	if err := validateBurstBinding(in); err != nil {
		return "", err
	}

	if err := validateBurstJournal(in.Journal); err != nil {
		return "", err
	}

	marker := filepath.Join(in.AttemptDir, in.CellID+".started")
	if err := validateMarkerAbsent(marker); err != nil {
		return "", err
	}

	return marker, nil
}

func validateBurstPaths(in Input) error {
	if in.Lease == nil || !filepath.IsAbs(in.AttemptDir) || !filepath.IsAbs(in.Journal.Path) || in.Profile == "" ||
		in.CellID == "" ||
		filepath.Base(in.CellID) != in.CellID ||
		!json.Valid(in.MarkerDescriptor) {
		return errors.New("invalid run paths or profile")
	}

	return nil
}

func validateBurstAttemptState(in Input) error {
	if err := attempt.Validate(in.Attempt, in.PlannedCells); err != nil {
		return err
	}

	if in.Attempt.State != "started" || len(in.Attempt.Cells) != 0 {
		return errors.New("attempt is not fresh")
	}

	return nil
}

func validateBurstWorkers(in Input) error {
	if len(in.Workers) != 3 || len(in.Binding.Workers) != 3 {
		return errors.New("three frozen workers required")
	}

	names := map[string]bool{}
	for _, w := range in.Binding.Workers {
		names[w.Name] = true
	}

	for _, name := range in.Workers {
		if !names[name] {
			return errors.New("worker binding mismatch")
		}

		delete(names, name)
	}

	return nil
}

func validateBurstLeasePlan(in Input) error {
	if _, err := in.Lease.Stat(); err != nil {
		return fmt.Errorf("inherited lease: %w", err)
	}

	planned := false

	for _, id := range in.PlannedCells {
		if id == in.CellID {
			planned = true
		}
	}

	if !planned {
		return errors.New("unplanned cell")
	}

	return nil
}

func validateBurstBinding(in Input) error {
	_, hash, err := binding.Freeze(in.Binding)
	if err != nil {
		return err
	}

	if hash != in.Attempt.BindingDigest || in.Binding.DesignDigest != in.Attempt.DesignDigest {
		return errors.New("binding digest mismatch")
	}

	return nil
}

func validateBurstJournal(journal ownership.Store) error {
	records, dirty, err := journal.Read()
	if err != nil {
		return err
	}

	if dirty {
		return errors.New("journal is dirty")
	}

	for recordIndex := range records {
		r := &records[recordIndex]
		if r.Cleanup != "verified" {
			return errors.New("journal has unrestored operations")
		}
	}

	return nil
}

func validateMarkerAbsent(marker string) error {
	if _, statErr := os.Lstat(marker); statErr == nil {
		return errors.New("attempt was already dispatched")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return statErr
	}

	return nil
}

func verifyBurstBinding(ctx context.Context, adapter Adapter, expected binding.Binding) error {
	observed, err := adapter.ObservedBinding(ctx)
	if err != nil {
		return err
	}

	return binding.Check(expected, observed)
}

func validateBurstProfile(ctx context.Context, adapter Adapter, expected string) error {
	profile, err := adapter.Profile(ctx)
	if err != nil {
		return err
	}

	return placement.ValidateProfile(expected, profile)
}

func dispatchBurstStage(
	ctx context.Context,
	adapter Adapter,
	watch Watch,
	marker string,
	in Input,
) (result placement.Result, err error) {
	if err := ownership.StartMeasurement(marker, in.MarkerDescriptor); err != nil {
		return result, err
	}

	created, err := adapter.CreateOnce(ctx)
	if err != nil {
		return result, err
	}

	snapshots, full, err := watch.Observe(ctx, created)
	if err != nil {
		return result, err
	}

	result, err = placement.Watch(created, in.Workers, snapshots, full)
	if err != nil {
		return result, err
	}

	if result.Bound != 12 || result.Rejected != 3 || len(result.Latencies) != 12 {
		return result, errors.New("unexpected capacity outcome")
	}

	return result, nil
}
