package cpureport

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

type workloadKey struct{ workload, policy, condition string }

func writePilotWorkloads(out *strings.Builder, cells []ReportCell) error {
	groups := groupPilotCells(cells)
	keys := sortedPilotWorkloadKeys(groups)

	out.WriteString(
		"\n## CPU use and throttling by workload and policy\n\n| workload | policy | condition | mean CPU seconds | defined throttled ratios | no-quota zero-period cases | mean throttled ratio | mean throttled seconds |\n|---|---|---|---:|---:|---:|---:|---:|\n",
	)

	if err := writePilotWorkloadUsageRows(out, keys, groups); err != nil {
		return err
	}

	out.WriteString(
		"\n## Application outcomes by workload and policy\n\n| workload | policy | condition | bogo ops/s | requests/s | p99 ms | frames/s |\n|---|---|---|---:|---:|---:|---:|\n",
	)

	return writePilotApplicationRows(out, keys, groups)
}

func groupPilotCells(cells []ReportCell) map[workloadKey][]ReportCell {
	groups := map[workloadKey][]ReportCell{}

	for _, c := range cells {
		k := workloadKey{c.Workload, c.Policy, c.Condition}
		groups[k] = append(groups[k], c)
	}

	return groups
}

func sortedPilotWorkloadKeys(groups map[workloadKey][]ReportCell) []workloadKey {
	keys := make([]workloadKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}

	sort.Slice(keys, func(i, j int) bool {
		return workloadKeyLess(keys[i], keys[j])
	})

	return keys
}

func workloadKeyLess(a, b workloadKey) bool {
	if a.workload != b.workload {
		return a.workload < b.workload
	}

	if a.policy != b.policy {
		return a.policy < b.policy
	}

	return a.condition < b.condition
}

func writePilotWorkloadUsageRows(
	out *strings.Builder,
	keys []workloadKey,
	groups map[workloadKey][]ReportCell,
) error {
	for _, k := range keys {
		cpu, ratio, throttle, noquota := collectPilotGroupSeries(groups[k])

		a, err := formatWorkloadMean(cpu)
		if err != nil {
			return err
		}

		b, err := formatWorkloadMean(ratio)
		if err != nil {
			return err
		}

		c, err := formatWorkloadMean(throttle)
		if err != nil {
			return err
		}

		fmt.Fprintf(
			out,
			"| %s | %s | %s | %s | %d/%d | %d | %s | %s |\n",
			escape(k.workload),
			escape(k.policy),
			escape(k.condition),
			a,
			len(ratio),
			len(groups[k]),
			noquota,
			b,
			c,
		)
	}

	return nil
}

func collectPilotGroupSeries(group []ReportCell) (cpu, ratio, throttle []float64, noquota int) {
	cpu, ratio, throttle = []float64{}, []float64{}, []float64{}

	for _, c := range group {
		if c.CPUUsage != nil {
			cpu = append(cpu, *c.CPUUsage)
		}

		if c.ThrottledRatio != nil {
			ratio = append(ratio, *c.ThrottledRatio)
		} else {
			var q string
			if json.Unmarshal(c.Parameters["cpu.max.quota"], &q) == nil && q == "max" {
				noquota++
			}
		}

		if c.ThrottledTime != nil {
			throttle = append(throttle, *c.ThrottledTime)
		}
	}

	return cpu, ratio, throttle, noquota
}

func writePilotApplicationRows(
	out *strings.Builder,
	keys []workloadKey,
	groups map[workloadKey][]ReportCell,
) error {
	for _, k := range keys {
		fmt.Fprintf(out, "| %s | %s | %s |", escape(k.workload), escape(k.policy), escape(k.condition))

		for _, name := range []string{"bogo_ops_per_second", "requests_per_second", "latency_p99_ms", "frames_per_second"} {
			v, err := pilotMetricMean(groups[k], name)
			if err != nil {
				return err
			}

			fmt.Fprintf(out, " %s |", v)
		}

		out.WriteByte('\n')
	}

	return nil
}

func pilotMetricMean(cells []ReportCell, name string) (string, error) {
	values := []float64{}

	for _, c := range cells {
		raw, ok := c.Metrics[name]
		if !ok || string(raw) == "null" {
			continue
		}

		var n float64
		if err := json.Unmarshal(raw, &n); err != nil {
			return "", errors.New("invalid workload metric")
		}

		values = append(values, n)
	}

	return formatWorkloadMean(values)
}

func formatWorkloadMean(values []float64) (string, error) {
	if len(values) == 0 {
		return "not recorded", nil
	}

	sum := 0.0

	for _, v := range values {
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return "", errors.New("nonfinite workload observation")
		}

		sum += v / float64(len(values))
	}

	if math.IsInf(sum, 0) || math.IsNaN(sum) {
		return "", errors.New("nonfinite workload mean")
	}

	return fmt.Sprintf("%.6f", sum), nil
}
