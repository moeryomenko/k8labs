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
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/matrix"
)

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("sched-core-execute", flag.ContinueOnError)
	simulate := f.Bool("simulate", false, "run with synthetic adapters")
	family := f.String("family", "", "modes or delta")
	if err := f.Parse(args); err != nil {
		return err
	}
	if !*simulate || f.NArg() != 0 {
		return errors.New("live matrix dispatch is unqualified; use --simulate")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	rows, err := matrix.Simulate(ctx, *family)
	if err != nil {
		return err
	}
	return json.NewEncoder(out).Encode(map[string]any{"scope": "synthetic", "campaign_eligible": false, "family": *family, "rows": rows})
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
