package main

import (
	"errors"
	"flag"
	"fmt"
	"io"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

func validScheduleWorkload(workload string) bool {
	return workload == "" || workload == "cpu-bound" || workload == "io-bound" || workload == "memory-bound" ||
		workload == "hybrid"
}

func validScheduleCondition(condition string) bool {
	return condition == "" || condition == "solo" || condition == "contention"
}

// scheduleCommand emits order only; dispatch still requires independent admission.
func scheduleCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet(scheduleLabel, flag.ContinueOnError)
	f.SetOutput(io.Discard)
	blocks := f.Int("blocks", 1, "")
	seed := f.Int64("seed", 20261024, "")
	workload := f.String("workload", "", "")

	condition := f.String("condition", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 {
		return errors.New("unexpected arguments")
	}

	if !validScheduleWorkload(*workload) {
		return errors.New("unknown workload")
	}

	if !validScheduleCondition(*condition) {
		return errors.New("unknown condition")
	}

	return writeHistoricalSchedule(out, *blocks, *seed, *workload, *condition)
}

func writeHistoricalSchedule(out io.Writer, blocks int, seed int64, workload, condition string) error {
	orders, err := cpulimits.HistoricalOrder(blocks, seed)
	if err != nil {
		return err
	}

	for i, block := range orders {
		for j, cell := range block {
			if workload != "" && cell.Workload != workload || condition != "" && cell.Condition != condition {
				continue
			}

			if _, err = fmt.Fprintf(out, "%d\t%d\t%s\n", i+1, j+1, cell.ID); err != nil {
				return err
			}
		}
	}

	return nil
}
