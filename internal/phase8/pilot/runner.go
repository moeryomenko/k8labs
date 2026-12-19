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
	if backend == nil || cell.ID == "" || cell.Mix == "" || cell.LimitMillicores < 1 || cell.RequestMillicores < 1 ||
		cell.RequestMillicores > cell.LimitMillicores {
		return result, errors.New("invalid cell or backend")
	}
	if err := validateSLO(slo, threshold); err != nil {
		return result, err
	}
	if _, ok := ctx.Deadline(); !ok {
		return result, errors.New("measurement requires a deadline")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	defer func() {
		cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		if cleanupErr := backend.Cleanup(cleanupCtx, cell); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("cleanup: %w", cleanupErr))
		}
	}()
	if err := backend.Prepare(ctx, cell); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	identity, e := backend.Ready(ctx, cell)
	if e != nil {
		return result, e
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if identity.PodName == "" || identity.PodUID == "" || identity.Node == "" ||
		identity.NodeCapacityMillicores < cell.LimitMillicores {
		return result, errors.New("invalid workload identity or node capacity")
	}
	reached, e := backend.Warm(ctx, cell, identity)
	if e != nil {
		return result, e
	}
	if !reached {
		return result, errors.New("target did not become reachable")
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	before, e := backend.Sample(ctx, identity)
	if e != nil {
		return result, e
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	load, e := backend.Load(ctx, cell, identity)
	if e != nil {
		return result, e
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	after, e := backend.Sample(ctx, identity)
	if e != nil {
		return result, e
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	cpu, e := DeriveCPUMetrics(before, after, cell.LimitMillicores)
	if e != nil {
		return result, e
	}
	obs, e := ObservationFrom(load, cpu, &reached)
	if e != nil {
		return result, e
	}
	outcome, reason, e := Verdict(obs, slo, nil, threshold)
	if e != nil {
		return result, e
	}
	return CellResult{Cell: cell, Identity: identity, Outcome: outcome, Reason: reason, Load: load, CPU: cpu}, nil
}
