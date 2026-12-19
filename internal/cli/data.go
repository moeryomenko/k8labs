package cli

import (
	"encoding/json"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/experiment/dataview"
)

func registerData(experiment *cobra.Command) {
	data := &cobra.Command{Use: "data"}

	var usageRoot, pruneRoot string

	usage := &cobra.Command{Use: "usage", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if usageRoot == "" {
			return UsageError{fmt.Errorf("--root is required")}
		}

		result, err := dataview.Measure(usageRoot)
		if err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).Encode(result)
	}}
	usage.Flags().StringVar(&usageRoot, "root", "", "absolute artifact root")

	prune := &cobra.Command{Use: "prune-preview", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if pruneRoot == "" {
			return UsageError{fmt.Errorf("--root is required")}
		}

		candidates, err := dataview.Preview(pruneRoot)
		if err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).
			Encode(map[string]any{"root": pruneRoot, "candidates": candidates, "deleted": false})
	}}
	prune.Flags().StringVar(&pruneRoot, "root", "", "absolute artifact root")
	data.AddCommand(usage, prune)
	experiment.AddCommand(data)
}
