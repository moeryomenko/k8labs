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
	if in.Lease == nil || !filepath.IsAbs(in.AttemptDir) || !filepath.IsAbs(in.Journal.Path) || in.Profile == "" ||
		in.CellID == "" ||
		filepath.Base(in.CellID) != in.CellID ||
		!json.Valid(in.MarkerDescriptor) {
		return result, errors.New("invalid run paths or profile")
	}
	if err := attempt.Validate(in.Attempt, in.PlannedCells); err != nil {
		return result, err
	}
	if in.Attempt.State != "started" || len(in.Attempt.Cells) != 0 {
		return result, errors.New("attempt is not fresh")
	}
	if len(in.Workers) != 3 || len(in.Binding.Workers) != 3 {
		return result, errors.New("three frozen workers required")
	}
	names := map[string]bool{}
	for _, w := range in.Binding.Workers {
		names[w.Name] = true
	}
	for _, name := range in.Workers {
		if !names[name] {
			return result, errors.New("worker binding mismatch")
		}
		delete(names, name)
	}
	if _, err = in.Lease.Stat(); err != nil {
		return result, fmt.Errorf("inherited lease: %w", err)
	}
	planned := false
	for _, id := range in.PlannedCells {
		if id == in.CellID {
			planned = true
		}
	}
	if !planned {
		return result, errors.New("unplanned cell")
	}
	_, hash, e := binding.Freeze(in.Binding)
	if e != nil {
		return result, e
	}
	if hash != in.Attempt.BindingDigest || in.Binding.DesignDigest != in.Attempt.DesignDigest {
		return result, errors.New("binding digest mismatch")
	}
	records, dirty, e := in.Journal.Read()
	if e != nil {
		return result, e
	}
	if dirty {
		return result, errors.New("journal is dirty")
	}
	for recordIndex := range records {
		r := &records[recordIndex]
		if r.Cleanup != "verified" {
			return result, errors.New("journal has unrestored operations")
		}
	}
	marker := filepath.Join(in.AttemptDir, in.CellID+".started")
	if _, statErr := os.Lstat(marker); statErr == nil {
		return result, errors.New("attempt was already dispatched")
	} else if !errors.Is(statErr, os.ErrNotExist) {
		return result, statErr
	}
	observed, e := adapter.ObservedBinding(ctx)
	if e != nil {
		return result, e
	}
	if e := binding.Check(in.Binding, observed); e != nil {
		return result, e
	}
	// Recovery is registered before preparation so partial setup is also fenced.
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if e := in.Journal.Recover(cleanup, adapter); e != nil {
			err = errors.Join(err, fmt.Errorf("cleanup unverified: %w", e))
		}
	}()
	if err := adapter.Prepare(ctx, in.Journal); err != nil {
		return result, err
	}
	profile, e := adapter.Profile(ctx)
	if e != nil {
		return result, e
	}
	if e := placement.ValidateProfile(in.Profile, profile); e != nil {
		return result, e
	}
	watch, e := adapter.OpenWatch(ctx)
	if e != nil {
		return result, e
	}
	defer func() {
		if e := watch.Close(); e != nil {
			err = errors.Join(err, e)
		}
	}()
	if e := ownership.StartMeasurement(marker, in.MarkerDescriptor); e != nil {
		return result, e
	}
	created, e := adapter.CreateOnce(ctx)
	if e != nil {
		return result, e
	}
	snapshots, full, e := watch.Observe(ctx, created)
	if e != nil {
		return result, e
	}
	result, e = placement.Watch(created, in.Workers, snapshots, full)
	if e != nil {
		return result, e
	}
	if result.Bound != 12 || result.Rejected != 3 || len(result.Latencies) != 12 {
		return result, errors.New("unexpected capacity outcome")
	}
	return result, nil
}
