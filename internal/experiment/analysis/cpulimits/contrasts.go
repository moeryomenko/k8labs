package cpulimits

import (
	"errors"
	"math"
	"sort"
)

type Contrast struct {
	Family            string   `json:"family"`
	Workload          string   `json:"workload"`
	Metric            string   `json:"metric"`
	Control           string   `json:"control"`
	Treatment         string   `json:"treatment"`
	Condition         string   `json:"condition"`
	Margin            float64  `json:"margin"`
	PlannedFamilySize int      `json:"planned_family_size"`
	PairedBlocks      []string `json:"paired_blocks"`
	MissingBlocks     []string `json:"missing_blocks"`
	Decision          string   `json:"decision"`
	Estimate          *float64 `json:"estimate"`
	CILow             *float64 `json:"ci_low"`
	CIHigh            *float64 `json:"ci_high"`
	PValue            *float64 `json:"p_value,omitempty"`
	HolmThreshold     *float64 `json:"holm_threshold,omitempty"`
	HolmRejected      *bool    `json:"holm_rejected,omitempty"`
}
type family struct {
	name, control, treatment, condition string
	margin                              float64
	size                                int
}

// Analyze computes synthetic complete-pair summaries with planned-family Holm correction.
func Analyze(cells []Cell) ([]Contrast, error) {
	return analyze(cells, phaseConfirmatory, true)
}

// AnalyzeUnqualifiedPilot calculates descriptive intervals without decisions.
// It does not authenticate evidence or authorize any subsequent execution.
func AnalyzeUnqualifiedPilot(cells []Cell) ([]Contrast, error) {
	return analyze(cells, modePilot, false)
}

// AnalyzeUnqualifiedPhase produces descriptive intervals without decisions.
func AnalyzeUnqualifiedPhase(cells []Cell, phase string) ([]Contrast, error) {
	if phase != modePilot && phase != phaseConfirmatory {
		return nil, errors.New("unsupported phase")
	}

	return analyze(cells, phase, false)
}

func analyze(cells []Cell, phase string, synthetic bool) ([]Contrast, error) {
	if err := validateEvidenceCells(cells, phase, synthetic); err != nil {
		return nil, err
	}

	families := []family{
		{"limit_effect", fitLabel, burstableLowProfile, modeSolo, 0.05, 4},
		{"request_weight", "request-high", "request-low", valueContention, 0.05, 4},
		{"guaranteed_vs_burstable", burstableLowProfile, "guaranteed-low", valueContention, 0.05, 4},
		{valueThrottleGap, fitLabel, burstableLowProfile, modeSolo, 0.1, 8},
	}

	names, namesErr := collectWorkloadNames(cells, phase, synthetic)
	if namesErr != nil {
		return nil, namesErr
	}

	sort.Strings(names)

	out := []Contrast{}
	for _, f := range families {
		start := len(out)

		for _, workload := range names {
			c, err := buildContrast(cells, phase, synthetic, f, workload)
			if err != nil {
				return nil, err
			}

			out = append(out, c)
		}

		applyFamilyHolm(out, start, f)
	}

	return out, nil
}

func buildContrast(cells []Cell, phase string, synthetic bool, f family, workload string) (Contrast, error) {
	c := Contrast{
		Family:            f.name,
		Workload:          workload,
		Metric:            throughputMetric,
		Control:           f.control,
		Treatment:         f.treatment,
		Condition:         f.condition,
		Margin:            f.margin,
		PlannedFamilySize: f.size,
		PairedBlocks:      []string{},
		MissingBlocks:     []string{},
		Decision:          "incomplete",
	}

	ctrl, treat, lower, err := collectContrastValues(&c, cells, f, workload)
	if err != nil {
		return Contrast{}, err
	}

	blockset := map[string]bool{}
	for k := range ctrl {
		blockset[k] = true
	}

	for k := range treat {
		blockset[k] = true
	}

	logs, err := collectPairedLogRatios(&c, ctrl, treat, lower, blockset)
	if err != nil {
		return Contrast{}, err
	}

	if len(c.MissingBlocks) == 0 && len(logs) >= 3 {
		if err := calculateContrastInterval(phase, synthetic, &c, logs); err != nil {
			return Contrast{}, err
		}
	}

	return c, nil
}

func collectContrastValues(
	c *Contrast,
	cells []Cell,
	f family,
	workload string,
) (ctrl, treat map[string]*float64, lower bool, err error) {
	ctrl = map[string]*float64{}
	treat = map[string]*float64{}
	selectedMetric := ""

	for i := range cells {
		cell := &cells[i]
		if cell.Workload != workload || cell.Condition != f.condition {
			continue
		}

		if !policyInFamily(cell.Policy, f) {
			continue
		}

		metric, value, cellLower := contrastMetric(cell, f, workload)
		if selectedMetric != "" && selectedMetric != metric {
			return nil, nil, false, errors.New("mixed outcome metrics in paired contrast")
		}

		selectedMetric, c.Metric = metric, metric
		lower = lower || cellLower

		if cell.Policy == f.control {
			ctrl[cell.BlockID] = value
		}

		if cell.Policy == f.treatment {
			treat[cell.BlockID] = value
		}
	}

	return ctrl, treat, lower, nil
}

