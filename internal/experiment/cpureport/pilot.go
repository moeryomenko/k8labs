// Package cpureport renders unqualified offline CPU-limit evidence.
package cpureport

import (
	"errors"
	"fmt"
	"html"
	"math"
	"strings"

	analysis "github.com/moeryomenko/k8labs/internal/experiment/analysis/cpulimits"
)

type Pilot struct {
	Status     string              `json:"status"`
	Admissible bool                `json:"admissible"`
	Phase      string              `json:"phase"`
	Cells      []analysis.Cell     `json:"cells"`
	Contrasts  []analysis.Contrast `json:"contrasts"`
}

// RenderPilot never presents descriptive analysis as an admission decision.
func RenderPilot(p Pilot) (string, error) {
	if p.Status != statusUNQUALIFIED || p.Admissible || p.Phase != modePilot {
		return "", errors.New("report requires unqualified pilot evidence")
	}

	if len(p.Cells) == 0 {
		return "# CPU-limits pilot: NOT MEASURED\n\nNo complete pilot cells were supplied. No performance result can be inferred.\n", nil
	}

	blocks := map[string]bool{}
	if err := collectPilotBlocks(p, blocks); err != nil {
		return "", err
	}

	var out strings.Builder
	fmt.Fprintf(
		&out,
		"# CPU-limits pilot descriptive results\n\nUNQUALIFIED: provenance is not established; these results do not authorize a confirmatory run.\n\n## Campaign coverage\n\n- Complete cells: %d\n- Blocks represented: %d\n\n## Paired descriptive estimates\n\n| family | workload | metric | estimate | 95%% interval | paired blocks |\n|---|---|---|---:|---|---:|\n",
		len(p.Cells),
		len(blocks),
	)

	number := func(v *float64) (string, error) {
		if v == nil {
			return "not available", nil
		}

		if math.IsNaN(*v) || math.IsInf(*v, 0) {
			return "", errors.New("nonfinite estimate")
		}

		return fmt.Sprintf("%.6f", *v), nil
	}

	return renderPilotContrasts(p, &out, number)
}

func renderPilotContrasts(p Pilot, out *strings.Builder, number func(v *float64) (string, error)) (string, error) {
	for contrastIndex := range p.Contrasts {
		c := &p.Contrasts[contrastIndex]
		if c.Decision != "pilot descriptive" && c.Decision != "incomplete" || c.PValue != nil || c.HolmThreshold != nil ||
			c.HolmRejected != nil {
			return "", errors.New("confirmatory decision in pilot report")
		}

		est, err := number(c.Estimate)
		if err != nil {
			return "", err
		}

		low, err := number(c.CILow)
		if err != nil {
			return "", err
		}

		high, err := number(c.CIHigh)
		if err != nil {
			return "", err
		}

		fmt.Fprintf(
			out,
			"| %s | %s | %s | %s | %s to %s | %d |\n",
			escape(c.Family),
			escape(c.Workload),
			escape(c.Metric),
			est,
			low,
			high,
			len(c.PairedBlocks),
		)
	}

	out.WriteString(
		"\n## Limitations\n\n- Pilot estimates are descriptive, not confirmatory.\n- Missing observations are not zero and are not filled.\n- These calculations do not establish provenance, cleanup, or execution eligibility.\n",
	)

	return out.String(), nil
}

func collectPilotBlocks(p Pilot, blocks map[string]bool) error {
	for i := range p.Cells {
		c := &p.Cells[i]
		if c.BlockID == "" || c.Phase != modePilot || c.Synthetic {
			return errors.New("invalid pilot cell")
		}

		blocks[c.BlockID] = true
	}

	return nil
}

func escape(s string) string {
	s = html.EscapeString(s)
	r := strings.NewReplacer("\\", "\\\\", "|", "\\|", "[", "\\[", "]", "\\]", "`", "\\`", "\n", " ", "\r", " ")

	return r.Replace(s)
}
