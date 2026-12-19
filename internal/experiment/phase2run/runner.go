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
	if ctx == nil || adapter == nil || n < 2 || n > 10000 || !valid(req.ExperimentID) || !valid(req.WorkloadName) ||
		!valid(req.WorkloadType) ||
		!valid(req.QoS) ||
		!valid(req.Identity.RunID) ||
		!valid(req.Identity.PodUID) ||
		!valid(req.Identity.PodName) ||
		!valid(req.Identity.Node) ||
		!valid(req.Identity.Container) {
		return zero, errors.New("invalid collection request")
	}
	if _, ok := ctx.Deadline(); !ok {
		return zero, errors.New("collection requires deadline")
	}
	if err := ctx.Err(); err != nil {
		return zero, err
	}
	beginErr := adapter.Begin(ctx, req)
	var snapshots []Snapshot
	var before time.Time
	var previous map[string]uint64
	var previousCPU map[string]int64
	var runErr error
	if beginErr != nil {
		runErr = fmt.Errorf("begin: %w", beginErr)
	}
	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}
	for i := 0; i < n && runErr == nil; i++ {
		if err := adapter.Fence(ctx, req.Identity); err != nil {
			runErr = fmt.Errorf("fence before capture: %w", err)
			break
		}
		if err := ctx.Err(); err != nil {
			runErr = err
			break
		}
		s, err := adapter.Capture(ctx, req.Identity, i)
		if err != nil {
			runErr = err
			break
		}
		if s.Identity != req.Identity {
			runErr = errors.New("capture identity changed")
			break
		}
		at, err := time.Parse(time.RFC3339Nano, s.Timestamp)
		if err != nil || (!before.IsZero() && !at.After(before)) {
			runErr = errors.New("capture times not strictly increasing")
			break
		}
		stats, err := cgroupstats.Parse(strings.NewReader(s.CPUStat))
		if err != nil {
			runErr = err
			break
		}
		if stats["nr_throttled"] > stats["nr_periods"] {
			runErr = errors.New("throttled periods exceed total")
			break
		}
		if previous != nil {
			for key, v := range stats {
				if v < previous[key] {
					runErr = errors.New("counter regressed")
					break
				}
			}
		}
		if runErr != nil {
			break
		}
		if !validCPU(s.CPUMax, s.CPUWeight) || len(s.NodeCPU) == 0 {
			runErr = errors.New("missing cgroup or node evidence")
			break
		}
		if len(snapshots) > 0 && (s.CPUMax != snapshots[0].CPUMax || s.CPUWeight != snapshots[0].CPUWeight) {
			runErr = errors.New("cgroup parameters changed")
			break
		}
		for _, key := range []string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal"} {
			if _, ok := s.NodeCPU[key]; !ok {
				runErr = errors.New("missing node counter")
				break
			}
		}
		if runErr != nil {
			break
		}
		copyCPU := make(map[string]int64, len(s.NodeCPU))
		for key, value := range s.NodeCPU {
			if key == "" || value < 0 {
				runErr = errors.New("invalid node counter")
				break
			}
			if previousCPU != nil {
				old, ok := previousCPU[key]
				if !ok || value < old {
					runErr = errors.New("node counters changed or regressed")
					break
				}
			}
			copyCPU[key] = value
		}
		if previousCPU != nil && len(copyCPU) != len(previousCPU) {
			runErr = errors.New("node counter set changed")
		}
		if runErr != nil {
			break
		}
		s.NodeCPU = copyCPU
		if err := adapter.Fence(ctx, req.Identity); err != nil {
			runErr = fmt.Errorf("fence after capture: %w", err)
			break
		}
		if err := ctx.Err(); err != nil {
			runErr = err
			break
		}
		before = at
		previous = stats
		previousCPU = copyCPU
		snapshots = append(snapshots, s)
	}
	var completion Completion
	if runErr == nil {
		if err := adapter.Fence(ctx, req.Identity); err != nil {
			runErr = err
		} else if err := ctx.Err(); err != nil {
			runErr = err
		} else {
			completion, runErr = adapter.Complete(ctx, req.Identity)
			if runErr == nil && completion.ExitCode == nil {
				runErr = errors.New("completion exit code missing")
			}
		}
	}
	if err := ctx.Err(); err != nil {
		runErr = errors.Join(runErr, err)
	}
	cleanupCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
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
	if runErr != nil {
		return zero, runErr
	}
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
	}, nil
}
