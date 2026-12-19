// sched-core-worker exposes only a labeled local process simulation.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/worker"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
	"github.com/moeryomenko/k8labs/internal/ownership"
)

type simulation struct {
	owner   ownership.Identity
	values  map[tuning.Resource]json.RawMessage
	backend *worker.LocalBackend
}

func (s *simulation) Inspect(_ context.Context, r tuning.Resource) (tuning.Observed, error) {
	v, ok := s.values[r]
	if !ok {
		return tuning.Observed{}, errors.New("unknown simulated resource")
	}

	return tuning.Observed{Owner: s.owner, BootID: modeSimulation, Value: v}, nil
}

func (s *simulation) Write(_ context.Context, r tuning.Resource, old, next json.RawMessage, _ string) error {
	if string(s.values[r]) != string(old) {
		return errors.New("simulated precondition changed")
	}

	s.values[r] = append(json.RawMessage(nil), next...)

	return nil
}

func (s *simulation) Fence(context.Context) error {
	if s.backend == nil || !s.backend.Idle() {
		return errors.New("simulated workers not reaped")
	}

	return nil
}

func (s *simulation) Attach(_ context.Context, group string, pid int) error {
	if group != statusOwned || pid <= 0 {
		return errors.New("invalid simulated attachment")
	}

	return nil
}

func run(ctx context.Context, root, binary, digest, id string, duration float64, out io.Writer) error {
	owner := ownership.Identity{
		Installation: modeSimulation,
		Network:      "none",
		ClusterUID:   "local",
		OwnerUID:     "worker",
		Generation:   1,
	}
	env := &simulation{
		owner: owner,
		values: map[tuning.Resource]json.RawMessage{
			{Kind: tuning.Mode}:                      json.RawMessage(`"tasks"`),
			{Kind: tuning.Cgroup, Name: statusOwned}: json.RawMessage(`"absent"`),
		},
	}

	backend, err := worker.NewLocalBackend(
		root,
		map[string]worker.ApprovedWorkload{binary: {Kind: "cpu", SHA256: digest}},
		env,
	)
	if err != nil {
		return err
	}

	env.backend = backend
	cell := worker.Cell{
		Session: tuning.Session{
			Store:  ownership.Store{Path: filepath.Join(root, "journal.json")},
			Env:    env,
			Owner:  owner,
			BootID: modeSimulation,
		},
		LeaseDir:       root,
		MarkerDir:      root,
		Node:           "local",
		RunID:          modeSimulation,
		ID:             id,
		Mode:           "smp",
		Group:          statusOwned,
		CleanupTimeout: 5 * time.Second,
	}
	w := worker.Workload{
		Kind:         "cpu",
		Binary:       binary,
		Output:       filepath.Join(root, id+"-output.json"),
		LoadBarrier:  filepath.Join(root, id+"-load"),
		ProbeBarrier: filepath.Join(root, id+"-probe"),
		Threads:      1,
		Duration:     duration,
		CPUs:         1,
	}
	rows, runErr := (worker.Batch{Cell: cell, Backend: backend, Workloads: []worker.Workload{w}}).Run(ctx)

	closeErr := backend.Close()
	if runErr != nil || closeErr != nil {
		return errors.Join(runErr, closeErr)
	}

	for _, r := range rows {
		delete(r, "iterations_per_s")
		delete(r, "elapsed_s")
	}

	return json.NewEncoder(out).
		Encode(map[string]any{"scope": "local-process-simulation", "synthetic": true, "campaign_eligible": false, "cgroup_attached": false, "rows": rows})
}
func main() { os.Exit(mainExit()) }

func mainExit() int {
	sim := flag.Bool("simulate", false, "run a local, non-cgroup simulation")
	root := flag.String("dir", "", "private temporary directory")
	binary := flag.String("binary", "", "reviewed CPU workload path")
	digest := flag.String("sha256", "", "reviewed executable digest")
	id := flag.String("id", "", "unique cell ID")
	duration := flag.Float64("duration", .1, "simulated duration seconds")

	flag.Parse()

	if !*sim || *root == "" || *binary == "" || *digest == "" || *id == "" {
		fmt.Fprintln(os.Stderr, "only --simulate with explicit dir, binary, sha256 and id is available")
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	if err := run(ctx, *root, *binary, *digest, *id, *duration, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return 0
}
