// Package cli implements the offline experiment command surface.
package cli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/plot"
	"github.com/moeryomenko/k8labs/internal/experiment/run"
)

type workflowRunOptions struct {
	policies, sizing   string
	simulation         bool
	suite, plan        string
	fixture, outputDir string
}

func registerWorkflow(experiment *cobra.Command) {
	registerSyntheticFactorial(experiment)

	var options workflowRunOptions

	runCmd := &cobra.Command{Use: "run", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		return runWorkflowCommand(c, options)
	}}
	runCmd.Flags().StringVar(&options.policies, "cpu-policies", "", "CPU policy freeze")
	runCmd.Flags().StringVar(&options.sizing, "sample-size", "", "CPU sample-size freeze")
	runCmd.Flags().BoolVar(&options.simulation, "simulate", false, "run a synthetic block")
	runCmd.Flags().StringVar(&options.suite, "suite", "", "compiled suite path")
	runCmd.Flags().StringVar(&options.plan, planCommand, "", "design path")
	runCmd.Flags().StringVar(&options.fixture, "fixture", "", "synthetic fixture path")
	runCmd.Flags().StringVar(&options.outputDir, "out", "", "output directory")
	experiment.AddCommand(runCmd)
	registerPlot(experiment)
	registerReport(experiment)
	registerResume(experiment)
}

func runWorkflowCommand(c *cobra.Command, o workflowRunOptions) error {
	if err := validateCPUFreezeFlags(o); err != nil {
		return err
	}

	if !o.simulation {
		return fmt.Errorf("live execution is not qualified")
	}

	if err := validateSimulationFlags(o); err != nil {
		return err
	}

	if err := validatePlan(o.plan); err != nil {
		return err
	}

	return run.Simulate(c.Context(), o.suite, o.plan, o.fixture, o.outputDir)
}

func validateCPUFreezeFlags(o workflowRunOptions) error {
	if o.policies == "" && o.sizing == "" {
		return nil
	}

	if o.simulation {
		return UsageError{fmt.Errorf("CPU freeze flags do not apply to placement simulation")}
	}

	if o.policies == "" || o.sizing == "" {
		return UsageError{fmt.Errorf("both CPU freeze inputs are required")}
	}

	return checkCPUFreezeInputs(o.policies, o.sizing)
}

func validateSimulationFlags(o workflowRunOptions) error {
	if o.suite == "" || o.plan == "" || o.fixture == "" || o.outputDir == "" {
		return UsageError{fmt.Errorf("--suite, --plan, --fixture and --out are required")}
	}

	return nil
}

func registerSyntheticFactorial(experiment *cobra.Command) {
	var factorialSuite, factorialFixture, factorialOut string

	factorial := &cobra.Command{Use: "synthetic-factorial", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if factorialSuite == "" || factorialFixture == "" || factorialOut == "" {
			return UsageError{fmt.Errorf("--suite, --fixture and --out are required")}
		}

		path, err := run.AnalyzeSyntheticFactorial(c.Context(), factorialSuite, factorialFixture, factorialOut)
		if err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{modeSynthetic: true, pathKey: path})
	}}
	factorial.Flags().StringVar(&factorialSuite, "suite", "", "compiled suite")
	factorial.Flags().StringVar(&factorialFixture, "fixture", "", "synthetic factorial observations")
	factorial.Flags().StringVar(&factorialOut, "out", "", "output root")
	experiment.AddCommand(factorial)
}

