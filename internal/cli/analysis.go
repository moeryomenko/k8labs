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

func registerAnalysis(experiment *cobra.Command) {
	registerAnalysisEligibility(experiment)
	var analysisFixture, analysisBlocks, analysisMetrics, analysisCgroups, analysisPhase, analysisFormat, deltaPath string
	var deltaSeed uint32
	analyze := &cobra.Command{Use: "analyze", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if deltaPath != "" {
			if c.Flags().Changed(fieldPhase) {
				return UsageError{fmt.Errorf("--phase applies only to CPU CSV evidence")}
			}
			if analysisFixture != "" || analysisBlocks != "" || analysisMetrics != "" || analysisCgroups != "" {
				return UsageError{fmt.Errorf("delta input cannot be mixed")}
			}
			raw, err := os.ReadFile(deltaPath)
			if err != nil {
				return err
			}
			var input struct {
				Synthetic bool                `json:"synthetic"`
				Spec      analysis.DeltaSpec  `json:"spec"`
				Rows      []analysis.DeltaRow `json:"rows"`
			}
			if err := json.Unmarshal(raw, &input); err != nil {
				return err
			}
			if !input.Synthetic {
				return fmt.Errorf("only synthetic delta input is supported")
			}
			result, err := analysis.AnalyzeDelta(input.Rows, input.Spec, deltaSeed)
			if err != nil {
				return err
			}
			return json.NewEncoder(c.OutOrStdout()).Encode(map[string]any{modeSynthetic: true, "result": result})
		}
		if analysisBlocks != "" || analysisMetrics != "" || analysisCgroups != "" {
			if analysisFixture != "" || analysisBlocks == "" || analysisMetrics == "" || analysisCgroups == "" {
				return UsageError{fmt.Errorf("provide all CPU CSV inputs or a factorial fixture")}
			}
			blocks, err := os.Open(analysisBlocks)
			if err != nil {
				return err
			}
			defer func() { _ = blocks.Close() }()
			metrics, err := os.Open(analysisMetrics)
			if err != nil {
				return err
			}
			defer func() { _ = metrics.Close() }()
			cgroups, err := os.Open(analysisCgroups)
			if err != nil {
				return err
			}
			defer func() { _ = cgroups.Close() }()
			cells, err := cpuanalysis.JoinPhase(blocks, metrics, cgroups, analysisPhase)
			if err != nil {
				return err
			}
			if analysisFormat != jsonFormat && analysisFormat != csvFormat {
				return UsageError{fmt.Errorf("unsupported format")}
			}
			if analysisFormat == csvFormat {
				if analysisPhase != modeConfirmatory {
					return UsageError{fmt.Errorf("CSV requires confirmatory phase")}
				}
				return cpuanalysis.WriteSummaryCSV(c.OutOrStdout(), cells)
			}
			if analysisPhase == modePilot {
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
		if analysisFixture == "" {
			return UsageError{fmt.Errorf("--fixture or CPU CSV inputs required")}
		}
		if c.Flags().Changed(fieldPhase) {
			return UsageError{fmt.Errorf("--phase applies only to CPU CSV evidence")}
		}
		b, err := os.ReadFile(analysisFixture)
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
	}}
	analyze.Flags().StringVar(&deltaPath, "delta", "", "synthetic delta input JSON")
	analyze.Flags().Uint32Var(&deltaSeed, "seed", 20261024, "delta bootstrap seed")
	analyze.Flags().StringVar(&analysisFormat, "format", jsonFormat, "CPU summary output format")
	analyze.Flags().StringVar(&analysisPhase, fieldPhase, modeConfirmatory, "CPU evidence phase")
	analyze.Flags().StringVar(&analysisFixture, "fixture", "", "synthetic factorial fixture")
	analyze.Flags().StringVar(&analysisBlocks, "blocks", "", "synthetic CPU block CSV")
	analyze.Flags().StringVar(&analysisMetrics, "metrics", "", "synthetic CPU metrics CSV")
	analyze.Flags().StringVar(&analysisCgroups, "cgroups", "", "synthetic CPU cgroup CSV")
	experiment.AddCommand(analyze)
}
