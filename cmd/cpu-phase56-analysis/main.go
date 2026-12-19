// Command cpu-phase56-analysis summarizes explicit offline legacy evidence.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuhistorical"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func counters(path string) (map[string]uint64, error) {
	raw, err := evidencefile.ReadJSON(path, 1<<20)
	if err != nil {
		return nil, err
	}

	var data map[string]uint64
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}

	if data == nil {
		return nil, errors.New("missing cgroup counters")
	}

	return data, nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase56-analysis", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	kind := f.String("kind", "", "trace, bpf, wrk or stress")
	input := f.String("input", "", "recorded input")
	before := f.String("before", "", "before cpu.stat JSON")

	after := f.String("after", "", "after cpu.stat JSON")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *input == "" {
		return errors.New("kind and input required")
	}

	return analyzeEvidence(out, *kind, *input, *before, *after)
}

func analyzeTraceEvidence(raw []byte, before, after string) (any, error) {
	if before == "" || after == "" {
		return nil, errors.New("paired cgroup inputs required")
	}

	a, err := counters(before)
	if err != nil {
		return nil, err
	}

	b, err := counters(after)
	if err != nil {
		return nil, err
	}

	return cpuhistorical.AnalyzeTrace(raw, a, b)
}

func analyzeHistorical(kind string, raw []byte, before, after string) (any, error) {
	switch kind {
	case "trace":
		return analyzeTraceEvidence(raw, before, after)
	case "bpf":
		return cpuhistorical.AnalyzeBPFText(raw)
	case "wrk":
		return cpuhistorical.ParseWRK(raw)
	case "stress":
		return cpuhistorical.ParseStress(raw)
	default:
		return nil, errors.New("kind must be trace, bpf, wrk or stress")
	}
}

func analyzeEvidence(out io.Writer, kind, input, before, after string) error {
	raw, err := evidencefile.Read(input, 64<<20)
	if err != nil {
		return err
	}

	report, err := analyzeHistorical(kind, raw, before, after)
	if err != nil {
		return err
	}

	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")

	return enc.Encode(report)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "cpu-phase56-analysis:", err)

		os.Exit(1)
	}
}
