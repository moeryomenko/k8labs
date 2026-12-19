// linux-sched-run-summary records the extent and time cap of a study run.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

type record struct {
	Protocol     string `json:"protocol_version"`
	Phase        string `json:"phase"`
	Scenario     string `json:"scenario"`
	First        int    `json:"blocks_first"`
	Last         int    `json:"blocks_last"`
	Requested    int    `json:"blocks_requested"`
	Completed    int    `json:"blocks_completed"`
	Cap          int    `json:"wall_clock_cap_s"`
	Elapsed      int    `json:"wall_clock_elapsed_s"`
	CapReached   bool   `json:"cap_reached"`
	BlockSeconds []int  `json:"block_seconds"`
	Duration     int    `json:"duration_s"`
	Warmup       int    `json:"warmup_s"`
}

func run(args []string) error {
	f := flag.NewFlagSet("linux-sched-run-summary", flag.ContinueOnError)
	out := f.String("out", "", "")

	var r record
	f.StringVar(&r.Protocol, "protocol", "", "")
	f.StringVar(&r.Phase, "phase", "", "")
	f.StringVar(&r.Scenario, "scenario", "", "")
	f.IntVar(&r.First, "first", 0, "")
	f.IntVar(&r.Last, "last", 0, "")
	f.IntVar(&r.Completed, "completed", -1, "")
	f.IntVar(&r.Cap, "cap-s", -1, "")
	f.IntVar(&r.Elapsed, "elapsed-s", -1, "")
	f.BoolVar(&r.CapReached, "cap-reached", false, "")
	f.IntVar(&r.Duration, "duration-s", -1, "")
	f.IntVar(&r.Warmup, "warmup-s", 0, "")

	seconds := f.String("block-seconds", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	capSet := flagProvided(f, "cap-s")

	r.Requested = r.Last - r.First + 1
	if !validSummaryArgs(*out, &r) || !validSummaryCounts(&r) || !validSummaryTiming(&r, capSet) || f.NArg() != 0 {
		return fmt.Errorf("invalid run summary")
	}

	if err := parseBlockDurations(&r, *seconds); err != nil {
		return err
	}

	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}

	data = append(data, '\n')

	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		return err
	}

	return evidencefile.Publish(*out, data, "")
}

func flagProvided(f *flag.FlagSet, name string) bool {
	set := false

	f.Visit(func(v *flag.Flag) {
		if v.Name == name {
			set = true
		}
	})

	return set
}

func validSummaryArgs(out string, r *record) bool {
	return out != "" && r.Protocol != "" && r.Phase != "" && r.Scenario != ""
}

func validSummaryCounts(r *record) bool {
	return r.First >= 1 && r.Last >= r.First && r.Completed >= 0 && r.Completed <= r.Requested
}

func validSummaryTiming(r *record, capSet bool) bool {
	return capSet && r.Elapsed >= 0 && r.Duration > 0 && r.Warmup >= 0
}

func parseBlockDurations(r *record, seconds string) error {
	r.BlockSeconds = []int{}

	if seconds != "" {
		for _, s := range strings.Split(seconds, ",") {
			n, err := strconv.Atoi(s)
			if err != nil || n < 0 {
				return fmt.Errorf("invalid block seconds")
			}

			r.BlockSeconds = append(r.BlockSeconds, n)
		}
	}

	if len(r.BlockSeconds) != r.Completed {
		return fmt.Errorf("block durations do not match completed count")
	}

	return nil
}

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
