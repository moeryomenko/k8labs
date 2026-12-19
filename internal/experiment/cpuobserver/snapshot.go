package cpuobserver

import (
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/cgroupstats"
	"github.com/moeryomenko/k8labs/internal/experiment/collector"
)

// SnapshotIdentity binds a captured hierarchy to caller-observed run metadata.
type SnapshotIdentity struct {
	RunID                string
	BlockID              int
	CellID, Node, PodUID string
	CapturedAt           time.Time
	SchedulerName        string
	SchedulerParameters  map[string]string
}
type Snapshot struct {
	Protocol   string            `json:"protocol"`
	CapturedAt string            `json:"captured_at"`
	RunID      string            `json:"run_id"`
	BlockID    int               `json:"block_id"`
	CellID     string            `json:"cell_id"`
	Node       string            `json:"node"`
	PodUID     string            `json:"pod_uid"`
	Scheduler  SnapshotScheduler `json:"scheduler"`
	Levels     []SnapshotLevel   `json:"levels"`
}
type SnapshotScheduler struct {
	Name       string            `json:"name"`
	Parameters map[string]string `json:"parameters"`
}
type SnapshotLevel struct {
	Kind        string            `json:"kind"`
	Path        string            `json:"path"`
	ScopeType   string            `json:"scope_type,omitempty"`
	CPUWeight   uint64            `json:"cpu_weight"`
	CPUQuota    *uint64           `json:"cpu_max_quota_us"`
	CPUPeriod   uint64            `json:"cpu_max_period_us"`
	CPUStat     map[string]uint64 `json:"cpu_stat"`
	CPUPressure map[string]uint64 `json:"cpu_pressure"`
	Memory      map[string]uint64 `json:"memory"`
	CgroupType  string            `json:"cgroup_type"`
	Controllers string            `json:"cgroup_controllers"`
	Raw         map[string]string `json:"raw"`
}

// Capture reads every required value for the explicitly supplied UID hierarchy.
// This does not establish a consistent kernel snapshot, identity continuity,
// caller ownership or measurement admission; callers must verify those.
func Capture(root string, id SnapshotIdentity, targets []Target) (output Snapshot, retErr error) {
	var zero Snapshot
	if id.RunID == "" || id.BlockID < 1 || id.CellID == "" || id.Node == "" || !uidPattern.MatchString(id.PodUID) ||
		id.CapturedAt.IsZero() ||
		!validText(id.RunID) ||
		!validText(id.CellID) ||
		!validText(id.Node) ||
		!validText(id.SchedulerName) ||
		len(targets) > 1024 {
		return zero, errors.New("invalid snapshot identity")
	}
	fd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return zero, err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()
	parameters := map[string]string{}
	for k, v := range id.SchedulerParameters {
		if !validText(k) || !validText(v) {
			return zero, errors.New("invalid scheduler metadata")
		}
		parameters[k] = v
	}
	result := Snapshot{
		Protocol:   "cpu-limits-v1",
		CapturedAt: id.CapturedAt.UTC().Format(time.RFC3339Nano),
		RunID:      id.RunID,
		BlockID:    id.BlockID,
		CellID:     id.CellID,
		Node:       id.Node,
		PodUID:     id.PodUID,
		Scheduler:  SnapshotScheduler{Name: id.SchedulerName, Parameters: parameters},
		Levels:     []SnapshotLevel{},
	}
	seen := map[string]bool{}
	paths := map[string]bool{}
	scopes, leaves := map[string]string{}, map[string]string{}
	qosCount, podCount, scopeCount := 0, 0, 0
	var qosPath, podPath, podName, namespace, qos string
	for i := range targets {
		t := &targets[i]
		if t.UID != id.PodUID {
			continue
		}
		if err := validateSnapshotTarget(id, t); err != nil {
			return zero, err
		}
		if podName == "" {
			podName, namespace, qos = t.Pod, t.Namespace, t.QoS
		} else if t.Pod != podName || t.Namespace != namespace || t.QoS != qos {
			return zero, errors.New("inconsistent target Pod metadata")
		}
		if paths[t.Path] {
			return zero, errors.New("duplicate target path")
		}
		paths[t.Path] = true
		key := t.Container + "\x00" + t.Level
		if seen[key] {
			return zero, errors.New("duplicate target identity")
		}
		seen[key] = true
		switch t.Level {
		case "qos_slice":
			if t.Container != "" {
				return zero, errors.New("invalid QoS slice identity")
			}
			qosCount++
			qosPath = t.Path
		case "pod_slice":
			if t.Container != "" {
				return zero, errors.New("invalid Pod slice identity")
			}
			podCount++
			podPath = t.Path
		case fieldContainerScope:
			if t.Container == "" {
				return zero, errors.New("missing container identity")
			}
			scopeCount++
			scopes[t.Container] = t.Path
		case "container_leaf":
			if t.Container == "" {
				return zero, errors.New("missing container identity")
			}
			leaves[t.Container] = t.Path
		default:
			return zero, errors.New("unknown cgroup level")
		}
		level, e := captureLevel(fd, t)
		if e != nil {
			return zero, e
		}
		result.Levels = append(result.Levels, level)
		if len(result.Levels) > 1024 {
			return zero, errors.New("too many target levels")
		}
	}
	if qosCount != 1 || podCount != 1 || scopeCount < 1 || path.Dir(podPath) != qosPath {
		return zero, errors.New("incomplete Pod hierarchy")
	}
	return validateSnapshotHierarchy(zero, result, scopes, leaves, podPath)
}

