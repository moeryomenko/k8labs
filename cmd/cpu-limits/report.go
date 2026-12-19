package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/cpureport"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type reportInputs struct {
	summary, textPath, output, gates, env, sample, figures, mapping, data string
}

func parseReportArgs(args []string) (reportInputs, error) {
	f := flag.NewFlagSet("report", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	summary := f.String("summary-json", "", "")
	textPath := f.String("summary-md", "", "")
	output := f.String("output", "", "")
	gates := f.String("gates", "", "")
	env := f.String("environment", "", "")
	sample := f.String("sample-size", "", "")
	figures := f.String("figures-dir", "", "")
	mapping := f.String("cgroup-mapping", "", "")

	data := f.String("data-path", "campaign source CSVs", "")
	if err := f.Parse(args); err != nil {
		return reportInputs{}, err
	}

	if f.NArg() != 0 || *summary == "" || *textPath == "" || *output == "" {
		return reportInputs{}, errors.New("report requires --summary-json, --summary-md and --output")
	}

	return reportInputs{
		summary:  *summary,
		textPath: *textPath,
		output:   *output,
		gates:    *gates,
		env:      *env,
		sample:   *sample,
		figures:  *figures,
		mapping:  *mapping,
		data:     *data,
	}, nil
}

func readEvidenceJSON(path string, dst any) error {
	raw, err := evidencefile.ReadJSON(path, 64<<20)
	if err != nil {
		return err
	}

	return json.Unmarshal(raw, dst)
}

func readReportSources(opts reportInputs) (cpureport.ReportSummary, []byte, error) {
	var s cpureport.ReportSummary
	if err := readEvidenceJSON(opts.summary, &s); err != nil {
		return s, nil, err
	}

	md, err := evidencefile.Read(opts.textPath, 16<<20)
	if err != nil {
		return s, nil, err
	}

	return s, md, nil
}

func reportCommand(args []string, out io.Writer) error {
	opts, err := parseReportArgs(args)
	if err != nil {
		return err
	}

	s, md, err := readReportSources(opts)
	if err != nil {
		return err
	}

	o := cpureport.ReportOptions{SummaryText: string(md), DataPath: opts.data}
	if err := loadReportEvidence(opts.gates, opts.env, opts.sample, opts.mapping, readEvidenceJSON, &o); err != nil {
		return err
	}

	if err := loadReportFigures(opts.figures, &o); err != nil {
		return err
	}

	rendered, err := cpureport.Render(s, o)
	if err != nil {
		return err
	}

	if err := publishFresh(opts.output, []byte(rendered)); err != nil {
		return err
	}

	_, err = fmt.Fprintln(out, "wrote CPU-limits report")

	return err
}

func loadReportEvidence(
	gates, env, sample, mapping string,
	readJSON func(path string, dst any) error,
	o *cpureport.ReportOptions,
) error {
	if gates != "" {
		b, err := evidencefile.Read(gates, 16<<20)
		if err != nil {
			return err
		}

		o.Gates = string(b)
	}

	if env != "" {
		if err := readJSON(env, &o.Environment); err != nil {
			return err
		}
	}

	if sample != "" {
		if err := readJSON(sample, &o.SampleSize); err != nil {
			return err
		}
	}

	if mapping != "" {
		if err := readJSON(mapping, &o.Mapping); err != nil {
			return err
		}
	}

	return nil
}

func loadReportFigures(figures string, o *cpureport.ReportOptions) error {
	if figures != "" {
		info, err := os.Lstat(figures)
		if err != nil {
			return err
		}

		if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("figures directory must be a directory")
		}

		entries, err := os.ReadDir(figures)
		if err != nil {
			return err
		}

		if len(entries) > 10000 {
			return errors.New("too many figures")
		}

		for _, entry := range entries {
			if entry.Type().IsRegular() {
				o.Figures = append(o.Figures, entry.Name())
			}
		}
	}

	return nil
}
