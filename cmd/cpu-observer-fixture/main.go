// Command cpu-observer-fixture renders metrics from an explicit fixture only.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuobserver"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-observer-fixture", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("root", "", "")
	inventory := f.String("inventory", "", "")

	node := f.String("node", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *root == "" || *inventory == "" || *node == "" {
		return errors.New("root, fixture inventory and node are required")
	}

	raw, err := evidencefile.Read(*inventory, 4<<20)
	if err != nil {
		return err
	}

	targets, err := cpuobserver.ParseFixture(raw)
	if err != nil {
		return err
	}

	if len(targets) == 0 {
		return errors.New("fixture has no targets")
	}

	metrics, err := cpuobserver.Render(*root, targets, *node)
	if err != nil {
		return err
	}

	_, err = io.WriteString(out, "# UNQUALIFIED FIXTURE: not live collection or admission evidence\n"+metrics)

	return err
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-observer-fixture:", err)
		os.Exit(1)
	}
}
