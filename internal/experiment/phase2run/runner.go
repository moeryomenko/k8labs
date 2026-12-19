// Package phase2run collects identity-bound Phase 2 observations using an
// injected adapter. It provides no live adapter or admission qualification.
package phase2run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/cgroupstats"
)

type Identity struct {
	RunID     string `json:"run_id"`
	PodUID    string `json:"pod_uid"`
	PodName   string `json:"pod_name"`
	Node      string `json:"node"`
	Container string `json:"container"`
}
type Request struct {
	ExperimentID string   `json:"experiment_id"`
	WorkloadName string   `json:"workload_name"`
	WorkloadType string   `json:"workload_type"`
	QoS          string   `json:"qos_class"`
	Identity     Identity `json:"identity"`
}
type Snapshot struct {
	Identity  Identity         `json:"identity"`
	Timestamp string           `json:"timestamp"`
	CPUStat   string           `json:"cpu_stat"`
	CPUMax    string           `json:"cpu_max"`
	CPUWeight string           `json:"cpu_weight"`
	NodeCPU   map[string]int64 `json:"node_cpu"`
}
type Completion struct {
	ExitCode *int   `json:"exit_code"`
	Logs     string `json:"logs"`
}

func (s *Snapshot) UnmarshalJSON(raw []byte) error {
	type snapshotAlias Snapshot

	var value struct {
		*snapshotAlias
		NodeCPU map[string]*int64 `json:"node_cpu"`
	}

	value.snapshotAlias = (*snapshotAlias)(s)
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&value); err != nil {
		return err
	}

	if value.NodeCPU == nil {
		return errors.New("node counters missing")
	}

	s.NodeCPU = make(map[string]int64, len(value.NodeCPU))
	for key, number := range value.NodeCPU {
		if number == nil {
			return errors.New("null node counter")
		}

		s.NodeCPU[key] = *number
	}

	return nil
}

type Evidence struct {
	Qualification  string              `json:"qualification"`
	ExperimentID   string              `json:"experiment_id"`
	WorkloadName   string              `json:"workload_name"`
	WorkloadType   string              `json:"workload_type"`
	QoS            string              `json:"qos_class"`
	Identity       Identity            `json:"identity"`
	StartTime      string              `json:"start_time"`
	EndTime        string              `json:"end_time"`
	Duration       float64             `json:"duration_seconds"`
	BaselineCgroup map[string]string   `json:"baseline_cgroup"`
	FinalCgroup    map[string]string   `json:"final_cgroup"`
	BaselineCPU    map[string]int64    `json:"baseline_node_cpu"`
	FinalCPU       map[string]int64    `json:"final_node_cpu"`
	Samples        []map[string]string `json:"cgroup_samples"`
	ExitCode       int                 `json:"workload_exit_code"`
	Logs           string              `json:"workload_logs"`
}

// Adapter must fence the exact ownership generation before and after each
// capture. Cleanup returns true only after verified absence; implementations
// that create effects must durably journal intent before starting Begin;
// Cleanup must handle an unknown outcome when Begin returns an error.
type Adapter interface {
	Begin(context.Context, Request) error
	Fence(context.Context, Identity) error
	Capture(context.Context, Identity, int) (Snapshot, error)
	Complete(context.Context, Identity) (Completion, error)
	Cleanup(context.Context, Identity) (bool, error)
}

