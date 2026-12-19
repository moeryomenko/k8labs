// linux-sched-metrics reduces recorded workload output without live observation.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"

	"github.com/moeryomenko/k8labs/internal/experiment/collector"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("linux-sched-metrics", flag.ContinueOnError)
	source := f.String("metric-command", "", "")
	raw := f.String("raw", "", "")
	duration := f.Float64("duration-s", math.NaN(), "")
	warmup := f.Float64("warmup-s", 0, "")

	asJSON := f.Bool("json", false, "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if *raw == "" || *source == "" || f.NArg() != 0 {
		return fmt.Errorf("metric-command and raw required")
	}

	b, err := evidencefile.Read(*raw, 16<<20)
	if err != nil {
		return err
	}

	m, err := collector.ParseMetric(*source, string(b), *duration, *warmup)
	if err != nil {
		return err
	}

	if *asJSON {
		return json.NewEncoder(out).Encode(map[string]float64{"value": m.Value})
	}

	_, err = fmt.Fprintln(out, strconv.FormatFloat(m.Value, 'g', -1, 64))

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
