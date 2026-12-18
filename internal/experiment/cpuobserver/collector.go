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

var families = []metricFamily{{"container_cpu_usage_seconds_total", "Cumulative CPU time used by the target cgroup.", "counter"}, {"container_cpu_cfs_periods_total", "Cumulative CPU quota periods for the target cgroup.", "counter"}, {"container_cpu_cfs_throttled_periods_total", "Cumulative throttled CPU quota periods for the target cgroup.", "counter"}, {"container_cpu_cfs_throttled_seconds_total", "Cumulative CPU throttled time for the target cgroup.", "counter"}, {"container_memory_working_set_bytes", "Memory current minus inactive file cache for the target cgroup.", "gauge"}, {"container_pressure_cpu_waiting_seconds_total", "Cumulative CPU pressure waiting time for the target cgroup.", "counter"}, {"k8labs_cgroup_cpu_weight", "Exact cgroup v2 cpu.weight value.", "gauge"}, {"k8labs_cgroup_cpu_max_quota", "Exact numeric cgroup v2 cpu.max quota in microseconds.", "gauge"}, {"k8labs_cgroup_cpu_max_period", "Exact cgroup v2 cpu.max period in microseconds.", "gauge"}, {"k8labs_cgroup_cpu_usage_seconds_total", "Exact cgroup v2 cpu.stat usage time in seconds.", "counter"}}

func readAt(root int, p string) (value string, present bool, retErr error) {
	fd, e := unix.Openat2(root, p, &unix.OpenHow{Flags: unix.O_RDONLY | unix.O_NONBLOCK | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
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
	for _, line := range strings.Split(s, "\n") {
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
func labels(t Target, node string) string {
	return fmt.Sprintf(`{cell_id="%s",container="%s",level="%s",namespace="%s",node="%s",pod="%s",pod_uid="%s",qos="%s"}`, escaped(t.CellID), escaped(t.Container), escaped(t.Level), escaped(t.Namespace), escaped(node), escaped(t.Pod), escaped(t.UID), escaped(t.QoS))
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
	for _, t := range targets {
		if e = validateTarget(t); e != nil {
			return "", e
		}
		lab := labels(t, node)
		if seen[lab] {
			return "", errors.New("duplicate metric identity")
		}
		seen[lab] = true
		values, err := func() (result map[string]string, retErr error) {
			targetFD, err := unix.Openat2(fd, t.Path, &unix.OpenHow{Flags: unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC, Resolve: unix.RESOLVE_BENEATH | unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS})
			if err != nil {
				return nil, err
			}
			defer func() { retErr = errors.Join(retErr, unix.Close(targetFD)) }()
			values := map[string]string{}
			read := func(name string) (string, bool, error) { return readAt(targetFD, name) }
			raw, ok, err := read("cpu.stat")
			if err != nil {
				return nil, err
			}
			if ok {
				stat, err := statMap(raw)
				if err != nil {
					return nil, err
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
			raw, ok, err = read("cpu.weight")
			if err != nil {
				return nil, err
			}
			if ok {
				n, valid := number(raw)
				if !valid || n < 1 || n > 10000 {
					return nil, errors.New("invalid cpu.weight")
				}
				values["k8labs_cgroup_cpu_weight"] = intValue(n)
			}
			raw, ok, err = read("cpu.max")
			if err != nil {
				return nil, err
			}
			if ok {
				parts := strings.Fields(raw)
				if len(parts) != 2 {
					return nil, errors.New("invalid cpu.max")
				}
				period, valid := number(parts[1])
				if !valid || period == 0 {
					return nil, errors.New("invalid cpu.max period")
				}
				values["k8labs_cgroup_cpu_max_period"] = intValue(period)
				if parts[0] != "max" {
					quota, valid := number(parts[0])
					if !valid || quota == 0 {
						return nil, errors.New("invalid cpu.max quota")
					}
					values["k8labs_cgroup_cpu_max_quota"] = intValue(quota)
				}
			}
			raw, ok, err = read("memory.current")
			if err != nil {
				return nil, err
			}
			if ok {
				current, valid := number(raw)
				if !valid {
					return nil, errors.New("invalid memory.current")
				}
				statRaw, exists, err := read("memory.stat")
				if err != nil {
					return nil, err
				}
				if exists {
					m, err := statMap(statRaw)
					if err != nil {
						return nil, err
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
			raw, ok, err = read("cpu.pressure")
			if err != nil {
				return nil, err
			}
			if ok {
				var found bool
				for _, line := range strings.Split(raw, "\n") {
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
						if strings.HasPrefix(part, "total=") {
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
			}
			return values, nil
		}()
		if err != nil {
			return "", err
		}
		for key, val := range values {
			samples[key] = append(samples[key], key+lab+" "+val)
		}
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
	return out.String(), nil
}
