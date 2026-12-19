// Command cpu-phase7-incidents previews or analyzes incidents offline.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuincidents"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type incidentOptions struct {
	names, simulate, replay string
	pdb                     bool
}

func parseIncidentArgs(args []string) (incidentOptions, error) {
	f := flag.NewFlagSet("cpu-phase7-incidents", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	planFlag := f.Bool("plan", false, "print offline plan")
	names := f.String("scenarios", "spike,ramp,eviction,drain", "comma-separated scenarios")
	pdb := f.Bool("drain-pdb", false, "include drain PDB")
	simulate := f.String("simulate", "", "JSON assumptions for synthetic simulation")

	replay := f.String("replay", "", "historical incident JSON")
	if err := f.Parse(args); err != nil {
		return incidentOptions{}, err
	}

	if f.NArg() != 0 {
		return incidentOptions{}, errors.New("unexpected arguments")
	}

	choices := 0
	if *planFlag {
		choices++
	}

	if *simulate != "" {
		choices++
	}

	if *replay != "" {
		choices++
	}

	if choices != 1 {
		return incidentOptions{}, errors.New(
			"select exactly one of --plan, --simulate or --replay; live dispatch is unavailable",
		)
	}

	return incidentOptions{
		names:    *names,
		simulate: *simulate,
		replay:   *replay,
		pdb:      *pdb,
	}, nil
}

func replayIncident(opts incidentOptions) (any, error) {
	if opts.pdb || opts.names != "spike,ramp,eviction,drain" {
		return nil, errors.New("scenario flags cannot modify replay evidence")
	}

	raw, err := evidencefile.ReadJSON(opts.replay, 16<<20)
	if err != nil {
		return nil, err
	}

	return cpuincidents.Replay(raw)
}

func buildIncidentResult(opts incidentOptions) (any, error) {
	plan, err := cpuincidents.BuildPlan(strings.Split(opts.names, ","), opts.pdb)
	if err != nil {
		return nil, err
	}

	var result any = plan
	if opts.simulate == "" {
		return result, nil
	}

	raw, err := evidencefile.ReadJSON(opts.simulate, 1<<20)
	if err != nil {
		return nil, err
	}

	var assumptions cpuincidents.Assumptions

	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&assumptions); err != nil {
		return nil, err
	}

	result, err = cpuincidents.Simulate(plan, assumptions)
	if err != nil {
		return nil, err
	}

	return result, nil
}

func run(args []string, out io.Writer) error {
	opts, err := parseIncidentArgs(args)
	if err != nil {
		return err
	}

	var result any
	if opts.replay != "" {
		result, err = replayIncident(opts)
	} else {
		result, err = buildIncidentResult(opts)
	}

	if err != nil {
		return err
	}

	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")

	return enc.Encode(result)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "cpu-phase7-incidents:", err)

		os.Exit(1)
	}
}
