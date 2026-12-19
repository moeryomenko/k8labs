package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuplot"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func plotsCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("plots", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	input := f.String("input", "", "")
	summary := f.String("summary", "", "")

	dest := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || (*input == "") == (*summary == "") || *dest == "" {
		return errors.New("one summary input and a fresh output directory are required")
	}

	p := *input
	if p == "" {
		p = *summary
	}

	raw, err := evidencefile.ReadJSON(p, 32<<20)
	if err != nil {
		return err
	}

	figures, err := cpuplot.Figures(raw)
	if err != nil {
		return err
	}

	if err := evidencefile.PublishDir(*dest, figures); err != nil {
		return err
	}

	_, err = fmt.Fprintf(out, "wrote %d unqualified descriptive figures\n", len(figures))

	return err
}
