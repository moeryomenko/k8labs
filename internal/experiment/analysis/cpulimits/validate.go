package cpulimits

import (
	"errors"

	design "github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

func validateEvidenceCells(cells []Cell, phase string, synthetic bool) error {
	if len(cells) == 0 {
		return errors.New("missing cells")
	}

	known := map[string]design.Cell{}
	for _, c := range design.Cells() {
		known[c.ID] = c
	}

	run := ""
	seen := map[string]bool{}

	for i := range cells {
		c := &cells[i]

		d, ok := known[c.CellID]
		if invalidEvidenceCell(phase, synthetic, c, d, ok) {
			return errors.New("unknown cell or wrong phase")
		}

		if run == "" {
			run = c.RunID
		}

		if c.RunID != run {
			return errors.New("mixed runs")
		}

		key := c.BlockID + "/" + c.CellID
		if seen[key] {
			return errors.New("duplicate cell")
		}

		seen[key] = true
	}

	return nil
}

func invalidEvidenceCell(phase string, synthetic bool, c *Cell, d design.Cell, ok bool) bool {
	return c.Synthetic != synthetic || c.Phase != phase || !ok || c.Workload != d.Workload || c.Policy != d.Policy ||
		c.Condition != d.Condition ||
		c.RunID == "" ||
		c.BlockID == ""
}
