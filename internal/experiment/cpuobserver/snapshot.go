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
	if err := validateSnapshotIdentity(id, targets); err != nil {
		return zero, err
	}

	fd, err := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return zero, err
	}

	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()

	parameters, err := validSchedulerParameters(id.SchedulerParameters)
	if err != nil {
		return zero, err
	}

	state := newSnapshotCaptureState(id, parameters)

	for i := range targets {
		t := &targets[i]
		if t.UID != id.PodUID {
			continue
		}

		if err := state.addTarget(fd, id, t); err != nil {
			return zero, err
		}
	}

	out, err := state.finish()
	if err != nil {
		return zero, err
	}

	return out, nil
}

func validateSnapshotIdentity(id SnapshotIdentity, targets []Target) error {
	if !validSnapshotIdentityCore(id) || !validSnapshotIdentityText(id) || len(targets) > 1024 {
		return errors.New("invalid snapshot identity")
	}

	return nil
}

func validSnapshotIdentityCore(id SnapshotIdentity) bool {
	return id.RunID != "" && id.BlockID >= 1 && id.CellID != "" && id.Node != "" &&
		uidPattern.MatchString(id.PodUID) && !id.CapturedAt.IsZero()
}

func validSnapshotIdentityText(id SnapshotIdentity) bool {
	return validText(id.RunID) && validText(id.CellID) && validText(id.Node) && validText(id.SchedulerName)
}

func validSchedulerParameters(params map[string]string) (map[string]string, error) {
	parameters := map[string]string{}

	for k, v := range params {
		if !validText(k) || !validText(v) {
			return nil, errors.New("invalid scheduler metadata")
		}

		parameters[k] = v
	}

	return parameters, nil
}

type snapshotCaptureState struct {
	result                         Snapshot
	seen, paths                    map[string]bool
	scopes, leaves                 map[string]string
	qosCount, podCount, scopeCount int
	qosPath, podPath               string
	podName, namespace, qos        string
}

func newSnapshotCaptureState(id SnapshotIdentity, parameters map[string]string) *snapshotCaptureState {
	return &snapshotCaptureState{
		result: Snapshot{
			Protocol:   "cpu-limits-v1",
			CapturedAt: id.CapturedAt.UTC().Format(time.RFC3339Nano),
			RunID:      id.RunID,
			BlockID:    id.BlockID,
			CellID:     id.CellID,
			Node:       id.Node,
			PodUID:     id.PodUID,
			Scheduler:  SnapshotScheduler{Name: id.SchedulerName, Parameters: parameters},
			Levels:     []SnapshotLevel{},
		},
		seen:   map[string]bool{},
		paths:  map[string]bool{},
		scopes: map[string]string{},
		leaves: map[string]string{},
	}
}

func (s *snapshotCaptureState) addTarget(fd int, id SnapshotIdentity, t *Target) error {
	if err := validateSnapshotTarget(id, t); err != nil {
		return err
	}

	if err := s.updatePodMetadata(t); err != nil {
		return err
	}

	if s.paths[t.Path] {
		return errors.New("duplicate target path")
	}

	s.paths[t.Path] = true

	key := t.Container + "\x00" + t.Level
	if s.seen[key] {
		return errors.New("duplicate target identity")
	}

	s.seen[key] = true
	if err := s.recordLevelKey(t); err != nil {
		return err
	}

	level, e := captureLevel(fd, t)
	if e != nil {
		return e
	}

	s.result.Levels = append(s.result.Levels, level)
	if len(s.result.Levels) > 1024 {
		return errors.New("too many target levels")
	}

	return nil
}

func (s *snapshotCaptureState) updatePodMetadata(t *Target) error {
	if s.podName == "" {
		s.podName, s.namespace, s.qos = t.Pod, t.Namespace, t.QoS
		return nil
	}

	if t.Pod != s.podName || t.Namespace != s.namespace || t.QoS != s.qos {
		return errors.New("inconsistent target Pod metadata")
	}

	return nil
}

func (s *snapshotCaptureState) recordLevelKey(t *Target) error {
	switch t.Level {
	case "qos_slice":
		return s.recordQoSSlice(t)
	case "pod_slice":
		return s.recordPodSlice(t)
	case fieldContainerScope:
		return s.recordContainerScope(t)
	case "container_leaf":
		return s.recordContainerLeaf(t)
	default:
		return errors.New("unknown cgroup level")
	}
}

func (s *snapshotCaptureState) recordQoSSlice(t *Target) error {
	if t.Container != "" {
		return errors.New("invalid QoS slice identity")
	}

	s.qosCount++
	s.qosPath = t.Path

	return nil
}

