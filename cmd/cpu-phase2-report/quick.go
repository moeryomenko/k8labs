package main

import (
	"bytes"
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

func (c *cgroup) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return err
	}

	stat, ok := fields["cpu_stat"]
	if !ok || bytes.Equal(bytes.TrimSpace(stat), []byte("null")) {
		return errors.New("missing cpu.stat")
	}

	if err := json.Unmarshal(stat, &c.CPUStat); err != nil {
		return err
	}

	if maximum, ok := fields["cpu_max"]; ok {
		if bytes.Equal(bytes.TrimSpace(maximum), []byte("null")) {
			return errors.New("invalid cpu.max")
		}

		if err := json.Unmarshal(maximum, &c.CPUMax); err != nil {
			return err
		}

		if c.CPUMax == "" {
			return errors.New("invalid cpu.max")
		}
	}

	return nil
}

// cgroupField distinguishes an explicit missing snapshot from an omitted key.
type cgroupField struct {
	Present bool
	Value   *cgroup
}

func (f *cgroupField) UnmarshalJSON(raw []byte) error {
	f.Present = true
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		f.Value = nil
		return nil
	}

	var value cgroup
	if err := json.Unmarshal(raw, &value); err != nil {
		return err
	}

	f.Value = &value

	return nil
}

// snapshots requires both keys and validates any independently recorded
// snapshot even when its counterpart is explicitly unavailable.
func snapshots(before, after cgroupField, required []string) (beforeSnapshot, afterSnapshot *cgroup, resultErr error) {
	if !before.Present || !after.Present {
		return nil, nil, errors.New("omitted cgroup snapshot")
	}

	for _, snapshot := range []*cgroup{before.Value, after.Value} {
		if snapshot == nil {
			continue
		}

		counters, err := parseCPUStat(snapshot.CPUStat)
		if err != nil {
			return nil, nil, err
		}

		for _, key := range required {
			if _, ok := counters[key]; !ok {
				return nil, nil, fmt.Errorf("missing counter %s", key)
			}
		}

		if snapshot.CPUMax != "" {
			if _, _, err = parseCPUMax(snapshot.CPUMax); err != nil {
				return nil, nil, err
			}
		}
	}

	return before.Value, after.Value, nil
}

func parseCPUMax(raw string) (quota *uint64, period uint64, err error) {
	fields := strings.Fields(raw)
	if len(fields) != 2 {
		return nil, 0, errors.New("invalid cpu.max")
	}

	period, err = strconv.ParseUint(fields[1], 10, 64)
	if err != nil || period == 0 {
		return nil, 0, errors.New("invalid cpu.max period")
	}

	if fields[0] == "max" {
		return nil, period, nil
	}

	value, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil || value == 0 {
		return nil, 0, errors.New("invalid cpu.max quota")
	}

	return &value, period, nil
}

type quickExperiment struct {
	Qualification string            `json:"qualification"`
	Name          string            `json:"workload_name"`
	QoS           string            `json:"qos_class"`
	Workload      string            `json:"workload_type"`
	Duration      float64           `json:"duration_seconds"`
	Baseline      cgroupField       `json:"baseline_cgroup"`
	Final         cgroupField       `json:"final_cgroup"`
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

func writeQuickRow(b *strings.Builder, row *quickExperiment) error {
	if err := writeQuickIdentity(b, row); err != nil {
		return err
	}

	baseline, final, e := snapshots(
		row.Baseline,
		row.Final,
		[]string{"usage_usec", throttledUsecField, fieldNrPeriods, nrThrottledField},
	)
	if e != nil {
		return e
	}

	if baseline == nil || final == nil {
		fmt.Fprintln(b, "  Cgroup data: unavailable")
		return nil
	}

	if err := writeCounterDeltas(b, row, baseline, final); err != nil {
		return err
	}

	fmt.Fprintf(b, "  Samples: %d\n", len(row.Samples))

	return nil
}

func quickReport(path string, out io.Writer) error {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return err
	}

	var rows []quickExperiment
	if err := json.Unmarshal(raw, &rows); err != nil {
		return err
	}

	if len(rows) == 0 {
		return errors.New("empty summary")
	}

	var b strings.Builder
	fmt.Fprintln(&b, "CPU LIMITS RESEARCH - PHASE 2 RESULTS (historical evidence)")
	fmt.Fprintln(&b, "UNQUALIFIED: inputs may include fixture replay; provenance and live admission are not established.")

	for i := range rows {
		if err := writeQuickRow(&b, &rows[i]); err != nil {
			return err
		}
	}

	n, e := io.WriteString(out, b.String())
	if e == nil && n != b.Len() {
		return io.ErrShortWrite
	}

	return e
}

func writeQuickIdentity(b *strings.Builder, row *quickExperiment) error {
	if row.Name == "" || row.QoS == "" || row.Workload == "" || row.Duration <= 0 ||
		!validQualification(row.Qualification) {
		return errors.New("missing or invalid experiment identity or duration")
	}

	fmt.Fprintf(
		b,
		"\nExperiment: %s\n  QoS Class: %s\n  Workload Type: %s\n  Duration: %.1fs\n",
		row.Name,
		row.QoS,
		row.Workload,
		row.Duration,
	)

	if row.Qualification != "" {
		fmt.Fprintf(b, "  Input qualification: %s\n", row.Qualification)
	}

	return nil
}

func writeCounterDeltas(b *strings.Builder, row *quickExperiment, baseline, final *cgroup) error {
	before, e := parseCPUStat(baseline.CPUStat)
	if e != nil {
		return e
	}

	after, e := parseCPUStat(final.CPUStat)
	if e != nil {
		return e
	}

	delta := map[string]uint64{}
	if err := collectQuickDeltas(before, after, delta); err != nil {
		return err
	}

	used := float64(delta["usage_usec"]) / 1e6
	throttled := float64(delta[throttledUsecField]) / 1e6
	fmt.Fprintf(b, "  CPU Used: %.1fs (%.2fx vCPU equivalent)\n  Throttled: %.1fs\n", used, used/row.Duration, throttled)

	if delta[fieldNrPeriods] == 0 {
		fmt.Fprintln(b, "  Throttle ratio: unavailable (no periods)")
	} else {
		fmt.Fprintf(b, "  Throttle Events: %d/%d periods (%.1f%%)\n", delta[nrThrottledField], delta[fieldNrPeriods], 100*float64(delta[nrThrottledField])/float64(delta[fieldNrPeriods]))
	}

	quota, period, e := parseCPUMax(final.CPUMax)
	if e != nil {
		return e
	}

	if quota == nil {
		fmt.Fprintln(b, "  CPU Limit: unlimited")
	} else {
		fmt.Fprintf(b, "  CPU Limit: %.1f cores\n", float64(*quota)/float64(period))
	}

	return nil
}

func collectQuickDeltas(before, after, delta map[string]uint64) error {
	for _, key := range []string{"usage_usec", throttledUsecField, fieldNrPeriods, nrThrottledField} {
		a, aok := before[key]

		z, zok := after[key]
		if !aok || !zok || z < a {
			return fmt.Errorf("missing or reset counter %s", key)
		}

		delta[key] = z - a
	}

	if delta[nrThrottledField] > delta[fieldNrPeriods] {
		return errors.New("throttled periods exceed total periods")
	}

	return nil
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
