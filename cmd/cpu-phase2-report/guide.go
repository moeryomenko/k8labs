package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"html"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type guideEvidence struct {
	evidence
	BaselineCgroup cgroupField `json:"baseline_cgroup"`
	FinalCgroup    cgroupField `json:"final_cgroup"`
}

func md(s string) string {
	s = html.EscapeString(s)
	return strings.NewReplacer("\\", "\\\\", "|", "\\|", "[", "\\[", "]", "\\]", "(", "\\(", ")", "\\)", "!", "\\!", "`", "\\`", "\n", " ", "\r", " ").
		Replace(s)
}

func guide(dir string, out io.Writer) error {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return err
	}
	var rows []guideEvidence
	for _, p := range paths {
		if filepath.Base(p) == summaryJsonFile {
			continue
		}
		raw, e := evidencefile.ReadJSON(p, 8<<20)
		if e != nil {
			return e
		}
		var row guideEvidence
		if e = json.Unmarshal(raw, &row); e != nil {
			return fmt.Errorf("%s: %w", p, e)
		}
		if row.ID == "" || row.Workload == "" || row.QoS == "" || !validQualification(row.Qualification) {
			return errors.New("missing evidence identity")
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 {
		return errors.New("no individual Phase 2 evidence")
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Workload != b.Workload {
			return a.Workload < b.Workload
		}
		if a.QoS != b.QoS {
			return a.QoS < b.QoS
		}
		return a.ID < b.ID
	})
	var b strings.Builder
	b.WriteString(
		"# Kubernetes CPU Requests and Limits: Phase 2 Guide\n\nUNQUALIFIED: inputs may include fixture replay; provenance and live admission are not established. This guide summarizes supplied experiment inputs. It does not establish a general causal effect or predict a workload’s performance. Missing observations are unavailable, not zero.\n\n## CPU controls\n\nA CPU request influences scheduling and relative CPU shares under contention. A CPU limit controls quota. Guaranteed, Burstable and BestEffort describe Kubernetes QoS classes; their behavior depends on the full Pod resource configuration.\n\n## Observed results\n\n| experiment | workload | QoS | duration (s) | exit | bogo ops/s | throttled periods | throttled time (s) |\n|---|---|---|---:|---:|---:|---:|---:|\n",
	)
	for i := range rows {
		r := &rows[i]
		duration, exit, rate, periods, throttled := statusUnavailable, statusUnavailable, statusUnavailable, statusUnavailable, statusUnavailable
		if r.Duration != nil {
			if *r.Duration <= 0 {
				return errors.New("invalid duration")
			}
			duration = fmt.Sprintf("%.1f", *r.Duration)
		}
		if r.Exit != nil {
			exit = strconv.Itoa(*r.Exit)
		}
		if m := stress.FindStringSubmatch(r.Logs); m != nil {
			v, e := strconv.ParseFloat(m[5], 64)
			if e != nil {
				return e
			}
			rate = fmt.Sprintf("%.2f", v)
		}
		baseline, final, e := snapshots(
			r.BaselineCgroup,
			r.FinalCgroup,
			[]string{fieldNrPeriods, nrThrottledField, throttledUsecField},
		)
		if e != nil {
			return e
		}
		if baseline != nil && final != nil {
			before, e := parseCPUStat(baseline.CPUStat)
			if e != nil {
				return e
			}
			after, e := parseCPUStat(final.CPUStat)
			if e != nil {
				return e
			}
			delta := map[string]uint64{}
			for _, key := range []string{fieldNrPeriods, nrThrottledField, throttledUsecField} {
				a, aok := before[key]
				z, zok := after[key]
				if !aok || !zok || z < a {
					return fmt.Errorf("%s: missing or reset %s", r.ID, key)
				}
				delta[key] = z - a
			}
			if delta[nrThrottledField] > delta[fieldNrPeriods] {
				return errors.New("throttled periods exceed total")
			}
			periods = fmt.Sprintf("%d/%d", delta[nrThrottledField], delta[fieldNrPeriods])
			throttled = fmt.Sprintf("%.3f", float64(delta[throttledUsecField])/1e6)
		}
		fmt.Fprintf(
			&b,
			"| %s | %s | %s | %s | %s | %s | %s | %s |\n",
			md(r.ID),
			md(r.Workload),
			md(r.QoS),
			duration,
			exit,
			rate,
			periods,
			throttled,
		)
	}
	b.WriteString(
		"\n## Interpreting the evidence\n\nThrottled periods and throttled time are distinct quantities. Compare matched workloads and measurement windows, inspect exit status and missing data, and retain the original evidence with any derived result. A zero-period interval does not establish that a workload had no CPU limit.\n\n## Resource configuration\n\nKubernetes schedules Pods using requests. CPU limits are enforced through quota; omitting a limit allows use of available CPU but does not reserve it. The Pod QoS class depends on the CPU and memory requests and limits of its containers, not CPU settings alone. For example, a container can state a request and limit as follows:\n\n```yaml\nresources:\n  requests:\n    cpu: 250m\n  limits:\n    cpu: 500m\n```\n\nChoose values from measurements for the workload, rather than treating this example as a recommendation. Review all containers and memory settings when selecting a QoS class.\n\n## Debugging and operational guidance\n\nMeasure representative workloads before choosing requests and limits. Check CPU usage, latency, throughput and quota throttling together; review memory, node capacity and application objectives as well. Inspect the cgroup `cpu.max`, `cpu.weight` and `cpu.stat` values at the actual enforcement level. Confirm the Pod and container identities and compare counter deltas over a known interval. Validate any change in a controlled environment and monitor the resulting workload. Cluster administrators should also review quotas, placement and competing demand. These historical observations do not replace a current workload-specific assessment.\n",
	)
	n, e := io.WriteString(out, b.String())
	if e == nil && n != b.Len() {
		return io.ErrShortWrite
	}
	return e
}

func guideCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("guide", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("evidence-dir", "research/cpu-limits/phase2/evidence", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}
	return guide(*dir, out)
}
