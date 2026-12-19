// Command cpu-phase45-plan previews historical workload configurations.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuhistorical"
)

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase45-plan", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	kind := f.String("workload", "phase4", "phase4, phase5-nginx, phase5-stress or phase6-nginx")
	manifest := f.String("manifest", "", "render one named historical workload")

	asset := f.String("asset", "", "render nginx-config or wrk-script")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}

	if *asset != "" {
		if *manifest != "" {
			return errors.New("asset and manifest are mutually exclusive")
		}

		var data string

		switch *asset {
		case "nginx-config":
			data = cpuhistorical.NginxConfig
		case "wrk-script":
			data = cpuhistorical.WRKScript
		default:
			return errors.New("unknown asset")
		}

		_, err := io.WriteString(out, data)

		return err
	}

	if *manifest != "" {
		data, err := cpuhistorical.RenderManifest(*kind, *manifest)
		if err != nil {
			return err
		}

		_, err = io.WriteString(out, data)

		return err
	}

	plan, err := cpuhistorical.PlanWorkloads(*kind)
	if err != nil {
		return err
	}

	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")

	return enc.Encode(plan)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "cpu-phase45-plan:", err)

		os.Exit(1)
	}
}
