package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"

	analysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

// pilotSizing reports descriptive historical calculations, never authorization.
func pilotSizing(args []string, out io.Writer) error {
	cells, output, err := readPilot(args, "pilot-sizing")
	if err != nil {
		return err
	}

	result, err := analysis.SizeUnqualifiedPilot(cells)
	if err != nil {
		return err
	}

	return writePilotJSON(out, output, result)
}

func readPilot(args []string, command string) ([]analysis.Cell, string, error) {
	f := flag.NewFlagSet(command, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	dir := f.String("evidence-dir", "", "")

	output := f.String("output", "", "")
	if err := f.Parse(args); err != nil {
		return nil, "", err
	}

	if *dir == "" || f.NArg() != 0 {
		return nil, "", errors.New(command + " requires --evidence-dir")
	}

	var data [3][]byte

	for i, name := range []string{blocksCsvFile, metricsCSVFile, cgroupsCSVFile} {
		raw, err := evidencefile.ReadBeneath(*dir, name, 64<<20)
		if err != nil {
			return nil, "", err
		}

		data[i] = raw
	}

	cells, err := analysis.JoinUnqualifiedPilot(
		bytes.NewReader(data[0]),
		bytes.NewReader(data[1]),
		bytes.NewReader(data[2]),
	)

	return cells, *output, err
}

func writePilotJSON(out io.Writer, output string, value any) error {
	if output == "" {
		return json.NewEncoder(out).Encode(value)
	}

	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}

	raw = append(raw, '\n')

	return publishFresh(output, raw)
}

func pilotAnalysis(args []string, out io.Writer) error {
	cells, output, err := readPilot(args, "pilot-analysis")
	if err != nil {
		return err
	}

	contrasts, err := analysis.AnalyzeUnqualifiedPilot(cells)
	if err != nil {
		return err
	}

	return writePilotJSON(out, output, struct {
		Status     string              `json:"status"`
		Admissible bool                `json:"admissible"`
		Phase      string              `json:"phase"`
		Cells      []analysis.Cell     `json:"cells"`
		Contrasts  []analysis.Contrast `json:"contrasts"`
	}{statusUNQUALIFIED, false, "pilot", cells, contrasts})
}
