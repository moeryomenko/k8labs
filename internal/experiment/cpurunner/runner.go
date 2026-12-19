// Package cpurunner coordinates an injected CPU-limits cell adapter.
// This package supplies no live adapter and does not qualify measurements.
package cpurunner

import (
	"context"
	"errors"
	"fmt"
	"time"

	design "github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

type (
	Request     struct{ RunID, BlockID, CellID, Node string }
	Reservation struct{ ID string }
	Target      struct{ UID, Node, CellID string }
	Evidence    struct {
		UID, Node, CellID string
		Payload           []byte
	}
)

type Result struct {
	Status        string
	Qualification string
	TargetUID     string
	Failure       string
}

// Adapter must durably reserve and record the intended effect before Create.
// Cleanup must fence and read back absence of all owned effects, including when
// Create returns an error after an unknown outcome. Publish writes final status
// only after cleanup has been checked. All methods must honor their context;
// Publish must condition its durable commit on that context remaining valid.
type Adapter interface {
	Preflight(context.Context, Request) error
	Reserve(context.Context, Request) (Reservation, error)
	Create(context.Context, Request, Reservation) (Target, error)
	Measure(context.Context, Request, Reservation, Target) (Evidence, error)
	Cleanup(context.Context, Request, Reservation) (bool, error)
	Publish(context.Context, Request, Reservation, Result, *Evidence) error
}

// Run is a coordination primitive. Adapter evidence and reservation semantics
// are external obligations, and success is always explicitly unqualified.
func Run(ctx context.Context, req Request, adapter Adapter) (Result, error) {
	return run(ctx, req, adapter, 10*time.Second)
}

func run(ctx context.Context, req Request, adapter Adapter, cleanupTimeout time.Duration) (Result, error) {
	fail := Result{Status: "failed", Qualification: "unqualified"}
	if ctx == nil || adapter == nil || req.RunID == "" || req.BlockID == "" || req.CellID == "" || req.Node == "" {
		return fail, errors.New("missing runner identity or adapter")
	}
	if _, ok := ctx.Deadline(); !ok {
		return fail, errors.New("runner requires a deadline")
	}
	known := false
	for _, c := range design.Cells() {
		if c.ID == req.CellID {
			known = true
			break
		}
	}
	if !known {
		return fail, errors.New("unknown design cell")
	}
	if err := ctx.Err(); err != nil {
		return fail, err
	}
	if err := adapter.Preflight(ctx, req); err != nil {
		return fail, fmt.Errorf("preflight: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return fail, err
	}
	reservation, err := adapter.Reserve(ctx, req)
	if err != nil {
		return fail, fmt.Errorf("reserve: %w", err)
	}
	if reservation.ID == "" {
		return fail, errors.New("empty reservation")
	}
	var target Target
	runErr := ctx.Err()
	if runErr == nil {
		target, runErr = adapter.Create(ctx, req, reservation)
	}
	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}
	if runErr == nil && (target.UID == "" || target.Node != req.Node || target.CellID != req.CellID) {
		runErr = errors.New("target identity mismatch")
	}
	var evidence *Evidence
	if runErr == nil {
		measured, e := adapter.Measure(ctx, req, reservation, target)
		switch {
		case e != nil:
			runErr = e
		case measured.UID != target.UID || measured.Node != target.Node || measured.CellID != target.CellID || len(measured.Payload) == 0:
			runErr = errors.New("measurement identity mismatch")
		default:
			evidence = &measured
		}
	}
	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	cleaned, cleanupErr := adapter.Cleanup(cleanupCtx, req, reservation)
	if cleanupErr != nil {
		runErr = errors.Join(runErr, fmt.Errorf("cleanup: %w", cleanupErr))
	} else if !cleaned {
		runErr = errors.Join(runErr, errors.New("cleanup not verified"))
	}
	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}
	if err := cleanupCtx.Err(); err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("cleanup deadline: %w", err))
	}
	result := fail
	result.TargetUID = target.UID
	if runErr == nil {
		result.Status = statusComplete
	} else {
		result.Failure = runErr.Error()
		evidence = nil
	}
	publishCtx := cleanupCtx
	if runErr == nil {
		deadline, _ := cleanupCtx.Deadline()
		var cancelPublish context.CancelFunc
		publishCtx, cancelPublish = context.WithDeadline(ctx, deadline)
		defer cancelPublish()
	}
	if err := adapter.Publish(publishCtx, req, reservation, result, evidence); err != nil {
		return fail, errors.Join(runErr, fmt.Errorf("publish: %w", err))
	}
	if err := cleanupCtx.Err(); err != nil {
		return fail, errors.Join(runErr, err)
	}
	if err := ctx.Err(); err != nil {
		return fail, errors.Join(runErr, err)
	}
	return result, runErr
}
