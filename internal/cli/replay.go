// Package cli implements the offline experiment command surface.
package cli

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
)

func registerReplay(experiment *cobra.Command) {
	var planPath, fixturePath string

	replay := &cobra.Command{Use: "replay", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if planPath == "" || fixturePath == "" {
			return UsageError{fmt.Errorf("--plan and --fixture are required")}
		}

		if e := validatePlan(planPath); e != nil {
			return e
		}

		f, e := os.ReadFile(fixturePath)
		if e != nil {
			return e
		}

		r, e := placement.Replay(c.Context(), f)
		if e != nil {
			return e
		}

		enc := json.NewEncoder(c.OutOrStdout())
		enc.SetIndent("", "  ")

		return enc.Encode(r)
	}}
	replay.Flags().StringVar(&planPath, planCommand, "", "design path")
	replay.Flags().StringVar(&fixturePath, "fixture", "", "synthetic observation path")

	experiment.AddCommand(replay)
	registerFreeze(experiment)
}

func registerFreeze(experiment *cobra.Command) {
	var freezePlan, freezeFixture, freezeOut string

	freeze := &cobra.Command{Use: "freeze", Args: args(0), RunE: func(c *cobra.Command, _ []string) error {
		if freezePlan == "" || freezeFixture == "" || freezeOut == "" {
			return UsageError{fmt.Errorf("--plan, --fixture and --out are required")}
		}

		if err := validatePlan(freezePlan); err != nil {
			return err
		}

		planBytes, err := os.ReadFile(freezePlan)
		if err != nil {
			return err
		}

		fixtureBytes, err := os.ReadFile(freezeFixture)
		if err != nil {
			return err
		}

		sim, err := placement.PrepareSimulation(fixtureBytes)
		if err != nil {
			return err
		}

		b := binding.Simulated(evidence.Hash(planBytes), evidence.Hash(fixtureBytes), sim.Workers)

		canonical, digest, err := binding.Freeze(b)
		if err != nil {
			return err
		}

		if err := evidence.WriteNewBytes(freezeOut, canonical); err != nil {
			return err
		}

		return json.NewEncoder(c.OutOrStdout()).
			Encode(map[string]any{modeSynthetic: true, "binding_sha256": digest, pathKey: freezeOut})
	}}
	freeze.Flags().StringVar(&freezePlan, planCommand, "", "smoke design")
	freeze.Flags().StringVar(&freezeFixture, "fixture", "", "synthetic fixture")
	freeze.Flags().StringVar(&freezeOut, "out", "", "synthetic binding path")
	experiment.AddCommand(freeze)
}
