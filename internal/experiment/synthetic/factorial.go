// Package synthetic defines an offline, synthetic-only analysis handoff.
package synthetic

import (
	"encoding/json"
	"errors"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	"github.com/moeryomenko/k8labs/internal/release"
)

type Descriptor struct {
	Format      string           `json:"format"`
	Release     release.Manifest `json:"release"`
	Directory   string           `json:"directory"`
	Fixture     string           `json:"fixture"`
	FixtureHash string           `json:"fixture_sha256"`
}

type Result struct {
	Format      string                   `json:"format"`
	Synthetic   bool                     `json:"synthetic"`
	FixtureHash string                   `json:"fixture_sha256"`
	Analysis    analysis.FactorialResult `json:"analysis"`
}

// Analyze only accepts explicitly synthetic inputs and returns a synthetic
// statistical result. It never grants confirmatory or live eligibility.
func Analyze(raw []byte, digest string) (Result, error) {
	var input struct {
		Synthetic bool                    `json:"synthetic"`
		Rows      []analysis.FactorialRow `json:"rows"`
	}
	if err := json.Unmarshal(raw, &input); err != nil {
		return Result{}, err
	}

	if !input.Synthetic || len(input.Rows) == 0 {
		return Result{}, errors.New("synthetic observations required")
	}

	result, err := analysis.AnalyzeFactorial(input.Rows)
	if err != nil {
		return Result{}, err
	}

	return Result{Format: "k8labs.synthetic-factorial/v1", Synthetic: true, FixtureHash: digest, Analysis: result}, nil
}
