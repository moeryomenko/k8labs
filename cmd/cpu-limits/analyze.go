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

func analyzeCommand(args []string, out io.Writer) error {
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
		return err
	}
	if f.NArg() != 0 || *blocks == "" || *metrics == "" || *cgroups == "" || *dest == "" {
		return errors.New("analyze requires --blocks, --metrics, --cgroups and --output-dir")
	}
	if *phase != "pilot" && *phase != "confirmatory" {
		return errors.New("unsupported phase")
	}
	var inputs [3][]byte
	for i, path := range []string{*blocks, *metrics, *cgroups} {
		b, err := evidencefile.Read(path, 64<<20)
		if err != nil {
			return err
		}
		inputs[i] = b
	}
	readers := func() (io.Reader, io.Reader, io.Reader) {
		return bytes.NewReader(inputs[0]), bytes.NewReader(inputs[1]), bytes.NewReader(inputs[2])
	}
	b, m, c := readers()
	var cells []analysis.Cell
	var contrasts []analysis.Contrast
	var err error
	if *synthetic {
		if *phase != "confirmatory" {
			return errors.New("synthetic analysis currently requires confirmatory phase")
		}
		cells, err = analysis.JoinPhase(b, m, c, *phase)
		if err == nil {
			contrasts, err = analysis.Analyze(cells)
		}
	} else {
		cells, err = analysis.JoinUnqualifiedPhase(b, m, c, *phase)
		if err == nil {
			contrasts, err = analysis.AnalyzeUnqualifiedPhase(cells, *phase)
		}
	}
	if err != nil {
		return err
	}
	var value any
	if *synthetic {
		value = analysis.ExportSummary(cells, contrasts)
	} else {
		value = struct {
			Protocol   string              `json:"protocol"`
			Status     string              `json:"status"`
			Admissible bool                `json:"admissible"`
			Phase      string              `json:"phase"`
			Cells      []analysis.Cell     `json:"cells"`
			Contrasts  []analysis.Contrast `json:"contrasts"`
		}{"cpu-limits-v1", statusUNQUALIFIED, false, *phase, cells, contrasts}
	}
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	var summary map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &summary); err != nil {
		return err
	}
	if *trace != "" {
		if err := attachTrace(*trace, cells, summary); err != nil {
			return err
		}
	}
	raw, err := json.MarshalIndent(summary, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	var csv bytes.Buffer
	if *synthetic {
		err = analysis.WriteSummaryCSV(&csv, cells)
	} else {
		err = analysis.WriteUnqualifiedSummaryCSV(&csv, cells)
	}
	if err != nil {
		return err
	}
	var model cpureport.ReportSummary
	if err := json.Unmarshal(raw, &model); err != nil {
		return err
	}
	md, err := cpureport.Render(model, cpureport.ReportOptions{DataPath: *blocks})
	if err != nil {
		return err
	}
	if err := evidencefile.PublishDir(*dest, map[string][]byte{"summary.json": raw, "summary.csv": csv.Bytes(), "summary.md": []byte(md)}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "wrote %d unqualified cell summaries\n", len(cells))
	return err
}
