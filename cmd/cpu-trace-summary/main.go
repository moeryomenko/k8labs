// Command cpu-trace-summary summarizes recorded CPU-limits traces offline.
package main

import (
	"bytes"
	"compress/gzip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"unicode/utf8"

	"github.com/moeryomenko/k8labs/internal/experiment/cputrace"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type pids []uint64

func (p *pids) String() string { return fmt.Sprint([]uint64(*p)) }
func (p *pids) Set(s string) error {
	v, e := strconv.ParseUint(s, 10, 64)
	if e != nil || v == 0 {
		return errors.New("target PID must be positive")
	}

	*p = append(*p, v)

	return nil
}

type output struct {
	cputrace.Summary
	PerfLatency  []cputrace.PerfLatency  `json:"perf_latency"`
	PerfTimehist []cputrace.PerfTimehist `json:"perf_timehist"`
}

func filtered(events []cputrace.Event, targets map[uint64]bool) ([]byte, error) {
	var b bytes.Buffer

	gz := gzip.NewWriter(&b)
	csvWriter := csv.NewWriter(gz)

	columns := cputrace.Columns()
	if err := csvWriter.Write(columns); err != nil {
		return nil, err
	}

	for _, e := range events {
		if !targets[e.PID] && (e.Target == nil || !targets[*e.Target]) {
			continue
		}

		row := make([]string, len(columns))
		copy(row, e.Row)

		if err := csvWriter.Write(row); err != nil {
			return nil, err
		}
	}

	csvWriter.Flush()

	if err := csvWriter.Error(); err != nil {
		return nil, err
	}

	if err := gz.Close(); err != nil {
		return nil, err
	}

	return b.Bytes(), nil
}

func optional(path string) (string, error) {
	if path == "" {
		return "", nil
	}

	raw, err := evidencefile.Read(path, 16<<20)
	if err != nil {
		return "", err
	}

	if !utf8.Valid(raw) {
		return "", errors.New("perf input is not UTF-8")
	}

	return string(raw), nil
}

type traceSummaryOptions struct {
	trace, dest, latency, timehist string
	ids                            pids
}

func parseTraceSummaryArgs(args []string) (traceSummaryOptions, error) {
	f := flag.NewFlagSet("cpu-trace-summary", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	trace := f.String("trace-csv", "", "")
	dest := f.String("output-dir", "", "")
	latency := f.String("perf-latency", "", "")
	timehist := f.String("perf-timehist", "", "")

	var ids pids
	f.Var(&ids, "target-pid", "")

	if err := f.Parse(args); err != nil {
		return traceSummaryOptions{}, err
	}

	if f.NArg() != 0 || *trace == "" || *dest == "" || len(ids) == 0 {
		return traceSummaryOptions{}, errors.New("trace, target PID and fresh output directory required")
	}

	return traceSummaryOptions{
		trace:    *trace,
		dest:     *dest,
		latency:  *latency,
		timehist: *timehist,
		ids:      ids,
	}, nil
}

func selectTraceTargets(ids pids) map[uint64]bool {
	selected := map[uint64]bool{}
	for _, id := range ids {
		selected[id] = true
	}

	return selected
}

func buildTraceOutput(
	summary cputrace.Summary,
	selected map[uint64]bool,
	latencyPath, timehistPath string,
) (output, error) {
	latText, err := optional(latencyPath)
	if err != nil {
		return output{}, err
	}

	lat, err := cputrace.PerfLatencyRows(latText, selected)
	if err != nil {
		return output{}, err
	}

	histText, err := optional(timehistPath)
	if err != nil {
		return output{}, err
	}

	hist, err := cputrace.PerfTimehistRows(histText, selected)
	if err != nil {
		return output{}, err
	}

	return output{summary, lat, hist}, nil
}

func writeTraceSummary(
	events []cputrace.Event,
	selected map[uint64]bool,
	dest string,
	result output,
	out io.Writer,
) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}

	data = append(data, '\n')

	compressed, err := filtered(events, selected)
	if err != nil {
		return err
	}

	if err := evidencefile.PublishDir(dest, map[string][]byte{"trace-summary.json": data, "filtered-trace.csv.gz": compressed}); err != nil {
		return err
	}

	_, err = fmt.Fprintln(out, "wrote unqualified trace summary and filtered CSV")

	return err
}

func run(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "pilot" {
		return pilotCommand(args[1:], out)
	}

	opts, err := parseTraceSummaryArgs(args)
	if err != nil {
		return err
	}

	raw, err := evidencefile.Read(opts.trace, 64<<20)
	if err != nil {
		return err
	}

	events, err := cputrace.ParseCSV(raw)
	if err != nil {
		return err
	}

	summary, err := cputrace.Summarize(events, opts.ids)
	if err != nil {
		return err
	}

	selected := selectTraceTargets(opts.ids)

	result, err := buildTraceOutput(summary, selected, opts.latency, opts.timehist)
	if err != nil {
		return err
	}

	return writeTraceSummary(events, selected, opts.dest, result, out)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-trace-summary:", err)
		os.Exit(1)
	}
}
