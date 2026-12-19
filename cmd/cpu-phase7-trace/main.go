// Command cpu-phase7-trace reduces offline, unqualified scheduler traces.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"

	"github.com/moeryomenko/k8labs/internal/experiment/cputrace"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/phase7trace"
)

type pids []uint64

func (p *pids) String() string { return fmt.Sprint([]uint64(*p)) }
func (p *pids) Set(s string) error {
	v, err := strconv.ParseUint(s, 10, 64)
	if err != nil || v == 0 || len(*p) >= 128 {
		return errors.New("invalid PID")
	}
	for _, old := range *p {
		if old == v {
			return errors.New("duplicate PID")
		}
	}
	*p = append(*p, v)
	return nil
}

func run(args []string, out io.Writer) error {
	if len(args) == 0 || (args[0] != aggregateLabel && args[0] != eventsLabel) {
		return errors.New("choose aggregate or events with --input; events also requires --pid")
	}
	mode := args[0]
	f := flag.NewFlagSet(mode, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	input := f.String("input", "", "")
	var ids pids
	f.Var(&ids, "pid", "explicit target PID, repeatable")
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 || *input == "" || (mode == eventsLabel && len(ids) == 0) ||
		(mode == aggregateLabel && len(ids) != 0) {
		return errors.New("aggregate and events require --input; events also requires --pid")
	}
	limit := int64(4 << 20)
	if mode == eventsLabel {
		limit = 64 << 20
	}
	raw, err := evidencefile.Read(*input, limit)
	if err != nil {
		return err
	}
	var value any
	if mode == aggregateLabel {
		value, err = phase7trace.ParseAggregate(raw)
	} else {
		var events []cputrace.Event
		events, err = cputrace.ParseCSV(raw)
		if err == nil {
			value, err = cputrace.Summarize(events, ids)
		}
	}
	if err != nil {
		return err
	}
	return json.NewEncoder(out).
		Encode(map[string]any{"qualification": "UNQUALIFIED: input does not establish process identity, coverage or event loss", "mode": mode, "result": value})
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-phase7-trace:", err)
		os.Exit(1)
	}
}