func validateSnapshotTarget(id SnapshotIdentity, t *Target) error {
	if err := validateTarget(t); err != nil {
		return err
	}
	if t.CellID != id.CellID {
		return errors.New("target cell mismatch")
	}
	if t.Pod == "" || t.Namespace == "" || t.QoS == "" {
		return errors.New("missing target Pod metadata")
	}
	return nil
}

func validateSnapshotHierarchy(
	zero, result Snapshot,
	scopes, leaves map[string]string,
	podPath string,
) (Snapshot, error) {
	for name, scope := range scopes {
		if path.Dir(scope) != podPath {
			return zero, errors.New("container scope outside Pod hierarchy")
		}
		if leaf, ok := leaves[name]; ok && path.Dir(leaf) != scope {
			return zero, errors.New("container leaf outside scope")
		}
	}
	for name := range leaves {
		if _, ok := scopes[name]; !ok {
			return zero, errors.New("container leaf lacks scope")
		}
	}
	return result, nil
}

func captureLevel(root int, t *Target) (output SnapshotLevel, retErr error) {
	var zero SnapshotLevel
	fd, err := unix.Openat2(
		root,
		t.Path,
		&unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		},
	)
	if err != nil {
		return zero, err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()
	raw := map[string]string{}
	snapshotFiles := []string{
		valueCpuWeight,
		valueCpuMax,
		valueCpuStat,
		valueCpuPressure,
		valueMemoryCurrent,
		valueMemoryPeak,
		valueCgroupType,
		valueCgroupControllers,
	}
	for _, name := range snapshotFiles {
		value, ok, e := readAt(fd, name)
		if e != nil {
			return zero, e
		}
		if !ok {
			return zero, fmt.Errorf("missing required cgroup file %s", name)
		}
		raw[name] = strings.TrimRight(value, "\n")
	}
	weight, ok := number(raw[valueCpuWeight])
	if !ok || weight < 1 || weight > 10000 {
		return zero, errors.New("invalid cpu.weight")
	}
	parts := strings.Fields(raw[valueCpuMax])
	if len(parts) != 2 {
		return zero, errors.New("invalid cpu.max")
	}
	period, ok := number(parts[1])
	if !ok || period == 0 {
		return zero, errors.New("invalid cpu.max period")
	}
	var quota *uint64
	if parts[0] != "max" {
		v, ok := number(parts[0])
		if !ok || v == 0 {
			return zero, errors.New("invalid cpu.max quota")
		}
		quota = &v
	}
	stats, err := cgroupstats.Parse(strings.NewReader(raw[valueCpuStat]))
	if err != nil {
		return zero, err
	}
	pressure, err := collector.ParsePressure(strings.NewReader(raw[valueCpuPressure]))
	if err != nil {
		return zero, err
	}
	if pressure.Full == nil {
		return zero, errors.New("missing full CPU pressure")
	}
	current, ok := number(raw[valueMemoryCurrent])
	if !ok {
		return zero, errors.New("invalid memory.current")
	}
	peak, ok := number(raw[valueMemoryPeak])
	if !ok {
		return zero, errors.New("invalid memory.peak")
	}
	if raw[valueCgroupType] == "" {
		return zero, errors.New("missing cgroup.type")
	}
	level := SnapshotLevel{
		Kind:      t.Level,
		Path:      t.Path,
		CPUWeight: weight,
		CPUQuota:  quota,
		CPUPeriod: period,
		CPUStat:   stats,
		CPUPressure: map[string]uint64{
			"some_total_usec": pressure.Some.TotalUsec,
			"full_total_usec": pressure.Full.TotalUsec,
		},
		Memory:      map[string]uint64{"current_bytes": current, "peak_bytes": peak},
		CgroupType:  raw[valueCgroupType],
		Controllers: raw[valueCgroupControllers],
		Raw:         raw,
	}
	if t.Level == fieldContainerScope {
		level.ScopeType = "systemd"
		if strings.HasPrefix(path.Base(t.Path), "crio-") {
			level.ScopeType = "crio"
		}
	}
	return level, nil
}
