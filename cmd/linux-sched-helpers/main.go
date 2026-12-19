// linux-sched-helpers supplies deterministic offline runner utilities.
package main

import (
	"bytes"
	"encoding/csv"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/api/resource"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/legacyrand"
)

func run(args []string, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("subcommand required")
	}

	switch args[0] {
	case "shuffle":
		return runShuffle(args[1:], out)
	case "quota-get":
		return runQuotaGet(args[1:], out)
	case "calibration-update":
		return runCalibrationUpdate(args[1:])
	default:
		return fmt.Errorf("unknown subcommand")
	}
}

func runShuffle(args []string, out io.Writer) error {
	f := flag.NewFlagSet("shuffle", flag.ContinueOnError)
	seed := f.Int64("seed", 0, "")

	arms := f.String("arms", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}

	values := strings.Fields(*arms)
	if len(values) == 0 {
		return fmt.Errorf("no arms")
	}

	var u uint64
	if *seed < 0 {
		u = uint64(-(*seed + 1)) + 1
	} else {
		u = uint64(*seed)
	}

	rng := legacyrand.New(u)
	rng.Shuffle(len(values), func(i, j int) { values[i], values[j] = values[j], values[i] })
	_, err := fmt.Fprintln(out, strings.Join(values, " "))

	return err
}

type quotaEntry struct {
	Workload string `yaml:"workload"`
	Limit    string `yaml:"cpu_limit"`
}

type quotaRecord struct {
	Quotas []quotaEntry `yaml:"quotas"`
}

func runQuotaGet(args []string, out io.Writer) error {
	f := flag.NewFlagSet("quota-get", flag.ContinueOnError)
	path := f.String("file", "", "")

	workload := f.String("workload", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *path == "" || *workload == "" || f.NArg() != 0 {
		return fmt.Errorf("file and workload required")
	}

	data, err := evidencefile.Read(*path, 4<<20)
	if err != nil {
		return err
	}

	var rec quotaRecord
	if err := yaml.Unmarshal(data, &rec); err != nil {
		return err
	}

	found, err := findQuota(rec, *workload)
	if err != nil {
		return err
	}

	q, err := resource.ParseQuantity(found)
	if err != nil || q.Sign() <= 0 {
		return fmt.Errorf("missing or invalid quota for %s", *workload)
	}

	_, err = fmt.Fprintln(out, found)

	return err
}

func findQuota(rec quotaRecord, workload string) (string, error) {
	found := ""

	for _, q := range rec.Quotas {
		if q.Workload == workload {
			if found != "" {
				return "", fmt.Errorf("duplicate quota")
			}

			found = q.Limit
		}
	}

	return found, nil
}

func runCalibrationUpdate(args []string) error {
	f := flag.NewFlagSet("calibration-update", flag.ContinueOnError)
	path := f.String("file", "", "")
	workload := f.String("workload", "", "")
	limit := f.String("limit", "", "")

	ratio := f.String("ratio", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *path == "" || *workload == "" || f.NArg() != 0 {
		return fmt.Errorf("file and workload required")
	}

	if err := validateCalibrationLimit(*limit); err != nil {
		return err
	}

	if err := validateCalibrationRatio(*ratio); err != nil {
		return err
	}

	records, err := loadCalibrationRows(*path, *workload)
	if err != nil {
		return err
	}

	records = append(records, []string{*workload, *limit, *ratio, "true"})

	return writeCalibrationCSV(*path, records)
}

func validateCalibrationLimit(limit string) error {
	q, err := resource.ParseQuantity(limit)
	if err != nil || q.Sign() <= 0 {
		return fmt.Errorf("invalid limit")
	}

	return nil
}

func validateCalibrationRatio(ratio string) error {
	v, err := strconv.ParseFloat(ratio, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 || v > 1 {
		return fmt.Errorf("invalid ratio")
	}

	return nil
}

func loadCalibrationRows(path, workload string) ([][]string, error) {
	data, err := evidencefile.Read(path, 4<<20)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}

		return nil, err
	}

	return parseCalibrationCSV(data, workload)
}

func parseCalibrationCSV(data []byte, workload string) ([][]string, error) {
	var records [][]string

	r := csv.NewReader(bytes.NewReader(data))

	header, e := r.Read()
	if e != nil {
		return nil, e
	}

	if strings.Join(header, ",") != "workload,cpu_limit,throttled_period_ratio,healthy" {
		return nil, fmt.Errorf("invalid calibration header")
	}

	seen := map[string]bool{}

	for {
		row, e := r.Read()
		if e == io.EOF {
			break
		}

		if e != nil {
			return nil, e
		}

		if seen[row[0]] {
			return nil, fmt.Errorf("duplicate calibration")
		}

		seen[row[0]] = true
		if row[0] != workload {
			records = append(records, row)
		}
	}

	return records, nil
}

func writeCalibrationCSV(path string, records [][]string) error {
	var b bytes.Buffer

	w := csv.NewWriter(&b)

	_ = w.Write([]string{"workload", "cpu_limit", "throttled_period_ratio", "healthy"})
	for _, row := range records {
		_ = w.Write(row)
	}

	w.Flush()

	if err := w.Error(); err != nil {
		return err
	}

	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}

	return evidencefile.Publish(path, b.Bytes(), "")
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
