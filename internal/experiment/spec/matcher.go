// Package spec contains suite-only evidence matchers.
package spec

import (
	"encoding/json"
	"fmt"

	"github.com/onsi/gomega/types"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
)

type placementMatcher struct{}

func HavePlacementEvidence() types.GomegaMatcher { return placementMatcher{} }
func (placementMatcher) Match(actual any) (bool, error) {
	b, err := json.Marshal(actual)
	if err != nil {
		return false, err
	}

	return evidence.ValidatePlacement(b) == nil, nil
}

func (placementMatcher) FailureMessage(actual any) string {
	return fmt.Sprintf("expected valid simulated placement evidence, got %+v", actual)
}

func (placementMatcher) NegatedFailureMessage(actual any) string {
	return fmt.Sprintf("expected invalid placement evidence, got %+v", actual)
}
