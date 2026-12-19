package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"

	"github.com/moeryomenko/k8labs/internal/experiment/cpureport"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func pilotReport(args []string, out io.Writer) error {
	f := flag.NewFlagSet("pilot-report", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	path := f.String("summary-json", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *path == "" || f.NArg() != 0 {
		return errors.New("pilot-report requires --summary-json")
	}

	raw, err := evidencefile.ReadJSON(*path, 64<<20)
	if err != nil {
		return err
	}

	var p cpureport.Pilot
	if err := json.Unmarshal(raw, &p); err != nil {
		return err
	}

	report, err := cpureport.RenderPilot(p)
	if err != nil {
		return err
	}

	_, err = io.WriteString(out, report)

	return err
}
