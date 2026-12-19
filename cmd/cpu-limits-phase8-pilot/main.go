// Command cpu-limits-phase8-pilot analyzes explicitly supplied offline evidence.
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/phase8/bundle"
	"github.com/moeryomenko/k8labs/internal/phase8/pilot"
)

func run(args []string, stderr io.Writer) int {
	flags := flag.NewFlagSet("cpu-limits-phase8-pilot", flag.ContinueOnError)
	flags.SetOutput(stderr)
	input := flags.String("input", "", "offline measurement JSON")
	output := flags.String("out", "", "new report file")

	kube := flags.String("kubeconfig", "", "live dispatch is unavailable")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *input == "" || *output == "" || *kube != "" {
		_, _ = fmt.Fprintln(stderr, "explicit --input and --out are required; live pilot is not qualified")
		return 2
	}

	return analyzeAndWritePilot(stderr, *input, *output)
}

func analyzeAndWritePilot(stderr io.Writer, input, output string) int {
	data, err := evidencefile.Read(input, 1<<20)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	if _, err = bundle.Decode(data); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}

	var in pilot.OfflineInput

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err = dec.Decode(&in); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}

	report, err := pilot.AnalyzeOffline(in)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 2
	}

	encoded, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	encoded = append(encoded, '\n')

	f, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}

	_, writeErr := f.Write(encoded)

	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_, _ = fmt.Fprintln(stderr, "cannot write report:", writeErr, closeErr)
		return 1
	}

	if report.Bracket == nil {
		return 4
	}

	return 0
}
func main() { os.Exit(run(os.Args[1:], os.Stderr)) }
