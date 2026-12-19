// Package cli implements the offline experiment command surface.
package cli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	cpuanalysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
)

type analysisOptions struct {
	fixture, blocks, metrics, cgroups, phase, format, deltaPath string
	deltaSeed                                                   uint32
}

func registerAnalysis(experiment *cobra.Command) {
	registerAnalysisEligibility(experiment)

	var options analysisOptions

	analyze := &cobra.Command{Use: "analyze", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		return runAnalysis(c, options)
	}}
	analyze.Flags().StringVar(&options.deltaPath, "delta", "", "synthetic delta input JSON")
	analyze.Flags().Uint32Var(&options.deltaSeed, "seed", 20261024, "delta bootstrap seed")
	analyze.Flags().StringVar(&options.format, "format", jsonFormat, "CPU summary output format")
	analyze.Flags().StringVar(&options.phase, fieldPhase, modeConfirmatory, "CPU evidence phase")
	analyze.Flags().StringVar(&options.fixture, "fixture", "", "synthetic factorial fixture")
	analyze.Flags().StringVar(&options.blocks, "blocks", "", "synthetic CPU block CSV")
	analyze.Flags().StringVar(&options.metrics, "metrics", "", "synthetic CPU metrics CSV")
	analyze.Flags().StringVar(&options.cgroups, "cgroups", "", "synthetic CPU cgroup CSV")
	experiment.AddCommand(analyze)
}

func runAnalysis(c *cobra.Command, o analysisOptions) error {
	if o.deltaPath != "" {
		return analyzeDelta(c, o)
	}

	if o.blocks != "" || o.metrics != "" || o.cgroups != "" {
		return analyzeCPUCSV(c, o)
	}

	return analyzeFixture(c, o)
}

func analyzeDelta(c *cobra.Command, o analysisOptions) error {
	if c.Flags().Changed(fieldPhase) {
		return UsageError{fmt.Errorf("--phase applies only to CPU CSV evidence")}
	}

	if o.fixture != "" || o.blocks != "" || o.metrics != "" || o.cgroups != "" {
		return UsageError{fmt.Errorf("delta input cannot be mixed")}
	}

	spec, rows, err := readDeltaInput(o.deltaPath)
	if err != nil {
		return err
	}

	result, err := analysis.AnalyzeDelta(rows, spec, o.deltaSeed)
	if err != nil {
		return err
	}

	return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{modeSynthetic: true, "result": result})
}

func readDeltaInput(path string) (analysis.DeltaSpec, []analysis.DeltaRow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return analysis.DeltaSpec{}, nil, err
	}

	var input struct {
		Synthetic bool                `json:"synthetic"`
		Spec      analysis.DeltaSpec  `json:"spec"`
		Rows      []analysis.DeltaRow `json:"rows"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return analysis.DeltaSpec{}, nil, err
	}

	if !input.Synthetic {
		return analysis.DeltaSpec{}, nil, fmt.Errorf("only synthetic delta input is supported")
	}

	return input.Spec, input.Rows, nil
}

func analyzeCPUCSV(c *cobra.Command, o analysisOptions) error {
	if o.fixture != "" || o.blocks == "" || o.metrics == "" || o.cgroups == "" {
		return UsageError{fmt.Errorf("provide all CPU CSV inputs or a factorial fixture")}
	}

	blocks, err := os.Open(o.blocks)
	if err != nil {
		return err
	}
	defer func() { _ = blocks.Close() }()

	metrics, err := os.Open(o.metrics)
	if err != nil {
		return err
	}

	defer func() { _ = metrics.Close() }()

	cgroups, err := os.Open(o.cgroups)
	if err != nil {
		return err
	}

	defer func() { _ = cgroups.Close() }()

	cells, err := cpuanalysis.JoinPhase(blocks, metrics, cgroups, o.phase)
	if err != nil {
		return err
	}

	return exportCPUCells(c, cells, o.format, o.phase)
}

func exportCPUCells(c *cobra.Command, cells []cpuanalysis.Cell, format, phase string) error {
	if format != jsonFormat && format != csvFormat {
		return UsageError{fmt.Errorf("unsupported format")}
	}

	if format == csvFormat {
		if phase != modeConfirmatory {
			return UsageError{fmt.Errorf("CSV requires confirmatory phase")}
		}

		return cpuanalysis.WriteSummaryCSV(c.OutOrStdout(), cells)
	}

	if phase == modePilot {
		sizing, err := cpuanalysis.SampleSizes(cells)
		if err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).Encode(cpuanalysis.ExportSizing(sizing))
	}

	contrasts, err := cpuanalysis.Analyze(cells)
	if err != nil {
		return err
	}

	return json.NewEncoder(c.OutOrStdout()).Encode(cpuanalysis.ExportSummary(cells, contrasts))
}

func analyzeFixture(c *cobra.Command, o analysisOptions) error {
	if o.fixture == "" {
		return UsageError{fmt.Errorf("--fixture or CPU CSV inputs required")}
	}

	if c.Flags().Changed(fieldPhase) {
		return UsageError{fmt.Errorf("--phase applies only to CPU CSV evidence")}
	}

	b, err := os.ReadFile(o.fixture)
	if err != nil {
		return err
	}

	var input struct {
		Synthetic bool                    `json:"synthetic"`
		Rows      []analysis.FactorialRow `json:"rows"`
	}
	if err := json.Unmarshal(b, &input); err != nil {
		return err
	}

	if !input.Synthetic {
		return fmt.Errorf("only synthetic fixture analysis is supported")
	}

	result, err := analysis.AnalyzeFactorial(input.Rows)
	if err != nil {
		return err
	}

	return json.NewEncoder(c.OutOrStdout()).Encode(struct {
		Synthetic bool                     `json:"synthetic"`
		Result    analysis.FactorialResult `json:"result"`
	}{true, result})
}
