// Package attempt validates block identities and can reserve an isolated
// whole-block replacement. It performs no measurement dispatch or cleanup.
package attempt

import (
	"encoding/hex"
	"errors"
	"fmt"
)

type Cell struct {
	ID        string `json:"id"`
	AttemptID string `json:"attempt_id"`
	State     string `json:"state"`
}
type Attempt struct {
	Format          string `json:"format"`
	RunID           string `json:"run_id"`
	BlockID         string `json:"block_id"`
	AttemptID       string `json:"attempt_id"`
	DesignDigest    string `json:"design_sha256"`
	BindingDigest   string `json:"binding_sha256"`
	State           string `json:"state"`
	CleanupVerified bool   `json:"cleanup_verified"`
	Cells           []Cell `json:"cells"`
}

func digest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, e := hex.DecodeString(s)
	return e == nil
}

// Validate refuses cells from other attempts or unplanned/missing identities.
func Validate(a Attempt, planned []string) error {
	if a.Format != attemptSchemaV1 || a.RunID == "" || a.BlockID == "" || a.AttemptID == "" || !digest(a.DesignDigest) || !digest(a.BindingDigest) {
		return errors.New("invalid attempt identity")
	}
	switch a.State {
	case statusReserved, "started", statusInterrupted, valueInvalid, "dirty", statusComplete:
	default:
		return errors.New("invalid attempt state")
	}
	expected := map[string]bool{}
	for _, id := range planned {
		if id == "" || expected[id] {
			return errors.New("invalid planned cells")
		}
		expected[id] = true
	}
	if len(expected) == 0 {
		return errors.New("empty planned block")
	}
	if a.State == statusReserved && (len(a.Cells) != 0 || a.CleanupVerified) {
		return errors.New("reserved attempt contains execution evidence")
	}
	seen := map[string]bool{}
	for _, cell := range a.Cells {
		if !expected[cell.ID] || seen[cell.ID] || cell.AttemptID != a.AttemptID {
			return errors.New("unplanned, duplicate or mixed-attempt cell")
		}
		seen[cell.ID] = true
		switch cell.State {
		case "started", "interrupted", "invalid", "complete":
		default:
			return fmt.Errorf("invalid cell state %q", cell.State)
		}
		if a.State == "complete" && cell.State != "complete" {
			return errors.New("complete block contains incomplete cell")
		}
	}
	if a.State == statusComplete && (!a.CleanupVerified || len(seen) != len(expected)) {
		return errors.New("complete block lacks cells or verified cleanup")
	}
	return nil
}

// ReplacementAllowed never permits redispatch under the original attempt ID.
func ReplacementAllowed(original Attempt, replacementID string, policyAllows, baselineVerified bool) error {
	if replacementID == "" || replacementID == original.AttemptID || !policyAllows || !baselineVerified || !original.CleanupVerified {
		return errors.New("replacement not eligible")
	}
	if original.State != statusInterrupted && original.State != valueInvalid {
		return errors.New("original attempt cannot be replaced")
	}
	return nil
}
