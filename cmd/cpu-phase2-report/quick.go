package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type cgroup struct {
	CPUStat string `json:"cpu_stat"`
	CPUMax  string `json:"cpu_max"`
}
type quickExperiment struct {
	Qualification string            `json:"qualification"`
	Name          string            `json:"workload_name"`
	QoS           string            `json:"qos_class"`
	Workload      string            `json:"workload_type"`
	Duration      float64           `json:"duration_seconds"`
	Baseline      *cgroup           `json:"baseline_cgroup"`
	Final         *cgroup           `json:"final_cgroup"`
	Samples       []json.RawMessage `json:"cgroup_samples"`
}

func parseCPUStat(raw string) (map[string]uint64, error) {
	out := map[string]uint64{}
	for _, line := range strings.Split(raw, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) != 2 {
			return nil, errors.New("malformed cpu.stat")
		}
		if _, ok := out[fields[0]]; ok {
			return nil, errors.New("duplicate cpu.stat counter")
		}
		value, e := strconv.ParseUint(fields[1], 10, 64)
		if e != nil {
			return nil, e
		}
		out[fields[0]] = value
	}
	return out, nil
}
func quickReport(path string, out io.Writer) error {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return err
	}
	var rows []quickExperiment
	if err = json.Unmarshal(raw, &rows); err != nil {
		return err
	}
	if len(rows) == 0 {
		return errors.New("empty summary")
	}
	var b strings.Builder
	fmt.Fprintln(&b, "CPU LIMITS RESEARCH - PHASE 2 RESULTS (historical evidence)")
	fmt.Fprintln(&b, "UNQUALIFIED: inputs may include fixture replay; provenance and live admission are not established.")
	for _, row := range rows {
		if row.Name == "" || row.QoS == "" || row.Workload == "" || row.Duration <= 0 || !validQualification(row.Qualification) {
			return errors.New("missing or invalid experiment identity or duration")
		}
		fmt.Fprintf(&b, "\nExperiment: %s\n  QoS Class: %s\n  Workload Type: %s\n  Duration: %.1fs\n", row.Name, row.QoS, row.Workload, row.Duration)
		if row.Qualification != "" {
			fmt.Fprintf(&b, "  Input qualification: %s\n", row.Qualification)
		}
		if (row.Baseline == nil) != (row.Final == nil) {
			return errors.New("one-sided cgroup evidence")
		}
		if row.Baseline == nil {
			fmt.Fprintln(&b, "  Cgroup data: unavailable")
			continue
		}
		before, e := parseCPUStat(row.Baseline.CPUStat)
		if e != nil {
			return e
		}
		after, e := parseCPUStat(row.Final.CPUStat)
		if e != nil {
			return e
		}
		delta := map[string]uint64{}
		for _, key := range []string{"usage_usec", "throttled_usec", "nr_periods", "nr_throttled"} {
			a, aok := before[key]
			z, zok := after[key]
			if !aok || !zok || z < a {
				return fmt.Errorf("missing or reset counter %s", key)
			}
			delta[key] = z - a
		}
		if delta["nr_throttled"] > delta["nr_periods"] {
			return errors.New("throttled periods exceed total periods")
		}
		used := float64(delta["usage_usec"]) / 1e6
		throttled := float64(delta["throttled_usec"]) / 1e6
		fmt.Fprintf(&b, "  CPU Used: %.1fs (%.2fx vCPU equivalent)\n  Throttled: %.1fs\n", used, used/row.Duration, throttled)
		if delta["nr_periods"] == 0 {
			fmt.Fprintln(&b, "  Throttle ratio: unavailable (no periods)")
		} else {
			fmt.Fprintf(&b, "  Throttle Events: %d/%d periods (%.1f%%)\n", delta["nr_throttled"], delta["nr_periods"], 100*float64(delta["nr_throttled"])/float64(delta["nr_periods"]))
		}
		fields := strings.Fields(row.Final.CPUMax)
		if len(fields) != 2 {
			return errors.New("invalid cpu.max")
		}
		period, e := strconv.ParseUint(fields[1], 10, 64)
		if e != nil || period == 0 {
			return errors.New("invalid cpu.max period")
		}
		if fields[0] == "max" {
			fmt.Fprintln(&b, "  CPU Limit: unlimited")
		} else {
			quota, e := strconv.ParseUint(fields[0], 10, 64)
			if e != nil || quota == 0 {
				return errors.New("invalid cpu.max quota")
			}
			fmt.Fprintf(&b, "  CPU Limit: %.1f cores\n", float64(quota)/float64(period))
		}
		fmt.Fprintf(&b, "  Samples: %d\n", len(row.Samples))
	}
	n, e := io.WriteString(out, b.String())
	if e == nil && n != b.Len() {
		return io.ErrShortWrite
	}
	return e
}
func quickCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("quick", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	path := f.String("summary", "research/cpu-limits/phase2/evidence/summary.json", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	return quickReport(*path, out)
}
