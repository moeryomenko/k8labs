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

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-cgroup-fixture", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("root", "", "")
	inventory := f.String("inventory", "", "")
	uid := f.String("pod-uid", "", "")
	run := f.String("run-id", "", "")
	block := f.Int("block-id", 0, "")
	cell := f.String("cell-id", "", "")
	node := f.String("node", "", "")
	when := f.String("captured-at", "", "")
	scheduler := f.String("scheduler-name", "", "")
	before := f.String("before", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *root == "" || *inventory == "" || *uid == "" || *run == "" || *block < 1 || *cell == "" ||
		*node == "" ||
		*when == "" {
		return errors.New("root, inventory, pod UID, run, block, cell, node and captured-at are required")
	}
	timestamp, err := time.Parse(time.RFC3339Nano, *when)
	if err != nil {
		return err
	}
	raw, err := evidencefile.Read(*inventory, 4<<20)
	if err != nil {
		return err
	}
	targets, err := cpuobserver.ParseFixture(raw)
	if err != nil {
		return err
	}
	snapshot, err := cpuobserver.Capture(
		*root,
		cpuobserver.SnapshotIdentity{
			RunID:         *run,
			BlockID:       *block,
			CellID:        *cell,
			Node:          *node,
			PodUID:        *uid,
			CapturedAt:    timestamp,
			SchedulerName: *scheduler,
		},
		targets,
	)
	if err != nil {
		return err
	}
	return writeFixtureSnapshot(out, *before, snapshot)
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
