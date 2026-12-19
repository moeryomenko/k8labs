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

func retry(args []string, out io.Writer) error {
	f := flag.NewFlagSet("retry", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("manifest-dir", "research/cpu-limits/phase2/workloads", "")
	minimum := f.Int("min-samples", 1, "")
	var paths evidencePaths
	f.Var(&paths, "evidence", "evidence JSON (repeatable)")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || len(paths) == 0 || *minimum < 1 || *minimum > 10000 {
		return errors.New("retry requires evidence and a positive sample minimum")
	}
	known := map[string]bool{}
	for _, name := range availableWorkloads() {
		known[name] = true
	}
	type candidate struct {
		item retryEvidence
		at   time.Time
	}
	latest := map[string]candidate{}
	ids := map[string]bool{}
	for _, path := range paths {
		raw, err := evidencefile.ReadJSON(path, 32<<20)
		if err != nil {
			return err
		}
		var e retryEvidence
		if err := json.Unmarshal(raw, &e); err != nil {
			return err
		}
		at, err := time.Parse(time.RFC3339Nano, e.End)
		if err != nil || e.ID == "" || ids[e.ID] || !known[e.Workload] {
			return errors.New("invalid or duplicate retry evidence")
		}
		ids[e.ID] = true
		if prior, ok := latest[e.Workload]; ok {
			if at.Equal(prior.at) {
				return errors.New("ambiguous latest evidence")
			}
			if at.Before(prior.at) {
				continue
			}
		}
		latest[e.Workload] = candidate{e, at}
	}
	choices := []retryChoice{}
	for name, c := range latest {
		reason := ""
		switch {
		case c.item.Exit == nil:
			reason = "exit unknown"
		case *c.item.Exit != 0:
			reason = "workload failed"
		case len(c.item.Samples) < *minimum:
			reason = "insufficient samples"
		}
		if reason != "" {
			choices = append(choices, retryChoice{name, reason, c.item.ID})
		}
	}
	sort.Slice(choices, func(i, j int) bool { return choices[i].Workload < choices[j].Workload })
	names := make([]string, 0, len(choices))
	for _, c := range choices {
		names = append(names, c.Workload)
	}
	items := []workload{}
	if len(names) > 0 {
		var err error
		items, err = plan(*root, names)
		if err != nil {
			return err
		}
	}
	return json.NewEncoder(out).
		Encode(map[string]any{"qualification": "UNQUALIFIED retry selection only; no dispatch", "choices": choices, "workloads": items})
}
