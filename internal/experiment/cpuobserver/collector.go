package cpuobserver

import (
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

type metricFamily struct{ name, help, kind string }

func readAt(root int, p string) (value string, present bool, retErr error) {
	fd, e := unix.Openat2(
		root,
		p,
		&unix.OpenHow{
			Flags:   unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		},
	)
	if errors.Is(e, unix.ENOENT) {
		return "", false, nil
	}

	if e != nil {
		return "", false, e
	}

	f := os.NewFile(uintptr(fd), p)
	defer func() { retErr = errors.Join(retErr, f.Close()) }()

	info, e := f.Stat()
	if e != nil {
		return "", false, e
	}

	if !info.Mode().IsRegular() {
		return "", false, errors.New("cgroup value is not a regular file")
	}

	raw, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if e != nil {
		return "", false, e
	}

	if len(raw) > 1<<20 {
		return "", false, errors.New("cgroup value too large")
	}

	return string(raw), true, nil
}

func number(s string) (uint64, bool) {
	if s == "" {
		return 0, false
	}

	n, e := strconv.ParseUint(strings.TrimSpace(s), 10, 64)

	return n, e == nil
}

func statMap(s string) (map[string]uint64, error) {
	m := map[string]uint64{}

	for line := range strings.SplitSeq(s, "\n") {
		v := strings.Fields(line)
		if len(v) == 0 {
			continue
		}

		if len(v) != 2 {
			return nil, errors.New("malformed cgroup statistic")
		}

		n, ok := number(v[1])
		if !ok {
			return nil, errors.New("invalid cgroup statistic")
		}

		if _, exists := m[v[0]]; exists {
			return nil, errors.New("duplicate cgroup statistic")
		}

		m[v[0]] = n
	}

	return m, nil
}
func seconds(n uint64) string  { return strconv.FormatFloat(float64(n)/1e6, 'g', 15, 64) }
func intValue(n uint64) string { return strconv.FormatUint(n, 10) }
func escaped(s string) string {
	return strings.NewReplacer("\\", "\\\\", "\n", "\\n", `"`, `\"`).Replace(s)
}

func labels(t *Target, node string) string {
	fields := []struct{ name, value string }{
		{"cell_id", t.CellID},
		{"container", t.Container},
		{"level", t.Level},
		{"namespace", t.Namespace},
		{"node", node},
		{"pod", t.Pod},
		{"pod_uid", t.UID},
		{"qos", t.QoS},
	}

	var out strings.Builder
	out.WriteByte('{')

	for i, field := range fields {
		if i > 0 {
			out.WriteByte(',')
		}

		out.WriteString(field.name)
		out.WriteString("=\"")
		out.WriteString(escaped(field.value))
		out.WriteByte('"')
	}

	out.WriteByte('}')

	return out.String()
}

// Render reads only explicit targets beneath root. Missing counters are omitted;
// errors and unsafe paths fail the whole scrape. The caller must independently
// establish target ownership, freshness and stable identity before live use.
func Render(root string, targets []Target, node string) (output string, retErr error) {
	if !validText(node) || len(targets) > 1024 {
		return "", errors.New("invalid node")
	}

	fd, e := unix.Open(root, unix.O_PATH|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if e != nil {
		return "", e
	}

	defer func() { retErr = errors.Join(retErr, unix.Close(fd)) }()

	samples := map[string][]string{}
	seen := map[string]bool{}

	for i := range targets {
		t := &targets[i]
		if e := validateTarget(t); e != nil {
			return "", e
		}

		lab := labels(t, node)
		if seen[lab] {
			return "", errors.New("duplicate metric identity")
		}

		seen[lab] = true

		values, err := collectTargetMetrics(fd, t)
		if err != nil {
			return "", err
		}

		for key, val := range values {
			samples[key] = append(samples[key], key+lab+" "+val)
		}
	}

	return formatMetricFamilies(samples), nil
}

func formatMetricFamilies(samples map[string][]string) string {
	families := []metricFamily{
		{"container_cpu_usage_seconds_total", "Cumulative CPU time used by the target cgroup.", counterLabel},
		{"container_cpu_cfs_periods_total", "Cumulative CPU quota periods for the target cgroup.", counterLabel},
		{
			"container_cpu_cfs_throttled_periods_total",
			"Cumulative throttled CPU quota periods for the target cgroup.",
			counterLabel,
		},
		{"container_cpu_cfs_throttled_seconds_total", "Cumulative CPU throttled time for the target cgroup.", counterLabel},
		{"container_memory_working_set_bytes", "Memory current minus inactive file cache for the target cgroup.", valueGauge},
		{
			"container_pressure_cpu_waiting_seconds_total",
			"Cumulative CPU pressure waiting time for the target cgroup.",
			counterLabel,
		},
		{"k8labs_cgroup_cpu_weight", "Exact cgroup v2 cpu.weight value.", valueGauge},
		{"k8labs_cgroup_cpu_max_quota", "Exact numeric cgroup v2 cpu.max quota in microseconds.", valueGauge},
		{"k8labs_cgroup_cpu_max_period", "Exact cgroup v2 cpu.max period in microseconds.", valueGauge},
		{"k8labs_cgroup_cpu_usage_seconds_total", "Exact cgroup v2 cpu.stat usage time in seconds.", counterLabel},
	}

	var out strings.Builder
	for _, family := range families {
		fmt.Fprintf(&out, "# HELP %s %s\n# TYPE %s %s\n", family.name, family.help, family.name, family.kind)
		sort.Strings(samples[family.name])

		for _, line := range samples[family.name] {
			out.WriteString(line)
			out.WriteByte('\n')
		}
	}

	return out.String()
}

func collectTargetMetrics(fd int, t *Target) (result map[string]string, retErr error) {
	targetFD, err := unix.Openat2(
		fd,
		t.Path,
		&unix.OpenHow{
			Flags:   unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC,
			Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
		},
	)
	if err != nil {
		return nil, err
	}
	defer func() { retErr = errors.Join(retErr, unix.Close(targetFD)) }()

	values := map[string]string{}
	read := func(name string) (string, bool, error) { return readAt(targetFD, name) }

	return readTargetMetrics(values, read)
}

func readTargetMetrics(
	values map[string]string,
	read func(name string) (string, bool, error),
) (map[string]string, error) {
	raw, ok, err := read(valueCpuStat)
	if err != nil {
		return nil, err
	}

	if err := collectCPUStat(values, raw, ok); err != nil {
		return nil, err
	}

	raw, ok, err = read(valueCpuWeight)
	if err != nil {
		return nil, err
	}

	if err := collectCPUWeight(values, raw, ok); err != nil {
		return nil, err
	}

	raw, ok, err = read(valueCpuMax)
	if err != nil {
		return nil, err
	}

	if err := collectCPUMax(values, raw, ok); err != nil {
		return nil, err
	}

	raw, ok, err = read(valueMemoryCurrent)
	if err != nil {
		return nil, err
	}

	if err := collectMemoryMetrics(values, read, raw, ok); err != nil {
		return nil, err
	}

	raw, ok, err = read(valueCpuPressure)
	if err != nil {
		return nil, err
	}

	return collectCPUPressure(values, raw, ok)
}

func collectCPUWeight(values map[string]string, raw string, ok bool) error {
	if ok {
		n, valid := number(raw)
		if !valid || n < 1 || n > 10000 {
			return errors.New("invalid cpu.weight")
		}

		values["k8labs_cgroup_cpu_weight"] = intValue(n)
	}

	return nil
}

func collectCPUStat(values map[string]string, raw string, ok bool) error {
	if ok {
		stat, err := statMap(raw)
		if err != nil {
			return err
		}

		if n, yes := stat["usage_usec"]; yes {
			values["container_cpu_usage_seconds_total"] = seconds(n)
			values["k8labs_cgroup_cpu_usage_seconds_total"] = seconds(n)
		}

		if n, yes := stat["nr_periods"]; yes {
			values["container_cpu_cfs_periods_total"] = intValue(n)
		}

		if n, yes := stat["nr_throttled"]; yes {
			values["container_cpu_cfs_throttled_periods_total"] = intValue(n)
		}

		if n, yes := stat["throttled_usec"]; yes {
			values["container_cpu_cfs_throttled_seconds_total"] = seconds(n)
		}
	}

	return nil
}

func collectMemoryMetrics(
	values map[string]string,
	read func(name string) (string, bool, error),
	raw string,
	ok bool,
) error {
	if ok {
		current, valid := number(raw)
		if !valid {
			return errors.New("invalid memory.current")
		}

		statRaw, exists, err := read("memory.stat")
		if err != nil {
			return err
		}

		if exists {
			m, err := statMap(statRaw)
			if err != nil {
				return err
			}

			if inactive, yes := m["inactive_file"]; yes {
				working := uint64(0)
				if current > inactive {
					working = current - inactive
				}

				values["container_memory_working_set_bytes"] = intValue(working)
			}
		}
	}

	return nil
}

func collectCPUMax(values map[string]string, raw string, ok bool) error {
	if ok {
		parts := strings.Fields(raw)
		if len(parts) != 2 {
			return errors.New("invalid cpu.max")
		}

		period, valid := number(parts[1])
		if !valid || period == 0 {
			return errors.New("invalid cpu.max period")
		}

		values["k8labs_cgroup_cpu_max_period"] = intValue(period)

		if parts[0] != "max" {
			quota, valid := number(parts[0])
			if !valid || quota == 0 {
				return errors.New("invalid cpu.max quota")
			}

			values["k8labs_cgroup_cpu_max_quota"] = intValue(quota)
		}
	}

	return nil
}

func collectCPUPressure(values map[string]string, raw string, ok bool) (map[string]string, error) {
	if ok {
		var found bool

		for line := range strings.SplitSeq(raw, "\n") {
			parts := strings.Fields(line)
			if len(parts) == 0 || parts[0] != "some" {
				continue
			}

			if found {
				return nil, errors.New("duplicate CPU pressure")
			}

			found = true
			foundTotal := false

			for _, part := range parts[1:] {
				if !strings.HasPrefix(part, "total=") {
					continue
				}

				if foundTotal {
					return nil, errors.New("duplicate pressure total")
				}

				foundTotal = true

				n, valid := number(strings.TrimPrefix(part, "total="))
				if !valid {
					return nil, errors.New("invalid pressure total")
				}

				values["container_pressure_cpu_waiting_seconds_total"] = seconds(n)
			}
		}
	}

	return values, nil
}
