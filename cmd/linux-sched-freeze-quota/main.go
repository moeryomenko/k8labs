// linux-sched-freeze-quota validates offline calibration rows and writes a quota record.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/freeze"
)

type canonicalFloat float64

func (v canonicalFloat) MarshalJSON() ([]byte, error) {
	s := strconv.FormatFloat(float64(v), 'f', -1, 64)
	if !strings.Contains(s, ".") {
		s += ".0"
	}

	return []byte(s), nil
}

func build(data []byte) (map[string]any, error) {
	workloads := []string{"http", "ffmpeg", "postgres", "stress-ng", "mixed-http-ffmpeg"}
	r := csv.NewReader(bytes.NewReader(data))

	header, err := r.Read()
	if err != nil {
		return nil, err
	}

	columns, err := calibrationColumns(header)
	if err != nil {
		return nil, err
	}

	rows, err := parseCalibrationRows(r, columns)
	if err != nil {
		return nil, err
	}

	if len(rows) != len(workloads) {
		return nil, fmt.Errorf("incomplete or unknown workload set")
	}

	q, err := freezeCalibrationQuotas(rows, workloads)
	if err != nil {
		return nil, err
	}

	quotas := make([]map[string]any, 0, len(q.Quotas))
	for _, v := range q.Quotas {
		quotas = append(
			quotas,
			map[string]any{
				"workload":                        v.Workload,
				"cpu_limit":                       v.CPULimit,
				"observed_throttled_period_ratio": canonicalFloat(math.RoundToEven(v.ObservedRatio*1e6) / 1e6),
			},
		)
	}

	return map[string]any{
		"schema_version":                 1,
		"kind":                           "frozen-cpu-quotas",
		"control_scheduler":              "eevdf",
		"target_throttled_period_ratio":  canonicalFloat(0.1),
		"maximum_throttled_period_ratio": canonicalFloat(0.9),
		"quotas":                         quotas,
	}, nil
}

func calibrationColumns(header []string) (map[string]int, error) {
	columns := map[string]int{}
	for i, k := range header {
		if _, exists := columns[k]; exists {
			return nil, fmt.Errorf("duplicate column %s", k)
		}

		columns[k] = i
	}

	for _, k := range []string{"workload", "cpu_limit", "throttled_period_ratio", "healthy"} {
		if _, ok := columns[k]; !ok {
			return nil, fmt.Errorf("missing column %s", k)
		}
	}

	return columns, nil
}

func parseCalibrationRows(r *csv.Reader, columns map[string]int) (map[string]freeze.Quota, error) {
	rows := map[string]freeze.Quota{}

	for {
		row, err := r.Read()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, err
		}

		name := strings.TrimSpace(row[columns["workload"]])
		if _, ok := rows[name]; ok {
			return nil, fmt.Errorf("duplicate calibration row %s", name)
		}

		quota, err := parseCalibrationQuota(columns, row, name)
		if err != nil {
			return nil, err
		}

		rows[name] = quota
	}

	return rows, nil
}

func parseCalibrationQuota(columns map[string]int, row []string, name string) (freeze.Quota, error) {
	healthy := strings.ToLower(strings.TrimSpace(row[columns["healthy"]]))
	if healthy != "true" && healthy != "yes" && healthy != "y" && healthy != "1" {
		return freeze.Quota{}, fmt.Errorf("unhealthy or invalid health: %s", name)
	}

	ratio, err := strconv.ParseFloat(strings.TrimSpace(row[columns["throttled_period_ratio"]]), 64)
	if err != nil || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
		return freeze.Quota{}, fmt.Errorf("invalid ratio: %s", name)
	}

	return freeze.Quota{
		Workload:      name,
		CPULimit:      strings.TrimSpace(row[columns["cpu_limit"]]),
		ObservedRatio: ratio,
	}, nil
}

func freezeCalibrationQuotas(rows map[string]freeze.Quota, workloads []string) (freeze.Quotas, error) {
	q := freeze.Quotas{SchemaVersion: 1, Kind: "frozen-cpu-quotas", ControlScheduler: "eevdf"}

	for _, name := range workloads {
		v, ok := rows[name]
		if !ok {
			return freeze.Quotas{}, fmt.Errorf("missing workload %s", name)
		}

		q.Quotas = append(q.Quotas, v)
	}

	if err := freeze.ValidateQuota(q); err != nil {
		return freeze.Quotas{}, err
	}

	return q, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-freeze-quota", flag.ContinueOnError)
	in := f.String("calibrations", "", "calibration CSV")
	output := f.String("output", "", "output file")

	asJSON := f.Bool("json", false, "write JSON")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *in == "" || *output == "" || f.NArg() != 0 {
		return fmt.Errorf("calibrations and output are required")
	}

	return publishQuotaPlan(out, *in, *output, *asJSON)
}

func publishQuotaPlan(out io.Writer, in, output string, asJSON bool) error {
	data, err := evidencefile.Read(in, 4<<20)
	if err != nil {
		return err
	}

	record, err := build(data)
	if err != nil {
		return err
	}

	canonical, err := json.Marshal(record)
	if err != nil {
		return err
	}

	digest := sha256.Sum256(canonical)

	var result []byte
	if asJSON {
		result, err = json.MarshalIndent(record, "", "  ")
		result = append(result, '\n')
	} else {
		result, err = yaml.Marshal(record)
	}

	if err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(output), 0o755); err != nil {
		return err
	}

	if err := evidencefile.Publish(output, result, in); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "frozen quotas: %s\nmanifest sha256: %x\n", output, digest)

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}
}
