package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
	"github.com/moeryomenko/k8labs/internal/experiment/phase2run"
)

type replayFixture struct {
	Qualification string               `json:"qualification"`
	Request       phase2run.Request    `json:"request"`
	Snapshots     []phase2run.Snapshot `json:"snapshots"`
	Completion    phase2run.Completion `json:"completion"`
}
type replayAdapter struct{ fixture replayFixture }

func (a replayAdapter) Begin(ctx context.Context, _ phase2run.Request) error { return ctx.Err() }
func (a replayAdapter) Fence(ctx context.Context, id phase2run.Identity) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if id != a.fixture.Request.Identity {
		return errors.New("fixture identity changed")
	}

	return nil
}

func (a replayAdapter) Capture(ctx context.Context, _ phase2run.Identity, i int) (phase2run.Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return phase2run.Snapshot{}, err
	}

	if i < 0 || i >= len(a.fixture.Snapshots) {
		return phase2run.Snapshot{}, errors.New("fixture sample missing")
	}

	return a.fixture.Snapshots[i], nil
}

func (a replayAdapter) Complete(ctx context.Context, _ phase2run.Identity) (phase2run.Completion, error) {
	if err := ctx.Err(); err != nil {
		return phase2run.Completion{}, err
	}

	return a.fixture.Completion, nil
}

func (a replayAdapter) Cleanup(ctx context.Context, _ phase2run.Identity) (bool, error) {
	return ctx.Err() == nil, ctx.Err()
}

type replayOptions struct {
	root, name, path, dest string
}

func parseReplayArgs(args []string) (replayOptions, error) {
	f := flag.NewFlagSet("replay", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("manifest-dir", "research/cpu-limits/phase2/workloads", "")
	name := f.String("workload", "", "")
	path := f.String("fixture", "", "")

	dest := f.String("output-dir", "", "")
	if err := f.Parse(args); err != nil {
		return replayOptions{}, err
	}

	if f.NArg() != 0 || *name == "" || *path == "" || *dest == "" {
		return replayOptions{}, errors.New("replay requires workload, fixture and fresh output-dir")
	}

	return replayOptions{root: *root, name: *name, path: *path, dest: *dest}, nil
}

func readReplayFixture(path string) (replayFixture, error) {
	raw, err := evidencefile.ReadJSON(path, 32<<20)
	if err != nil {
		return replayFixture{}, err
	}

	var fixture replayFixture

	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()

	if err := d.Decode(&fixture); err != nil {
		return replayFixture{}, err
	}

	return fixture, nil
}

func matchesPlannedWorkload(fixture replayFixture, w workload) bool {
	r := fixture.Request

	return fixture.Qualification == "fixture-only" && r.WorkloadName == w.Name && r.WorkloadType == w.Type &&
		r.QoS == w.QoS &&
		r.Identity.PodName == w.Name &&
		r.Identity.Container == w.Container
}

func replay(args []string, out io.Writer) error {
	opts, err := parseReplayArgs(args)
	if err != nil {
		return err
	}

	items, err := plan(opts.root, []string{opts.name})
	if err != nil {
		return err
	}

	fixture, err := readReplayFixture(opts.path)
	if err != nil {
		return err
	}

	w := items[0]
	if !matchesPlannedWorkload(fixture, w) {
		return errors.New("fixture does not match planned workload")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	result, err := phase2run.Collect(ctx, fixture.Request, len(fixture.Snapshots), replayAdapter{fixture})
	if err != nil {
		return err
	}

	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}

	data = append(data, '\n')
	if err := evidencefile.PublishDir(opts.dest, map[string][]byte{"evidence.json": data}); err != nil {
		return err
	}

	_, err = fmt.Fprintln(out, "wrote unqualified fixture evidence")

	return err
}
