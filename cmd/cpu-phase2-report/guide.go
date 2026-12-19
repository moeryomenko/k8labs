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

func readGuideEvidence(path string) (guideEvidence, error) {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return guideEvidence{}, err
	}

	var row guideEvidence
	if err := json.Unmarshal(raw, &row); err != nil {
		return guideEvidence{}, fmt.Errorf("%s: %w", path, err)
	}

	if row.ID == "" || row.Workload == "" || row.QoS == "" || !validQualification(row.Qualification) {
		return guideEvidence{}, errors.New("missing evidence identity")
	}

	return row, nil
}

func loadGuideRows(dir string) ([]guideEvidence, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		return nil, err
	}

	var rows []guideEvidence

	for _, p := range paths {
		if filepath.Base(p) == summaryJsonFile {
			continue
		}

		row, err := readGuideEvidence(p)
		if err != nil {
			return nil, err
		}

		rows = append(rows, row)
	}

	if len(rows) == 0 {
		return nil, errors.New("no individual Phase 2 evidence")
	}

	return rows, nil
}

func sortGuideRows(rows []guideEvidence) {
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
}

func guideBaseColumns(r *guideEvidence) (duration, exit, rate string, err error) {
	duration, exit, rate = statusUnavailable, statusUnavailable, statusUnavailable

	if r.Duration != nil {
		if *r.Duration <= 0 {
			return "", "", "", errors.New("invalid duration")
		}

		duration = fmt.Sprintf("%.1f", *r.Duration)
	}

	if r.Exit != nil {
		exit = strconv.Itoa(*r.Exit)
	}

	if m := stress.FindStringSubmatch(r.Logs); m != nil {
		v, parseErr := strconv.ParseFloat(m[5], 64)
		if parseErr != nil {
			return "", "", "", parseErr
		}

		rate = fmt.Sprintf("%.2f", v)
	}

	return duration, exit, rate, nil
}

func guideCounterDeltas(id string, before, after map[string]uint64) (map[string]uint64, error) {
	delta := map[string]uint64{}

	for _, key := range []string{fieldNrPeriods, nrThrottledField, throttledUsecField} {
		a, aok := before[key]

		z, zok := after[key]
		if !aok || !zok || z < a {
			return nil, fmt.Errorf("%s: missing or reset %s", id, key)
		}

		delta[key] = z - a
	}

	if delta[nrThrottledField] > delta[fieldNrPeriods] {
		return nil, errors.New("throttled periods exceed total")
	}

	return delta, nil
}

func guideCgroupColumns(r *guideEvidence) (periods, throttled string, err error) {
	periods, throttled = statusUnavailable, statusUnavailable

	baseline, final, err := snapshots(
		r.BaselineCgroup,
		r.FinalCgroup,
		[]string{fieldNrPeriods, nrThrottledField, throttledUsecField},
	)
	if err != nil {
		return "", "", err
	}

	if baseline == nil || final == nil {
		return periods, throttled, nil
	}

	before, err := parseCPUStat(baseline.CPUStat)
	if err != nil {
		return "", "", err
	}

	after, err := parseCPUStat(final.CPUStat)
	if err != nil {
		return "", "", err
	}

	delta, err := guideCounterDeltas(r.ID, before, after)
	if err != nil {
		return "", "", err
	}

	periods = fmt.Sprintf("%d/%d", delta[nrThrottledField], delta[fieldNrPeriods])
	throttled = fmt.Sprintf("%.3f", float64(delta[throttledUsecField])/1e6)

	return periods, throttled, nil
}

func guide(dir string, out io.Writer) error {
	rows, err := loadGuideRows(dir)
	if err != nil {
		return err
	}

	sortGuideRows(rows)

	var b strings.Builder
	b.WriteString(
		"# Kubernetes CPU Requests and Limits: Phase 2 Guide\n\nUNQUALIFIED: inputs may include fixture replay; provenance and live admission are not established. This guide summarizes supplied experiment inputs. It does not establish a general causal effect or predict a workload’s performance. Missing observations are unavailable, not zero.\n\n## CPU controls\n\nA CPU request influences scheduling and relative CPU shares under contention. A CPU limit controls quota. Guaranteed, Burstable and BestEffort describe Kubernetes QoS classes; their behavior depends on the full Pod resource configuration.\n\n## Observed results\n\n| experiment | workload | QoS | duration (s) | exit | bogo ops/s | throttled periods | throttled time (s) |\n|---|---|---|---:|---:|---:|---:|---:|\n",
	)

	for i := range rows {
		r := &rows[i]

		duration, exit, rate, err := guideBaseColumns(r)
		if err != nil {
			return err
		}

		periods, throttled, err := guideCgroupColumns(r)
		if err != nil {
			return err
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
