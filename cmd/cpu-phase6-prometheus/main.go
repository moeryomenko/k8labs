// Command cpu-phase6-prometheus creates offline illustrative monitoring artifacts.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func artifacts() (map[string][]byte, error) {
	usage := `sum by (namespace, pod, container) (rate(container_cpu_usage_seconds_total{container!=""}[5m]))`
	throttleTime := `sum by (namespace, pod, container) (rate(container_cpu_cfs_throttled_seconds_total{container!=""}[5m]))`
	periods := `sum by (namespace, pod, container) (rate(container_cpu_cfs_periods_total{container!=""}[5m]))`
	throttled := `sum by (namespace, pod, container) (rate(container_cpu_cfs_throttled_periods_total{container!=""}[5m]))`
	ratio := `(` + throttled + `) / (` + periods + `) and on (namespace, pod, container) ((` + periods + `) > 0)`
	queries := map[string]string{
		"cpu_usage_rate":            usage,
		"throttled_seconds_rate":    throttleTime,
		"quota_periods_rate":        periods,
		"throttled_periods_rate":    throttled,
		"throttled_period_fraction": ratio,
	}
	panel := func(title, query, unit string) map[string]any {
		return map[string]any{
			"title":       title,
			"type":        "timeseries",
			"fieldConfig": map[string]any{"defaults": map[string]any{"unit": unit}},
			"targets":     []any{map[string]any{"expr": query, "legendFormat": "{{namespace}}/{{pod}} {{container}}"}},
		}
	}
	dashboard := map[string]any{
		"dashboard": map[string]any{
			"title": "CPU quota observations (illustrative)",
			"panels": []any{
				panel("CPU usage rate", usage, "cores"),
				panel("Throttled seconds rate", throttleTime, "s"),
				panel("Throttled quota period fraction", ratio, "percentunit"),
			},
		},
	}
	alert := func(name string, threshold float64) map[string]any {
		return map[string]any{
			"alert":  name,
			"expr":   fmt.Sprintf("(%s) > %.2f", ratio, threshold),
			"for":    "5m",
			"labels": map[string]string{"severity": "example"},
			"annotations": map[string]string{
				"summary":     "Illustrative quota-period alert for {{ $labels.pod }}",
				"description": "Example threshold; validate query, labels and thresholds against workload objectives before use.",
			},
		}
	}
	rules := map[string]any{
		"groups": []any{
			map[string]any{
				"name":     "example_cpu_quota",
				"interval": "30s",
				"rules":    []any{alert("ExampleQuotaPeriodsWarning", .25), alert("ExampleQuotaPeriodsHigh", .5)},
			},
		},
	}
	encode := func(v any) ([]byte, error) { raw, e := json.MarshalIndent(v, "", "  "); return append(raw, '\n'), e }

	q, e := encode(queries)
	if e != nil {
		return nil, e
	}

	d, e := encode(dashboard)
	if e != nil {
		return nil, e
	}

	r, e := encode(rules)
	if e != nil {
		return nil, e
	}

	guide := []byte(
		"# CPU quota monitoring examples\n\nThese are offline examples; no Prometheus server was contacted and no rules were installed. Validate metric availability, labels, recording intervals and alert thresholds against your own workloads before use.\n\n`promql-queries.json` includes CPU usage, throttled seconds, quota periods and the fraction of observed periods that were throttled. The fraction is emitted only where the period rate is positive; missing series are not zero. Throttled-period fraction is not the fraction of wall time spent throttled, nor a direct performance-loss or savings estimate.\n\nImport `grafana-dashboard.json` only after review. `prometheus-alerts.yaml` is JSON syntax, which is valid YAML; its thresholds are examples, not production-qualified alert policy. Correlate observations with workload latency, throughput and other context before making changes.\n",
	)

	return map[string][]byte{
		"promql-queries.json":    q,
		"grafana-dashboard.json": d,
		"prometheus-alerts.yaml": r,
		"PROMETHEUS_GUIDE.md":    guide,
	}, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase6-prometheus", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	dir := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *dir == "" {
		return errors.New("fresh output directory required")
	}

	files, err := artifacts()
	if err != nil {
		return err
	}

	if err := evidencefile.PublishDir(*dir, files); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %d illustrative monitoring artifacts\n", len(files))

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-phase6-prometheus:", err)
		os.Exit(1)
	}
}
