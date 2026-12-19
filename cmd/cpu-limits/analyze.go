package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	analysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
	"github.com/moeryomenko/k8labs/internal/experiment/cpureport"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type analyzeOptions struct {
	phase, blocks, metrics, cgroups, dest, trace string
	synthetic                                    bool
}

type unqualifiedAnalysis struct {
	Protocol   string              `json:"protocol"`
	Status     string              `json:"status"`
	Admissible bool                `json:"admissible"`
	Phase      string              `json:"phase"`
	Cells      []analysis.Cell     `json:"cells"`
	Contrasts  []analysis.Contrast `json:"contrasts"`
}

func parseAnalyzeArgs(args []string) (analyzeOptions, error) {
	f := flag.NewFlagSet("analyze", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	phase := f.String("phase", "confirmatory", "")
	blocks := f.String("blocks", "", "")
	metrics := f.String("metrics", "", "")
	cgroups := f.String("cgroups", "", "")
	dest := f.String("output-dir", "", "")
	synthetic := f.Bool(modeSynthetic, false, "")

	trace := f.String("trace-rows", "", "")
	if err := f.Parse(args); err != nil {
		return analyzeOptions{}, err
	}

	if f.NArg() != 0 || *blocks == "" || *metrics == "" || *cgroups == "" || *dest == "" {
		return analyzeOptions{}, errors.New("analyze requires --blocks, --metrics, --cgroups and --output-dir")
	}

	if *phase != "pilot" && *phase != "confirmatory" {
		return analyzeOptions{}, errors.New("unsupported phase")
	}

	return analyzeOptions{
		phase:     *phase,
		blocks:    *blocks,
		metrics:   *metrics,
		cgroups:   *cgroups,
		dest:      *dest,
		trace:     *trace,
		synthetic: *synthetic,
	}, nil
}

func readAnalyzeInputs(blocks, metrics, cgroups string) ([3][]byte, error) {
	var inputs [3][]byte

	for i, path := range []string{blocks, metrics, cgroups} {
		b, err := evidencefile.Read(path, 64<<20)
		if err != nil {
			return inputs, err
		}

		inputs[i] = b
	}

	return inputs, nil
}

func analyzeInputs(inputs [3][]byte, phase string, synthetic bool) ([]analysis.Cell, []analysis.Contrast, error) {
	b, m, c := bytes.NewReader(inputs[0]), bytes.NewReader(inputs[1]), bytes.NewReader(inputs[2])

	if synthetic {
		if phase != "confirmatory" {
			return nil, nil, errors.New("synthetic analysis currently requires confirmatory phase")
		}

		cells, err := analysis.JoinPhase(b, m, c, phase)
		if err != nil {
			return nil, nil, err
		}

		contrasts, err := analysis.Analyze(cells)
		if err != nil {
			return nil, nil, err
		}

		return cells, contrasts, nil
	}

	cells, err := analysis.JoinUnqualifiedPhase(b, m, c, phase)
	if err != nil {
		return nil, nil, err
	}

	contrasts, err := analysis.AnalyzeUnqualifiedPhase(cells, phase)
	if err != nil {
		return nil, nil, err
	}

	return cells, contrasts, nil
}

func encodeAnalysisSummary(value any, trace string, cells []analysis.Cell) ([]byte, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}

	var summary map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &summary); err != nil {
		return nil, err
	}

	if trace != "" {
		if err := attachTrace(trace, cells, summary); err != nil {
			return nil, err
		}
	}

	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(raw, '\n'), nil
}

func writeAnalysisCSV(cells []analysis.Cell, synthetic bool) ([]byte, error) {
	var (
		csv bytes.Buffer
		err error
	)
	if synthetic {
		err = analysis.WriteSummaryCSV(&csv, cells)
	} else {
		err = analysis.WriteUnqualifiedSummaryCSV(&csv, cells)
	}

	if err != nil {
		return nil, err
	}

	return csv.Bytes(), nil
}

func publishAnalysis(dest, blocks string, raw, csv []byte) error {
	var model cpureport.ReportSummary
	if err := json.Unmarshal(raw, &model); err != nil {
		return err
	}

	md, err := cpureport.Render(model, cpureport.ReportOptions{DataPath: blocks})
	if err != nil {
		return err
	}

	return evidencefile.PublishDir(dest, map[string][]byte{
		"summary.json": raw,
		"summary.csv":  csv,
		"summary.md":   []byte(md),
	})
}

func analyzeCommand(args []string, out io.Writer) error {
	opts, err := parseAnalyzeArgs(args)
	if err != nil {
		return err
	}

	inputs, err := readAnalyzeInputs(opts.blocks, opts.metrics, opts.cgroups)
	if err != nil {
		return err
	}

	cells, contrasts, err := analyzeInputs(inputs, opts.phase, opts.synthetic)
	if err != nil {
		return err
	}

	var value any
	if opts.synthetic {
		value = analysis.ExportSummary(cells, contrasts)
	} else {
		value = unqualifiedAnalysis{"cpu-limits-v1", statusUNQUALIFIED, false, opts.phase, cells, contrasts}
	}

	raw, err := encodeAnalysisSummary(value, opts.trace, cells)
	if err != nil {
		return err
	}

	csv, err := writeAnalysisCSV(cells, opts.synthetic)
	if err != nil {
		return err
	}

	if err := publishAnalysis(opts.dest, opts.blocks, raw, csv); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %d unqualified cell summaries\n", len(cells))

	return err
}