func (s *snapshotCaptureState) recordPodSlice(t *Target) error {
	if t.Container != "" {
		return errors.New("invalid Pod slice identity")
	}

	s.podCount++
	s.podPath = t.Path

	return nil
}

func (s *snapshotCaptureState) recordContainerScope(t *Target) error {
	if t.Container == "" {
		return errors.New("missing container identity")
	}

	s.scopeCount++
	s.scopes[t.Container] = t.Path

	return nil
}

func (s *snapshotCaptureState) recordContainerLeaf(t *Target) error {
	if t.Container == "" {
		return errors.New("missing container identity")
	}

	s.leaves[t.Container] = t.Path

	return nil
}

func (s *snapshotCaptureState) finish() (Snapshot, error) {
	if s.qosCount != 1 || s.podCount != 1 || s.scopeCount < 1 || path.Dir(s.podPath) != s.qosPath {
		return Snapshot{}, errors.New("incomplete Pod hierarchy")
	}

	return validateSnapshotHierarchy(Snapshot{}, s.result, s.scopes, s.leaves, s.podPath)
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

	raw, err := readCaptureLevelRaw(fd)
	if err != nil {
		return zero, err
	}

	weight, err := parseSnapshotCPUWeight(raw[valueCpuWeight])
	if err != nil {
		return zero, err
	}

	period, quota, err := parseSnapshotCPUMax(raw[valueCpuMax])
	if err != nil {
		return zero, err
	}

	stats, pressure, current, peak, err := parseSnapshotCgroupContent(raw)
	if err != nil {
		return zero, err
	}

	level := buildSnapshotLevel(t, raw, weight, period, quota, stats, pressure, current, peak)

	return level, nil
}

func readCaptureLevelRaw(fd int) (map[string]string, error) {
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
			return nil, e
		}

		if !ok {
			return nil, fmt.Errorf("missing required cgroup file %s", name)
		}

		raw[name] = strings.TrimRight(value, "\n")
	}

	return raw, nil
}

func parseSnapshotCPUWeight(value string) (uint64, error) {
	weight, ok := number(value)
	if !ok || weight < 1 || weight > 10000 {
		return 0, errors.New("invalid cpu.weight")
	}

	return weight, nil
}

func parseSnapshotCPUMax(value string) (period uint64, quota *uint64, err error) {
	parts := strings.Fields(value)
	if len(parts) != 2 {
		return 0, nil, errors.New("invalid cpu.max")
	}

	period, ok := number(parts[1])
	if !ok || period == 0 {
		return 0, nil, errors.New("invalid cpu.max period")
	}

	if parts[0] != "max" {
		v, ok := number(parts[0])
		if !ok || v == 0 {
			return 0, nil, errors.New("invalid cpu.max quota")
		}

		quota = &v
	}

	return period, quota, nil
}

func parseSnapshotCgroupContent(
	raw map[string]string,
) (stats map[string]uint64, pressure collector.Pressure, current, peak uint64, err error) {
	stats, err = cgroupstats.Parse(strings.NewReader(raw[valueCpuStat]))
	if err != nil {
		return nil, collector.Pressure{}, 0, 0, err
	}

	pressure, err = parseSnapshotPressure(raw[valueCpuPressure])
	if err != nil {
		return nil, collector.Pressure{}, 0, 0, err
	}

	current, err = parseSnapshotMemoryValue(raw[valueMemoryCurrent], "invalid memory.current")
	if err != nil {
		return nil, collector.Pressure{}, 0, 0, err
	}

	peak, err = parseSnapshotMemoryValue(raw[valueMemoryPeak], "invalid memory.peak")
	if err != nil {
		return nil, collector.Pressure{}, 0, 0, err
	}

	if raw[valueCgroupType] == "" {
		return nil, collector.Pressure{}, 0, 0, errors.New("missing cgroup.type")
	}

	return stats, pressure, current, peak, nil
}

func parseSnapshotPressure(value string) (collector.Pressure, error) {
	pressure, err := collector.ParsePressure(strings.NewReader(value))
	if err != nil {
		return collector.Pressure{}, err
	}

	if pressure.Full == nil {
		return collector.Pressure{}, errors.New("missing full CPU pressure")
	}

	return pressure, nil
}

func parseSnapshotMemoryValue(value, message string) (uint64, error) {
	n, ok := number(value)
	if !ok {
		return 0, errors.New(message)
	}

	return n, nil
}

func buildSnapshotLevel(
	t *Target,
	raw map[string]string,
	weight, period uint64,
	quota *uint64,
	stats map[string]uint64,
	pressure collector.Pressure,
	current, peak uint64,
) SnapshotLevel {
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

	return level
}