func registerReport(experiment *cobra.Command) {
	var reportDir string

	report := &cobra.Command{Use: "report", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if reportDir == "" {
			return UsageError{fmt.Errorf("--dir is required")}
		}

		status, err := run.Inspect(reportDir)
		if err != nil {
			return err
		}

		if !status.CompleteVerified {
			return fmt.Errorf("attempt is not a verified complete block")
		}

		return json.NewEncoder(c.OutOrStdout()).Encode(status)
	}}
	report.Flags().StringVar(&reportDir, "dir", "", "simulation attempt directory")
	experiment.AddCommand(report)

	var (
		recoverDir     string
		recoverInspect bool
	)

	recoverCmd := &cobra.Command{Use: "recover", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if recoverDir == "" {
			return UsageError{fmt.Errorf("--dir is required")}
		}

		if recoverInspect {
			status, err := run.Inspect(recoverDir)
			if err != nil {
				return err
			}

			return json.NewEncoder(c.OutOrStdout()).
				Encode(map[string]any{fieldReadOnly: true, commandInspection: status, "recovery_executed": false})
		}

		status, err := run.RecoverSimulation(c.Context(), recoverDir)
		if err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).
			Encode(map[string]any{modeSynthetic: true, commandInspection: status, "recovery_executed": true})
	}}
	recoverCmd.Flags().StringVar(&recoverDir, "dir", "", "simulation attempt directory")
	recoverCmd.Flags().BoolVar(&recoverInspect, "inspect", false, "inspect without recovery writes")
	experiment.AddCommand(recoverCmd)
}

func registerResume(experiment *cobra.Command) {
	var (
		resumeDir     string
		resumeInspect bool
	)

	resume := &cobra.Command{Use: "resume", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if resumeDir == "" || !resumeInspect {
			return UsageError{fmt.Errorf("--dir and --inspect are required; automatic resumption is not qualified")}
		}

		status, err := run.Inspect(resumeDir)
		if err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).
			Encode(map[string]any{fieldReadOnly: true, commandInspection: status, "resume_eligible": false, "reason": "replacement policy and fencing are not qualified"})
	}}
	resume.Flags().StringVar(&resumeDir, "dir", "", "simulation attempt directory")
	resume.Flags().BoolVar(&resumeInspect, "inspect", false, "inspect eligibility without dispatch")
	experiment.AddCommand(resume)

	var suitePath, simPlan, simFixture, simOut string

	sim := &cobra.Command{Use: "simulate", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if suitePath == "" || simPlan == "" || simFixture == "" || simOut == "" {
			return UsageError{fmt.Errorf("--suite, --plan, --fixture and --out are required")}
		}

		if err := validatePlan(simPlan); err != nil {
			return err
		}

		return run.Simulate(c.Context(), suitePath, simPlan, simFixture, simOut)
	}}
	sim.Flags().StringVar(&suitePath, "suite", "", "compiled suite path")
	sim.Flags().StringVar(&simPlan, planCommand, "", "design path")
	sim.Flags().StringVar(&simFixture, "fixture", "", "synthetic observation")
	sim.Flags().StringVar(&simOut, "out", "", "fresh output directory")
	experiment.AddCommand(sim)
}

func registerPlot(experiment *cobra.Command) {
	var plotFixture, plotOut string

	plotCmd := &cobra.Command{Use: "plot", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if plotFixture == "" || plotOut == "" {
			return UsageError{fmt.Errorf("--fixture and --out are required")}
		}

		raw, err := os.ReadFile(plotFixture)
		if err != nil {
			return err
		}

		var input struct {
			Synthetic bool                    `json:"synthetic"`
			Rows      []analysis.FactorialRow `json:"rows"`
		}
		if err := json.Unmarshal(raw, &input); err != nil {
			return err
		}

		if !input.Synthetic {
			return fmt.Errorf("only synthetic factorial plots are supported")
		}

		result, err := analysis.AnalyzeFactorial(input.Rows)
		if err != nil {
			return err
		}

		svg, err := plot.FactorialSVG(result)
		if err != nil {
			return err
		}

		if err := evidence.WriteNewBytes(plotOut, svg); err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{modeSynthetic: true, pathKey: plotOut})
	}}
	plotCmd.Flags().StringVar(&plotFixture, "fixture", "", "synthetic factorial fixture")
	plotCmd.Flags().StringVar(&plotOut, "out", "", "new SVG path")
	experiment.AddCommand(plotCmd)
}