var safeIdentity = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{0,252}$`)

func valid(s string) bool { return safeIdentity.MatchString(s) }

func validCPU(maximum, weight string) bool {
	parts := strings.Fields(maximum)
	if len(parts) != 2 {
		return false
	}

	period, err := strconv.ParseUint(parts[1], 10, 64)
	if err != nil || period == 0 {
		return false
	}

	if parts[0] != "max" {
		quota, err := strconv.ParseUint(parts[0], 10, 64)
		if err != nil || quota == 0 {
			return false
		}
	}

	w, err := strconv.ParseUint(weight, 10, 64)

	return err == nil && w >= 1 && w <= 10000
}

// Collect returns evidence only after ordered identity checks and verified
// cleanup. Caller is responsible for a durable publication fence. Returned
// evidence is always marked unqualified and cannot authorize a live campaign.
func Collect(ctx context.Context, req Request, n int, adapter Adapter) (Evidence, error) {
	var zero Evidence
	if err := validateCollectionRequest(ctx, adapter, req, n); err != nil {
		return zero, err
	}

	if err := ctx.Err(); err != nil {
		return zero, err
	}

	state := collectionState{}

	runErr := beginCollection(ctx, req, adapter)
	if runErr == nil {
		runErr = collectCaptureSamples(ctx, req, n, adapter, &state)
	}

	var completion Completion
	if runErr == nil {
		completion, runErr = completeCollection(ctx, req, adapter)
	}

	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}

	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	runErr = cleanupCollection(cleanupCtx, ctx, req, adapter, runErr)
	if runErr != nil {
		return zero, runErr
	}

	return buildCollectionEvidence(req, completion, state.snapshots), nil
}

func validateCollectionRequest(ctx context.Context, adapter Adapter, req Request, n int) error {
	if ctx == nil || adapter == nil || n < 2 || n > 10000 {
		return errors.New("invalid collection request")
	}

	if !validCollectionLabels(req) || !validCollectionIdentity(req.Identity) {
		return errors.New("invalid collection request")
	}

	if _, ok := ctx.Deadline(); !ok {
		return errors.New("collection requires deadline")
	}

	return nil
}

func validCollectionLabels(req Request) bool {
	return valid(req.ExperimentID) && valid(req.WorkloadName) && valid(req.WorkloadType) && valid(req.QoS)
}

func validCollectionIdentity(id Identity) bool {
	return valid(id.RunID) && valid(id.PodUID) && valid(id.PodName) && valid(id.Node) && valid(id.Container)
}

func beginCollection(ctx context.Context, req Request, adapter Adapter) error {
	beginErr := adapter.Begin(ctx, req)

	var runErr error
	if beginErr != nil {
		runErr = fmt.Errorf("begin: %w", beginErr)
	}

	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}

	return runErr
}

type collectionState struct {
	snapshots   []Snapshot
	before      time.Time
	previous    map[string]uint64
	previousCPU map[string]int64
}

func collectCaptureSamples(
	ctx context.Context,
	req Request,
	n int,
	adapter Adapter,
	state *collectionState,
) error {
	for i := 0; i < n; i++ {
		if err := captureCollectionSample(ctx, req, i, adapter, state); err != nil {
			return err
		}
	}

	return nil
}

func captureCollectionSample(
	ctx context.Context,
	req Request,
	i int,
	adapter Adapter,
	state *collectionState,
) error {
	s, err := captureOneSnapshot(ctx, req, adapter, i)
	if err != nil {
		return err
	}

	at, stats, copyCPU, err := validateCapturedSample(&s, state)
	if err != nil {
		return err
	}

	return finishCapturedSample(ctx, req, adapter, state, &s, at, stats, copyCPU)
}

func captureOneSnapshot(ctx context.Context, req Request, adapter Adapter, i int) (Snapshot, error) {
	if err := adapter.Fence(ctx, req.Identity); err != nil {
		return Snapshot{}, fmt.Errorf("fence before capture: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return Snapshot{}, err
	}

	s, err := adapter.Capture(ctx, req.Identity, i)
	if err != nil {
		return Snapshot{}, err
	}

	if s.Identity != req.Identity {
		return Snapshot{}, errors.New("capture identity changed")
	}

	return s, nil
}

func validateCapturedSample(
	s *Snapshot,
	state *collectionState,
) (at time.Time, stats map[string]uint64, copyCPU map[string]int64, err error) {
	at, err = parseCaptureTimestamp(s.Timestamp, state.before)
	if err != nil {
		return time.Time{}, nil, nil, err
	}

	stats, err = parseCaptureCPUStats(s.CPUStat)
	if err != nil {
		return time.Time{}, nil, nil, err
	}

	if err := validateCounterProgress(stats, state.previous); err != nil {
		return time.Time{}, nil, nil, err
	}

	if err := validateCaptureCgroupParams(*s, state.snapshots); err != nil {
		return time.Time{}, nil, nil, err
	}

	if err := validateRequiredNodeCounters(s.NodeCPU); err != nil {
		return time.Time{}, nil, nil, err
	}

	copyCPU, err = validateAndCopyNodeCounters(state.previousCPU, s.NodeCPU)
	if err != nil {
		return time.Time{}, nil, nil, err
	}

	s.NodeCPU = copyCPU

	return at, stats, copyCPU, nil
}

func parseCaptureTimestamp(timestamp string, before time.Time) (time.Time, error) {
	at, err := time.Parse(time.RFC3339Nano, timestamp)
	if err != nil || (!before.IsZero() && !at.After(before)) {
		return time.Time{}, errors.New("capture times not strictly increasing")
	}

	return at, nil
}

func parseCaptureCPUStats(cpuStat string) (map[string]uint64, error) {
	stats, err := cgroupstats.Parse(strings.NewReader(cpuStat))
	if err != nil {
		return nil, err
	}

	if stats["nr_throttled"] > stats["nr_periods"] {
		return nil, errors.New("throttled periods exceed total")
	}

	return stats, nil
}

func validateCounterProgress(stats, previous map[string]uint64) error {
	if previous == nil {
		return nil
	}

	for key, v := range stats {
		if v < previous[key] {
			return errors.New("counter regressed")
		}
	}

	return nil
}

func validateCaptureCgroupParams(s Snapshot, snapshots []Snapshot) error {
	if !validCPU(s.CPUMax, s.CPUWeight) || len(s.NodeCPU) == 0 {
		return errors.New("missing cgroup or node evidence")
	}

	if len(snapshots) > 0 && (s.CPUMax != snapshots[0].CPUMax || s.CPUWeight != snapshots[0].CPUWeight) {
		return errors.New("cgroup parameters changed")
	}

	return nil
}

func validateRequiredNodeCounters(nodeCPU map[string]int64) error {
	for _, key := range []string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal"} {
		if _, ok := nodeCPU[key]; !ok {
			return errors.New("missing node counter")
		}
	}

	return nil
}

func validateAndCopyNodeCounters(
	previousCPU, nodeCPU map[string]int64,
) (map[string]int64, error) {
	copyCPU := make(map[string]int64, len(nodeCPU))

	var err error

	for key, value := range nodeCPU {
		if key == "" || value < 0 {
			err = errors.New("invalid node counter")
			break
		}

		if previousCPU != nil {
			old, ok := previousCPU[key]
			if !ok || value < old {
				err = errors.New("node counters changed or regressed")
				break
			}
		}

		copyCPU[key] = value
	}

	if previousCPU != nil && len(copyCPU) != len(previousCPU) {
		err = errors.New("node counter set changed")
	}

	return copyCPU, err
}

func finishCapturedSample(
	ctx context.Context,
	req Request,
	adapter Adapter,
	state *collectionState,
	s *Snapshot,
	at time.Time,
	stats map[string]uint64,
	copyCPU map[string]int64,
) error {
	if err := adapter.Fence(ctx, req.Identity); err != nil {
		return fmt.Errorf("fence after capture: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	state.before = at
	state.previous = stats
	state.previousCPU = copyCPU
	state.snapshots = append(state.snapshots, *s)

	return nil
}

func completeCollection(ctx context.Context, req Request, adapter Adapter) (Completion, error) {
	if err := adapter.Fence(ctx, req.Identity); err != nil {
		return Completion{}, err
	}

	if err := ctx.Err(); err != nil {
		return Completion{}, err
	}

	completion, runErr := adapter.Complete(ctx, req.Identity)
	if runErr != nil {
		return Completion{}, runErr
	}

	if completion.ExitCode == nil {
		return Completion{}, errors.New("completion exit code missing")
	}

	return completion, nil
}

func cleanupCollection(
	cleanupCtx, ctx context.Context,
	req Request,
	adapter Adapter,
	runErr error,
) error {
	clean, err := adapter.Cleanup(cleanupCtx, req.Identity)
	if err != nil {
		runErr = errors.Join(runErr, fmt.Errorf("cleanup: %w", err))
	} else if !clean {
		runErr = errors.Join(runErr, errors.New("cleanup not verified"))
	}

	if err := cleanupCtx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}

	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}

	return runErr
}

func buildCollectionEvidence(req Request, completion Completion, snapshots []Snapshot) Evidence {
	first, last := snapshots[0], snapshots[len(snapshots)-1]
	start, _ := time.Parse(time.RFC3339Nano, first.Timestamp)
	end, _ := time.Parse(time.RFC3339Nano, last.Timestamp)
	row := func(s *Snapshot) map[string]string {
		return map[string]string{
			"timestamp":  s.Timestamp,
			"cpu_stat":   s.CPUStat,
			"cpu_max":    s.CPUMax,
			"cpu_weight": s.CPUWeight,
		}
	}

	rows := make([]map[string]string, 0, len(snapshots))
	for i := range snapshots {
		rows = append(rows, row(&snapshots[i]))
	}

	return Evidence{
		Qualification:  "UNQUALIFIED",
		ExperimentID:   req.ExperimentID,
		WorkloadName:   req.WorkloadName,
		WorkloadType:   req.WorkloadType,
		QoS:            req.QoS,
		Identity:       req.Identity,
		StartTime:      first.Timestamp,
		EndTime:        last.Timestamp,
		Duration:       end.Sub(start).Seconds(),
		BaselineCgroup: row(&first),
		FinalCgroup:    row(&last),
		BaselineCPU:    first.NodeCPU,
		FinalCPU:       last.NodeCPU,
		Samples:        rows,
		ExitCode:       *completion.ExitCode,
		Logs:           completion.Logs,
	}
}
