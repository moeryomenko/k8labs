// linux-sched-dry-run checks the factorial reducer using synthetic inputs only.
package main

import (
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	"github.com/moeryomenko/k8labs/internal/experiment/syntheticgen"
)

func analyze(injected bool) (analysis.FactorialResult, error) {
	raw := syntheticgen.LinuxRows(injected, false)

	rows := make([]analysis.FactorialRow, 0, len(raw))
	for _, r := range raw {
		rows = append(
			rows,
			analysis.FactorialRow{
				Block:     r["block_id"],
				Workload:  r["workload"],
				Metric:    r["metric"],
				Scheduler: r["scheduler"],
				Policy:    r["policy"],
				Direction: r["direction"],
				Value:     r["value"],
			},
		)
	}

	return analysis.AnalyzeFactorial(rows)
}

func check() error {
	workloads := []string{"http", "ffmpeg", "postgres", "stress-ng", "mixed-http-ffmpeg"}

	null, err := analyze(false)
	if err != nil {
		return err
	}

	if len(null.Verdicts) == 0 {
		return fmt.Errorf("null data produced no verdicts")
	}

	if err := checkNullResults(null); err != nil {
		return err
	}

	injected, err := analyze(true)
	if err != nil {
		return err
	}

	return checkInjectedResults(injected, workloads)
}

func checkNullResults(null analysis.FactorialResult) error {
	for i := range null.Verdicts {
		v := &null.Verdicts[i]
		if hasEffect(v.Decision) {
			return fmt.Errorf("null data produced an effect")
		}
	}

	for _, s := range null.Skipped {
		if s.Reason != "scheduler cannot honour cpu.max" {
			return fmt.Errorf("unexpected skipped contrast: %s", s.Reason)
		}
	}

	return nil
}

func hasEffect(decision string) bool {
	return decision == regressionLabel || decision == "improvement"
}

func checkInjectedResults(injected analysis.FactorialResult, workloads []string) error {
	seen := map[string]bool{}

	for i := range injected.Verdicts {
		v := &injected.Verdicts[i]
		if !hasEffect(v.Decision) {
			continue
		}

		if !validInjectedVerdict(v) {
			return fmt.Errorf("unexpected injected result")
		}

		seen[v.Workload+"/"+v.Contrast] = true
	}

	if err := checkMissingWorkloads(seen, workloads); err != nil {
		return err
	}

	if len(seen) != 2*len(workloads) {
		return fmt.Errorf("unexpected workload result")
	}

	return nil
}

func validInjectedVerdict(v *analysis.FactorialVerdict) bool {
	return v.Decision == regressionLabel && v.Scheduler == "scx_mavd" && isInteractionContrast(v.Contrast)
}

func isInteractionContrast(contrast string) bool {
	return contrast == "performance_interaction" || contrast == "throttling"
}

func checkMissingWorkloads(seen map[string]bool, workloads []string) error {
	for _, w := range workloads {
		for _, family := range []string{"performance_interaction", "throttling"} {
			if !seen[w+"/"+family] {
				return fmt.Errorf("missing %s result for %s", family, w)
			}
		}
	}

	return nil
}

func run(out io.Writer) error {
	if err := check(); err != nil {
		return err
	}

	_, err := fmt.Fprintln(
		out,
		"dry run OK: synthetic null data produced no effects; the injected defect was detected on scx_mavd for all five workloads",
	)

	return err
}

func main() {
	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	if err := run(os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}
}
