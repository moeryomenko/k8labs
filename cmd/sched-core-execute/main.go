// sched-core-execute runs scheduling matrices only against simulated adapters.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/matrix"
)

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("sched-core-execute", flag.ContinueOnError)
	simulate := f.Bool("simulate", false, "run with synthetic adapters")
	family := f.String("family", "", "modes or delta")
	scenarioNames := f.String("scenarios", "", "comma-separated scenarios")
	modeNames := f.String("modes", "", "comma-separated modes")
	arm := f.String("arm", "custom-gov", "delta arm")
	block := f.String("block", "01", "delta block")
	reps := f.Int("reps", 1, "synthetic repetitions (maximum 10)")

	seed := f.Int64("seed", 20261024, "ordering seed")
	if err := f.Parse(args); err != nil {
		return err
	}

	if !*simulate || f.NArg() != 0 {
		return errors.New("live matrix dispatch is unqualified; use --simulate")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	split := func(v string) []string {
		if v == "" {
			return nil
		}

		return strings.Split(v, ",")
	}

	rows, err := matrix.SimulateSelected(
		ctx,
		matrix.Selection{
			Family:    *family,
			Scenarios: split(*scenarioNames),
			Modes:     split(*modeNames),
			Arm:       *arm,
			Block:     *block,
			Reps:      *reps,
			Seed:      *seed,
		},
	)
	if err != nil {
		return err
	}

	return json.NewEncoder(out).
		Encode(map[string]any{"scope": "synthetic", "campaign_eligible": false, "family": *family, "synthetic_window_s": 0.001, "rows": rows})
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}

		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
