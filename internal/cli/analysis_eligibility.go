package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
)

// registerAnalysisEligibility adds a validation-only guard; it does not
// admit, promote, or dispatch a live block.
func registerAnalysisEligibility(experiment *cobra.Command) {
	var evidencePath string

	cmd := &cobra.Command{
		Use:  "validate-analysis-eligibility",
		Args: args(0),
		RunE: func(c *cobra.Command, _ []string) error {
			if evidencePath == "" {
				return UsageError{fmt.Errorf("--evidence is required")}
			}

			f, err := os.Open(evidencePath)
			if err != nil {
				return err
			}

			defer func() { _ = f.Close() }()

			data, err := io.ReadAll(io.LimitReader(f, (16<<20)+1))
			if err != nil {
				return err
			}

			if len(data) > 16<<20 {
				return fmt.Errorf("evidence exceeds limit")
			}

			input, err := analysis.ParseConfirmatoryEvidence(data)
			if err != nil {
				return err
			}

			if err := analysis.ValidateConfirmatoryEvidence(input); err != nil {
				return err
			}

			return json.NewEncoder(c.OutOrStdout()).
				Encode(map[string]any{statusValid: true, "promotion_performed": false, "live_admission_qualified": false})
		},
	}
	cmd.Flags().StringVar(&evidencePath, "evidence", "", "frozen-design evidence envelope")
	experiment.AddCommand(cmd)
}