func policyInFamily(policy string, f family) bool {
	return policy == f.control || policy == f.treatment
}

func contrastMetric(cell *Cell, f family, workload string) (metric string, value *float64, lower bool) {
	if f.name == valueThrottleGap {
		return throttledPeriodRatioMetric, cell.ThrottledRatio, false
	}

	if (workload == valueIoBound || workload == hybridMode) && cell.Latency != nil {
		return latencyP99Metric, cell.Latency, true
	}

	return throughputMetric, cell.Throughput, false
}

func applyFamilyHolm(out []Contrast, start int, f family) {
	order := []int{}

	for i := start; i < len(out); i++ {
		if out[i].PValue != nil {
			order = append(order, i)
		}
	}

	sort.SliceStable(order, func(i, j int) bool { return *out[order[i]].PValue < *out[order[j]].PValue })

	stopped := false

	for rank, index := range order {
		c := &out[index]
		stopped = applyHolmDecision(f, stopped, rank, c)
	}
}

func collectPairedLogRatios(
	c *Contrast,
	ctrl, treat map[string]*float64,
	lower bool,
	blockset map[string]bool,
) ([]float64, error) {
	blocks := make([]string, 0, len(blockset))
	for b := range blockset {
		blocks = append(blocks, b)
	}

	sort.Strings(blocks)

	logs := []float64{}

	for _, b := range blocks {
		a, aok := ctrl[b]

		z, zok := treat[b]
		if !aok || !zok || a == nil || z == nil {
			c.MissingBlocks = append(c.MissingBlocks, b)
			continue
		}

		if *a <= 0 || *z <= 0 {
			return nil, errors.New("nonpositive paired value")
		}

		v := math.Log(*z) - math.Log(*a)
		if lower {
			v = -v
		}

		logs = append(logs, v)
		c.PairedBlocks = append(c.PairedBlocks, b)
	}

	return logs, nil
}

func calculateContrastInterval(phase string, synthetic bool, c *Contrast, logs []float64) error {
	mean := 0.0
	for _, v := range logs {
		mean += v
	}

	mean /= float64(len(logs))

	variance := 0.0
	for _, v := range logs {
		variance += (v - mean) * (v - mean)
	}

	se := math.Sqrt(variance / float64(len(logs)-1) / float64(len(logs)))
	half := studentQuantile(.975, len(logs)-1) * se

	est, low, high := math.Exp(mean), math.Exp(mean-half), math.Exp(mean+half)
	if invalidRatioInterval(est, low, high) {
		return errors.New("nonfinite contrast interval")
	}

	c.Estimate, c.CILow, c.CIHigh = &est, &low, &high

	p := 1.0
	if se == 0 && mean != 0 {
		p = 0
	} else if se > 0 {
		p = 2 * (1 - studentCDF(math.Abs(mean/se), len(logs)-1))
	}

	if synthetic {
		c.PValue = &p
		c.Decision = "inconclusive"
	} else {
		c.Decision = "unqualified descriptive"
		if phase == modePilot {
			c.Decision = "pilot descriptive"
		}
	}

	return nil
}

func applyHolmDecision(f family, stopped bool, rank int, c *Contrast) bool {
	threshold := 0.05 / float64(f.size-rank)

	reject := !stopped && *c.PValue <= threshold
	if !reject {
		stopped = true
	}

	c.HolmThreshold = &threshold
	c.HolmRejected = &reject

	band := math.Log(1 + f.margin)
	switch {
	case reject && *c.Estimate >= 1+f.margin:
		c.Decision = "improvement"
	case reject && *c.Estimate <= 1/(1+f.margin):
		c.Decision = "regression"
	case math.Log(*c.CILow) >= -band && math.Log(*c.CIHigh) <= band:
		c.Decision = "equivalent"
	}

	return stopped
}

func collectWorkloadNames(cells []Cell, phase string, synthetic bool) ([]string, error) {
	workloads := map[string]bool{}
	seen := map[string]bool{}

	for i := range cells {
		c := &cells[i]
		if c.Synthetic != synthetic || c.Phase != phase || c.BlockID == "" || c.CellID == "" {
			return nil, errors.New("invalid cell")
		}

		id := c.RunID + "/" + c.BlockID + "/" + c.CellID
		if seen[id] {
			return nil, errors.New("duplicate cell")
		}

		seen[id] = true
		workloads[c.Workload] = true
	}

	names := []string{}
	for n := range workloads {
		names = append(names, n)
	}

	return names, nil
}

func invalidRatioInterval(est, low, high float64) bool {
	return est <= 0 || low <= 0 || high <= 0 || math.IsInf(est, 0) || math.IsInf(low, 0) || math.IsInf(high, 0) ||
		math.IsNaN(est) ||
		math.IsNaN(low) ||
		math.IsNaN(high)
}
