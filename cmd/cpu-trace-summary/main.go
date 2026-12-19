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

func run(args []string, out io.Writer) error {
	if len(args) > 0 && args[0] == "pilot" {
		return pilotCommand(args[1:], out)
	}
	f := flag.NewFlagSet("cpu-trace-summary", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	trace := f.String("trace-csv", "", "")
	dest := f.String("output-dir", "", "")
	latency := f.String("perf-latency", "", "")
	timehist := f.String("perf-timehist", "", "")
	var ids pids
	f.Var(&ids, "target-pid", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *trace == "" || *dest == "" || len(ids) == 0 {
		return errors.New("trace, target PID and fresh output directory required")
	}
	raw, err := evidencefile.Read(*trace, 64<<20)
	if err != nil {
		return err
	}
	events, err := cputrace.ParseCSV(raw)
	if err != nil {
		return err
	}
	summary, err := cputrace.Summarize(events, ids)
	if err != nil {
		return err
	}
	selected := map[uint64]bool{}
	for _, id := range ids {
		selected[id] = true
	}
	latText, err := optional(*latency)
	if err != nil {
		return err
	}
	lat, err := cputrace.PerfLatencyRows(latText, selected)
	if err != nil {
		return err
	}
	histText, err := optional(*timehist)
	if err != nil {
		return err
	}
	hist, err := cputrace.PerfTimehistRows(histText, selected)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(output{summary, lat, hist}, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	compressed, err := filtered(events, selected)
	if err != nil {
		return err
	}
	if err := evidencefile.PublishDir(*dest, map[string][]byte{"trace-summary.json": data, "filtered-trace.csv.gz": compressed}); err != nil {
		return err
	}
	_, err = fmt.Fprintln(out, "wrote unqualified trace summary and filtered CSV")
	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-trace-summary:", err)
		os.Exit(1)
	}
}
