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
	if err := validateRunnerRequest(ctx, adapter, req); err != nil {
		return fail, err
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

	target, evidence, runErr := createAndMeasureRunner(ctx, req, adapter, reservation)

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()

	runErr = cleanupRunner(cleanupCtx, ctx, req, adapter, reservation, runErr)
	result, evidence := buildRunnerResult(fail, target, runErr, evidence)

	return publishRunnerResult(ctx, cleanupCtx, req, adapter, reservation, result, evidence, runErr, fail)
}

func validRunnerRequestIdentity(ctx context.Context, adapter Adapter, req Request) bool {
	return ctx != nil && adapter != nil && req.RunID != "" && req.BlockID != "" && req.CellID != "" && req.Node != ""
}

func validateRunnerRequest(ctx context.Context, adapter Adapter, req Request) error {
	if !validRunnerRequestIdentity(ctx, adapter, req) {
		return errors.New("missing runner identity or adapter")
	}

	if _, ok := ctx.Deadline(); !ok {
		return errors.New("runner requires a deadline")
	}

	if !knownDesignCell(req.CellID) {
		return errors.New("unknown design cell")
	}

	return nil
}

func knownDesignCell(cellID string) bool {
	for _, c := range design.Cells() {
		if c.ID == cellID {
			return true
		}
	}

	return false
}

func createAndMeasureRunner(
	ctx context.Context,
	req Request,
	adapter Adapter,
	reservation Reservation,
) (target Target, evidence *Evidence, runErr error) {
	runErr = ctx.Err()
	if runErr == nil {
		target, runErr = adapter.Create(ctx, req, reservation)
	}

	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}

	if runErr == nil && invalidRunnerTarget(target, req) {
		runErr = errors.New("target identity mismatch")
	}

	if runErr == nil {
		evidence, runErr = measureRunnerTarget(ctx, req, adapter, reservation, target)
	}

	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}

	return target, evidence, runErr
}

func invalidRunnerTarget(target Target, req Request) bool {
	return target.UID == "" || target.Node != req.Node || target.CellID != req.CellID
}

func measureRunnerTarget(
	ctx context.Context,
	req Request,
	adapter Adapter,
	reservation Reservation,
	target Target,
) (*Evidence, error) {
	measured, e := adapter.Measure(ctx, req, reservation, target)
	if e != nil {
		return nil, e
	}

	if measured.UID != target.UID || measured.Node != target.Node || measured.CellID != target.CellID ||
		len(measured.Payload) == 0 {
		return nil, errors.New("measurement identity mismatch")
	}

	return &measured, nil
}

func cleanupRunner(
	cleanupCtx, ctx context.Context,
	req Request,
	adapter Adapter,
	reservation Reservation,
	runErr error,
) error {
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

	return runErr
}

func buildRunnerResult(fail Result, target Target, runErr error, evidence *Evidence) (Result, *Evidence) {
	result := fail

	result.TargetUID = target.UID
	if runErr == nil {
		result.Status = statusComplete
		return result, evidence
	}

	result.Failure = runErr.Error()

	return result, nil
}

func publishRunnerResult(
	ctx, cleanupCtx context.Context,
	req Request,
	adapter Adapter,
	reservation Reservation,
	result Result,
	evidence *Evidence,
	runErr error,
	fail Result,
) (Result, error) {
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
