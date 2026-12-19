package pilot

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

// CellBackend is an injected, ownership-aware adapter. No live adapter is
// registered here. Prepare must record attempted resources before creating
// them, so Cleanup can safely reconcile an uncertain create.
type CellBackend interface {
	Prepare(context.Context, Cell) error
	Ready(context.Context, Cell) (Identity, error)
	Warm(context.Context, Cell, Identity) (bool, error)
	Sample(context.Context, Identity) (CgroupSample, error)
	Load(context.Context, Cell, Identity) (LoadReport, error)
	Cleanup(context.Context, Cell) error
}
type Cell struct {
	ID                                 string
	LimitMillicores, RequestMillicores int
	Mix                                string
}
type Identity struct {
	PodName, PodUID, Node  string
	NodeCapacityMillicores int
}
type CellResult struct {
	Cell     Cell
	Identity Identity
	Outcome  phase8.Outcome
	Reason   string
	Load     LoadReport
	CPU      CPUMetrics
}

// Measure performs one attempt only. It requires a deadline and always runs
// bounded cleanup after Prepare was attempted, even if cancellation occurs.
func Measure(
	ctx context.Context,
	backend CellBackend,
	cell Cell,
	slo SLO,
	threshold float64,
) (result CellResult, err error) {
	if err := validateMeasureInputs(ctx, backend, cell, slo, threshold); err != nil {
		return result, err
	}
	defer func() { err = cleanupMeasure(ctx, backend, cell, err) }()

	identity, reached, err := establishCell(ctx, backend, cell)
	if err != nil {
		return result, err
	}

	before, load, after, err := sampleCell(ctx, backend, cell, identity)
	if err != nil {
		return result, err
	}

	cpu, err := DeriveCPUMetrics(before, after, cell.LimitMillicores)
	if err != nil {
		return result, err
	}

	obs, err := ObservationFrom(load, cpu, &reached)
	if err != nil {
		return result, err
	}

	outcome, reason, err := Verdict(obs, slo, nil, threshold)
	if err != nil {
		return result, err
	}

	return CellResult{Cell: cell, Identity: identity, Outcome: outcome, Reason: reason, Load: load, CPU: cpu}, nil
}

func validateMeasureInputs(ctx context.Context, backend CellBackend, cell Cell, slo SLO, threshold float64) error {
	if backend == nil || cell.ID == "" || cell.Mix == "" || cell.LimitMillicores < 1 || cell.RequestMillicores < 1 ||
		cell.RequestMillicores > cell.LimitMillicores {
		return errors.New("invalid cell or backend")
	}

	if err := validateSLO(slo, threshold); err != nil {
		return err
	}

	if _, ok := ctx.Deadline(); !ok {
		return errors.New("measurement requires a deadline")
	}

	return ctx.Err()
}

func cleanupMeasure(ctx context.Context, backend CellBackend, cell Cell, err error) error {
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	if cleanupErr := backend.Cleanup(cleanupCtx, cell); cleanupErr != nil {
		return errors.Join(err, fmt.Errorf("cleanup: %w", cleanupErr))
	}

	return err
}

func establishCell(ctx context.Context, backend CellBackend, cell Cell) (Identity, bool, error) {
	if err := backend.Prepare(ctx, cell); err != nil {
		return Identity{}, false, err
	}

	if err := ctx.Err(); err != nil {
		return Identity{}, false, err
	}

	identity, err := backend.Ready(ctx, cell)
	if err != nil {
		return Identity{}, false, err
	}

	if err := ctx.Err(); err != nil {
		return Identity{}, false, err
	}

	if invalidWorkloadIdentity(identity, cell) {
		return Identity{}, false, errors.New("invalid workload identity or node capacity")
	}

	reached, err := backend.Warm(ctx, cell, identity)
	if err != nil {
		return Identity{}, false, err
	}

	if !reached {
		return Identity{}, false, errors.New("target did not become reachable")
	}

	if err := ctx.Err(); err != nil {
		return Identity{}, false, err
	}

	return identity, reached, nil
}

func invalidWorkloadIdentity(identity Identity, cell Cell) bool {
	return identity.PodName == "" || identity.PodUID == "" || identity.Node == "" ||
		identity.NodeCapacityMillicores < cell.LimitMillicores
}

func sampleCell(
	ctx context.Context,
	backend CellBackend,
	cell Cell,
	identity Identity,
) (before CgroupSample, load LoadReport, after CgroupSample, err error) {
	before, err = backend.Sample(ctx, identity)
	if err != nil {
		return CgroupSample{}, LoadReport{}, CgroupSample{}, err
	}

	if err := ctx.Err(); err != nil {
		return CgroupSample{}, LoadReport{}, CgroupSample{}, err
	}

	load, err = backend.Load(ctx, cell, identity)
	if err != nil {
		return CgroupSample{}, LoadReport{}, CgroupSample{}, err
	}

	if err := ctx.Err(); err != nil {
		return CgroupSample{}, LoadReport{}, CgroupSample{}, err
	}

	after, err = backend.Sample(ctx, identity)
	if err != nil {
		return CgroupSample{}, LoadReport{}, CgroupSample{}, err
	}

	return before, load, after, ctx.Err()
}
