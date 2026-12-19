// Command cpu-phase6-report reports paired Phase 4 counters without invented BPF estimates.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"

	"github.com/moeryomenko/k8labs/internal/experiment/cgroupstats"
	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type evidence struct {
	ID     string `json:"experiment_id"`
	Config struct {
		Name  string `json:"name"`
		Limit string `json:"limit"`
	} `json:"test_config"`
	Duration    *float64          `json:"duration_seconds"`
	Exit        *int              `json:"workload_exit_code"`
	Before      map[string]uint64 `json:"baseline_cgroup"`
	After       map[string]uint64 `json:"final_cgroup"`
	Performance *struct {
		Rate *float64 `json:"bogo_ops_per_sec_real"`
	} `json:"performance"`
}
type observation struct {
	ID              string            `json:"experiment_id"`
	Config          string            `json:"configuration"`
	ConfiguredLimit string            `json:"configured_limit"`
	Duration        *float64          `json:"duration_seconds"`
	Exit            *int              `json:"exit_code"`
	Rate            *float64          `json:"bogo_ops_per_second"`
	Counters        map[string]uint64 `json:"paired_counters"`
	Ratio           *float64          `json:"throttled_period_ratio"`
}
type report struct {
	Kind          string        `json:"kind"`
	Qualification string        `json:"qualification"`
	Runs          []observation `json:"runs"`
}

func parsePhase6Evidence(path string, seen map[string]bool) (evidence, error) {
	raw, err := evidencefile.ReadJSON(path, 8<<20)
	if err != nil {
		return evidence{}, err
	}

	var r evidence
	if err := json.Unmarshal(raw, &r); err != nil {
		return evidence{}, err
	}

	if r.ID == "" || r.Config.Name == "" || r.Config.Limit == "" || seen[r.ID] {
		return evidence{}, errors.New("invalid or duplicate experiment identity")
	}

	seen[r.ID] = true

	return r, nil
}

func phase6ObservationFromEvidence(r evidence) (observation, error) {
	if r.Duration != nil && *r.Duration <= 0 {
		return observation{}, errors.New("invalid duration")
	}

	v := observation{ID: r.ID, Config: r.Config.Name, ConfiguredLimit: r.Config.Limit, Duration: r.Duration, Exit: r.Exit}
	if r.Performance != nil {
		v.Rate = r.Performance.Rate
		if v.Rate != nil && *v.Rate < 0 {
			return observation{}, errors.New("invalid throughput")
		}
	}

	if (len(r.Before) == 0) != (len(r.After) == 0) {
		return observation{}, errors.New("one-sided cgroup snapshots")
	}

	if err := addCounterDeltas(&r, &v); err != nil {
		return observation{}, err
	}

	return v, nil
}

func load(dir string) (report, error) {
	var zero report

	paths, err := filepath.Glob(filepath.Join(dir, "cpu-bound-*-throttle-*.json"))
	if err != nil {
		return zero, err
	}

	if len(paths) == 0 || len(paths) > 200 {
		return zero, errors.New("missing or excessive Phase 4 evidence")
	}

	seen := map[string]bool{}

	var rows []observation

	for _, p := range paths {
		r, err := parsePhase6Evidence(p, seen)
		if err != nil {
			return zero, err
		}

		v, err := phase6ObservationFromEvidence(r)
		if err != nil {
			return zero, err
		}

		rows = append(rows, v)
	}

	sort.Slice(rows, func(i, j int) bool { return rows[i].ID < rows[j].ID })

	return report{
		Kind:          "paired_phase4_observations",
		Qualification: "BPF events, scheduler behavior, causality and collection completeness are not established by these records. The configured limit is not runtime quota readback. Missing values are null.",
		Runs:          rows,
	}, nil
}

func addCounterDeltas(r *evidence, v *observation) error {
	if len(r.Before) > 0 {
		v.Counters = map[string]uint64{}

		for _, key := range []string{"usage_usec", "throttled_usec", "nr_periods", "nr_throttled"} {
			a, aok := r.Before[key]

			z, zok := r.After[key]
			if !aok || !zok || z < a {
				return fmt.Errorf("missing or reset %s", key)
			}

			v.Counters[key] = z - a
		}

		if v.Counters["nr_throttled"] > v.Counters["nr_periods"] {
			return errors.New("invalid period counts")
		}

		if v.Counters["nr_periods"] > 0 {
			delta, e := cgroupstats.Delta(r.Before, r.After)
			if e != nil {
				return e
			}

			ratio, ok := delta["throttled_period_ratio"].(float64)
			if !ok {
				return errors.New("invalid ratio")
			}

			v.Ratio = &ratio
		}
	}

	return nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase6-report", flag.ContinueOnError)
	f.SetOutput(io.Discard)

	dir := f.String("evidence-dir", "research/cpu-limits/phase4/evidence", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}

	r, err := load(*dir)
	if err != nil {
		return err
	}

	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")

	return enc.Encode(r)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "cpu-phase6-report:", err)
		os.Exit(1)
	}
}
