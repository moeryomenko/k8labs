// Command cpu-cgroup-fixture reads a caller-supplied cgroup fixture hierarchy.
// A fixture inventory does not prove live Pod ownership or measurement admission.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/cpuobserver"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type fixtureArgs struct {
	root, inventory, uid, run, cell, node, when, scheduler, before string
	block                                                          int
}

func (a fixtureArgs) complete() bool {
	return a.root != "" && a.inventory != "" && a.uid != "" && a.run != "" &&
		a.block >= 1 && a.cell != "" && a.node != "" && a.when != ""
}

func parseArgs(args []string) (fixtureArgs, error) {
	f := flag.NewFlagSet("cpu-cgroup-fixture", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	var a fixtureArgs
	f.StringVar(&a.root, "root", "", "")
	f.StringVar(&a.inventory, "inventory", "", "")
	f.StringVar(&a.uid, "pod-uid", "", "")
	f.StringVar(&a.run, "run-id", "", "")
	f.IntVar(&a.block, "block-id", 0, "")
	f.StringVar(&a.cell, "cell-id", "", "")
	f.StringVar(&a.node, "node", "", "")
	f.StringVar(&a.when, "captured-at", "", "")
	f.StringVar(&a.scheduler, "scheduler-name", "", "")
	f.StringVar(&a.before, "before", "", "")

	if err := f.Parse(args); err != nil {
		return fixtureArgs{}, err
	}

	if f.NArg() != 0 || !a.complete() {
		return fixtureArgs{}, errors.New("root, inventory, pod UID, run, block, cell, node and captured-at are required")
	}

	return a, nil
}

func run(args []string, out io.Writer) error {
	a, err := parseArgs(args)
	if err != nil {
		return err
	}

	timestamp, err := time.Parse(time.RFC3339Nano, a.when)
	if err != nil {
		return err
	}

	raw, err := evidencefile.Read(a.inventory, 4<<20)
	if err != nil {
		return err
	}

	targets, err := cpuobserver.ParseFixture(raw)
	if err != nil {
		return err
	}

	snapshot, err := cpuobserver.Capture(
		a.root,
		cpuobserver.SnapshotIdentity{
			RunID:         a.run,
			BlockID:       a.block,
			CellID:        a.cell,
			Node:          a.node,
			PodUID:        a.uid,
			CapturedAt:    timestamp,
			SchedulerName: a.scheduler,
		},
		targets,
	)
	if err != nil {
		return err
	}

	return writeFixtureSnapshot(out, a.before, snapshot)
}

func writeFixtureSnapshot(out io.Writer, before string, snapshot cpuobserver.Snapshot) error {
	result := struct {
		Qualification string                     `json:"qualification"`
		Snapshot      cpuobserver.Snapshot       `json:"snapshot"`
		Deltas        []cpuobserver.CounterDelta `json:"deltas,omitempty"`
	}{Qualification: "fixture-only", Snapshot: snapshot}

	if before != "" {
		raw, err := evidencefile.ReadJSON(before, 4<<20)
		if err != nil {
			return err
		}

		var prior struct {
			Qualification string                `json:"qualification"`
			Snapshot      *cpuobserver.Snapshot `json:"snapshot"`
		}
		if err := json.Unmarshal(raw, &prior); err != nil {
			return err
		}

		if prior.Qualification != "fixture-only" || prior.Snapshot == nil {
			return errors.New("before must be a fixture-only snapshot envelope")
		}

		result.Deltas, err = cpuobserver.SnapshotDeltas(*prior.Snapshot, snapshot)
		if err != nil {
			return err
		}
	}

	return json.NewEncoder(out).Encode(result)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-cgroup-fixture:", err)
		os.Exit(1)
	}
}
