package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"sort"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type evidencePaths []string

func (l *evidencePaths) String() string { return fmt.Sprint([]string(*l)) }
func (l *evidencePaths) Set(s string) error {
	if s == "" || len(*l) >= 10000 {
		return errors.New("invalid evidence path")
	}

	*l = append(*l, s)

	return nil
}

type retryEvidence struct {
	ID       string            `json:"experiment_id"`
	Workload string            `json:"workload_name"`
	End      string            `json:"end_time"`
	Exit     *int              `json:"workload_exit_code"`
	Samples  []json.RawMessage `json:"cgroup_samples"`
}
type retryChoice struct {
	Workload   string `json:"workload"`
	Reason     string `json:"reason"`
	EvidenceID string `json:"evidence_id"`
}

type retryCandidate struct {
	item retryEvidence
	at   time.Time
}

type retryOptions struct {
	root    string
	minimum int
	paths   evidencePaths
}

func parseRetryArgs(args []string) (retryOptions, error) {
	f := flag.NewFlagSet("retry", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("manifest-dir", "research/cpu-limits/phase2/workloads", "")
	minimum := f.Int("min-samples", 1, "")

	var paths evidencePaths
	f.Var(&paths, "evidence", "evidence JSON (repeatable)")

	if err := f.Parse(args); err != nil {
		return retryOptions{}, err
	}

	if f.NArg() != 0 || len(paths) == 0 || *minimum < 1 || *minimum > 10000 {
		return retryOptions{}, errors.New("retry requires evidence and a positive sample minimum")
	}

	return retryOptions{root: *root, minimum: *minimum, paths: paths}, nil
}

func updateLatestRetry(latest map[string]retryCandidate, e retryEvidence, at time.Time) error {
	prior, ok := latest[e.Workload]
	if !ok {
		latest[e.Workload] = retryCandidate{e, at}
		return nil
	}

	if at.Equal(prior.at) {
		return errors.New("ambiguous latest evidence")
	}

	if at.Before(prior.at) {
		return nil
	}

	latest[e.Workload] = retryCandidate{e, at}

	return nil
}

func latestRetryEvidence(paths []string, known map[string]bool) (map[string]retryCandidate, error) {
	latest := map[string]retryCandidate{}
	ids := map[string]bool{}

	for _, path := range paths {
		raw, err := evidencefile.ReadJSON(path, 32<<20)
		if err != nil {
			return nil, err
		}

		var e retryEvidence
		if err := json.Unmarshal(raw, &e); err != nil {
			return nil, err
		}

		at, err := time.Parse(time.RFC3339Nano, e.End)
		if err != nil || e.ID == "" || ids[e.ID] || !known[e.Workload] {
			return nil, errors.New("invalid or duplicate retry evidence")
		}

		ids[e.ID] = true
		if err := updateLatestRetry(latest, e, at); err != nil {
			return nil, err
		}
	}

	return latest, nil
}

func retryReason(c retryCandidate, minimum int) string {
	switch {
	case c.item.Exit == nil:
		return "exit unknown"
	case *c.item.Exit != 0:
		return "workload failed"
	case len(c.item.Samples) < minimum:
		return "insufficient samples"
	default:
		return ""
	}
}

func buildRetryChoices(latest map[string]retryCandidate, minimum int) []retryChoice {
	choices := []retryChoice{}

	for name, c := range latest {
		reason := retryReason(c, minimum)
		if reason != "" {
			choices = append(choices, retryChoice{name, reason, c.item.ID})
		}
	}

	sort.Slice(choices, func(i, j int) bool { return choices[i].Workload < choices[j].Workload })

	return choices
}

func retry(args []string, out io.Writer) error {
	opts, err := parseRetryArgs(args)
	if err != nil {
		return err
	}

	known := map[string]bool{}
	for _, name := range availableWorkloads() {
		known[name] = true
	}

	latest, err := latestRetryEvidence(opts.paths, known)
	if err != nil {
		return err
	}

	choices := buildRetryChoices(latest, opts.minimum)

	names := make([]string, 0, len(choices))
	for _, c := range choices {
		names = append(names, c.Workload)
	}

	items := []workload{}
	if len(names) > 0 {
		items, err = plan(opts.root, names)
		if err != nil {
			return err
		}
	}

	return json.NewEncoder(out).
		Encode(map[string]any{"qualification": "UNQUALIFIED retry selection only; no dispatch", "choices": choices, "workloads": items})
}
