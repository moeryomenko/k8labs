// Package cli implements the offline experiment command surface.
package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/experiments/catalog"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/plan"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/historical"
	"github.com/moeryomenko/k8labs/internal/experiment/plan/phase8"
)

type planFlags struct {
	phase, output, savedOrder, factorsPath string
	seed                                   int64
	budgetCap, repetitions                 int
	fractional, confirmed                  bool
}

func registerPlanning(experiment *cobra.Command) {
	experiment.AddCommand(&cobra.Command{Use: commandList, Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		for _, f := range catalog.Cases() {
			if _, err := fmt.Fprintln(c.OutOrStdout(), f); err != nil {
				return err
			}
		}

		return nil
	}})

	var options planFlags

	p := &cobra.Command{Use: "plan CASE", Args: args(1), RunE: func(c *cobra.Command, arguments []string) error {
		return runPlanCommand(c, arguments[0], options)
	}}
	p.Flags().StringVar(&options.phase, fieldPhase, modeSmoke, "experiment phase")
	p.Flags().Int64Var(&options.seed, "seed", 0, "design seed")
	p.Flags().StringVar(&options.output, "out", "", "design path")
	p.Flags().StringVar(&options.savedOrder, "saved-order", "", "import a historical family order (non-executable)")
	p.Flags().StringVar(&options.factorsPath, "factors", "", "Phase 8 factor JSON object")
	p.Flags().IntVar(&options.budgetCap, "budget-cap", 64, "maximum Phase 8 trials")
	p.Flags().IntVar(&options.repetitions, "repetitions", 1, "Phase 8 repetitions")
	p.Flags().BoolVar(&options.fractional, "allow-fractional", false, "allow a fractional Phase 8 design")
	p.Flags().BoolVar(&options.confirmed, "confirm-over-budget", false, "accept Phase 8 trial count over cap")
	experiment.AddCommand(p)
}

func runPlanCommand(c *cobra.Command, name string, o planFlags) error {
	if o.savedOrder != "" {
		return importSavedPlan(c, name, o)
	}

	if protocol, ok := catalog.Builtins().Get(name); ok && protocol.Kind == "phase8" {
		return compilePhase8Plan(c, o)
	}

	lock, err := readLock()
	if err != nil {
		return err
	}

	b, err := plan.Compile(name, o.phase, o.seed, lock)
	if err != nil {
		return err
	}

	return writePlanBytes(c, o.output, b)
}

func importSavedPlan(c *cobra.Command, name string, o planFlags) error {
	b, err := os.ReadFile(o.savedOrder)
	if err != nil {
		return err
	}

	imported, err := historical.Read(name, b)
	if err != nil {
		return err
	}

	b, err = json.MarshalIndent(imported, "", "  ")
	if err != nil {
		return err
	}

	b = append(b, '\n')

	return writePlanBytes(c, o.output, b)
}

func compilePhase8Plan(c *cobra.Command, o planFlags) error {
	if o.factorsPath == "" {
		return UsageError{fmt.Errorf("--factors is required for Phase 8")}
	}

	raw, err := os.ReadFile(o.factorsPath)
	if err != nil {
		return err
	}

	var input map[string][]int
	if err = json.Unmarshal(raw, &input); err != nil {
		return UsageError{fmt.Errorf("invalid factors: %w", err)}
	}

	names := make([]string, 0, len(input))
	for name := range input {
		names = append(names, name)
	}

	sort.Strings(names)

	factors := make([]phase8.Factor, 0, len(names))
	for _, name := range names {
		factors = append(factors, phase8.Factor{Name: name, Levels: input[name]})
	}

	result, err := phase8.Compile(
		factors,
		phase8.Config{
			Repetitions:           o.repetitions,
			Seed:                  o.seed,
			BudgetCap:             o.budgetCap,
			AllowFractional:       o.fractional,
			Confirmed:             o.confirmed,
			SecondsPerTrial:       600,
			CPUMillicoresPerTrial: 500,
		},
	)
	if err != nil {
		if errors.Is(err, phase8.ErrBudget) {
			return UsageError{err}
		}

		return err
	}

	b, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}

	b = append(b, '\n')

	return writePlanBytes(c, o.output, b)
}

func writePlanBytes(c *cobra.Command, output string, b []byte) error {
	if output == "" {
		_, err := c.OutOrStdout().Write(b)
		return err
	}

	return evidence.WriteNewBytes(output, b)
}
