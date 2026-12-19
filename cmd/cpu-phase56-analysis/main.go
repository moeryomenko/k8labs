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

func analyzeEvidence(out io.Writer, kind, input, before, after string) error {
	raw, err := evidencefile.Read(input, 64<<20)
	if err != nil {
		return err
	}
	var report any
	switch kind {
	case "trace":
		if before == "" || after == "" {
			return errors.New("paired cgroup inputs required")
		}
		a, e := counters(before)
		if e != nil {
			return e
		}
		b, e := counters(after)
		if e != nil {
			return e
		}
		report, err = cpuhistorical.AnalyzeTrace(raw, a, b)
	case "bpf":
		report, err = cpuhistorical.AnalyzeBPFText(raw)
	case "wrk":
		report, err = cpuhistorical.ParseWRK(raw)
	case "stress":
		report, err = cpuhistorical.ParseStress(raw)
	default:
		return errors.New("kind must be trace, bpf, wrk or stress")
	}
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
