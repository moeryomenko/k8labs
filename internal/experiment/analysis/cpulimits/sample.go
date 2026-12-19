package cpulimits

import (
	"errors"
	"math"
	"sort"

	design "github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

type SizingScenario struct {
	Family             string   `json:"family"`
	Workload           string   `json:"workload"`
	Control            string   `json:"control"`
	Treatment          string   `json:"treatment"`
	Condition          string   `json:"condition"`
	Margin             float64  `json:"margin"`
	PlannedFamilySize  int      `json:"planned_family_size"`
	PairedBlocks       []string `json:"paired_blocks"`
	MissingBlocks      []string `json:"missing_blocks"`
	Power              float64  `json:"power"`
	SDUpperConfidence  float64  `json:"sd_upper_confidence"`
	Status             string   `json:"status"`
	SDUpper            *float64 `json:"sd_upper,omitempty"`
	RequiredBlocks     *int     `json:"required_blocks"`
	ConfirmatoryBlocks *int     `json:"confirmatory_blocks"`
	Underpowered       bool     `json:"underpowered"`
}
type SizingResult struct {
	Protocol          string           `json:"protocol"`
	Phase             string           `json:"phase"`
	Status            string           `json:"status"`
	Power             float64          `json:"power"`
	SDUpperConfidence float64          `json:"sd_upper_confidence"`
	Cap               int              `json:"cap"`
	Scenarios         []SizingScenario `json:"scenarios"`
}

func normalQuantile(p float64) float64 { return math.Sqrt2 * math.Erfinv(2*p-1) }
func SampleSizes(cells []Cell) (SizingResult, error) {
	return sampleSizes(cells, true)
}

// UnqualifiedSizing is descriptive only and cannot authorize a frozen design.
type UnqualifiedSizing struct {
	Status     string       `json:"status"`
	Admissible bool         `json:"admissible"`
	Estimate   SizingResult `json:"estimate"`
}

// SizeUnqualifiedPilot computes historical estimates without claiming provenance.
func SizeUnqualifiedPilot(cells []Cell) (UnqualifiedSizing, error) {
	result, err := sampleSizes(cells, false)
	if err != nil {
		return UnqualifiedSizing{}, err
	}

	if result.Status == "PASS" && len(result.Scenarios) == 16 && completePilotBlocks(cells) {
		result.Status = "COMPLETE"
	} else {
		result.Status = "INCOMPLETE"
	}

	return UnqualifiedSizing{Status: "UNQUALIFIED", Admissible: false, Estimate: result}, nil
}

func completePilotBlocks(cells []Cell) bool {
	blocks := make(map[string]int)

	for i := range cells {
		cell := &cells[i]
		blocks[cell.BlockID]++
	}

	if len(blocks) < 3 {
		return false
	}

	for _, count := range blocks {
		if count != len(design.Cells()) {
			return false
		}
	}

	return true
}

func sampleSizes(cells []Cell, synthetic bool) (SizingResult, error) {
	if err := validateEvidenceCells(cells, modePilot, synthetic); err != nil {
		return SizingResult{}, err
	}

	families := []family{
		{"limit_effect", fitLabel, burstableLowProfile, modeSolo, 0.05, 4},
		{"request_weight", "request-high", "request-low", valueContention, 0.05, 4},
		{"guaranteed_vs_burstable", burstableLowProfile, "guaranteed-low", valueContention, 0.05, 4},
		{valueThrottleGap, fitLabel, burstableLowProfile, modeSolo, 0.1, 8},
	}

	result := SizingResult{
		Protocol:          cpuLimitsSchema,
		Phase:             modePilot,
		Status:            "PASS",
		Power:             .9,
		SDUpperConfidence: .95,
		Cap:               6,
	}
	if !completePilotBlocks(cells) {
		result.Status = "FAIL"
	}

	names := sampleWorkloadNames(cells)
	for _, f := range families {
		for _, name := range names {
			entry, logs, err := buildSizingScenario(cells, f, name)
			if err != nil {
				return SizingResult{}, err
			}

			if len(entry.MissingBlocks) > 0 || len(logs) < 3 {
				result.Status = "FAIL"
				result.Scenarios = append(result.Scenarios, entry)

				continue
			}

			if err := estimateRequiredBlocks(f, &entry, logs); err != nil {
				return SizingResult{}, err
			}

			result.Scenarios = append(result.Scenarios, entry)
		}
	}

	return result, nil
}

func sampleWorkloadNames(cells []Cell) []string {
	namesSet := map[string]bool{}

	for i := range cells {
		c := &cells[i]
		namesSet[c.Workload] = true
	}

	names := make([]string, 0, len(namesSet))
	for n := range namesSet {
		names = append(names, n)
	}

	sort.Strings(names)

	return names
}

func buildSizingScenario(cells []Cell, f family, name string) (SizingScenario, []float64, error) {
	entry := SizingScenario{
		Family:            f.name,
		Workload:          name,
		Control:           f.control,
		Treatment:         f.treatment,
		Condition:         f.condition,
		Margin:            f.margin,
		PlannedFamilySize: f.size,
		PairedBlocks:      []string{},
		MissingBlocks:     []string{},
		Power:             .9,
		SDUpperConfidence: .95,
		Status:            "incomplete",
	}
	ctrl := map[string]float64{}
	treat := map[string]float64{}
	lower := false
	selectedMetric := ""

	for i := range cells {
		c := &cells[i]
		if !sizingCellMatches(c, f, name) {
			continue
		}

		metric, v, cellLower := sizingCellValue(c, f, name)
		if selectedMetric != "" && selectedMetric != metric {
			return SizingScenario{}, nil, errors.New("mixed outcome metrics in paired sizing")
		}

		selectedMetric = metric
		lower = lower || cellLower

		if v == nil || *v <= 0 {
			continue
		}

		recordSizingValue(c, *v, f, ctrl, treat)
	}

	logs := collectSizingLogRatios(&entry, ctrl, treat, lower)

	return entry, logs, nil
}

func sizingCellMatches(c *Cell, f family, name string) bool {
	return (c.Workload == name && c.Condition == f.condition) && (c.Policy == f.control || c.Policy == f.treatment)
}

func sizingCellValue(c *Cell, f family, name string) (metric string, value *float64, lower bool) {
	if f.name == valueThrottleGap {
		return throttledPeriodRatioMetric, c.ThrottledRatio, false
	}

	if (name == valueIoBound || name == hybridMode) && c.Latency != nil {
		return latencyP99Metric, c.Latency, true
	}

	return throughputMetric, c.Throughput, false
}

func recordSizingValue(c *Cell, value float64, f family, ctrl, treat map[string]float64) {
	if c.Policy == f.control {
		ctrl[c.BlockID] = value
	}

	if c.Policy == f.treatment {
		treat[c.BlockID] = value
	}
}

func estimateRequiredBlocks(f family, entry *SizingScenario, logs []float64) error {
	mean := 0.0
	for _, v := range logs {
		mean += v
	}

	mean /= float64(len(logs))

	variance := 0.0
	for _, v := range logs {
		variance += (v - mean) * (v - mean)
	}

	variance /= float64(len(logs) - 1)
	df := float64(len(logs) - 1)
	z := normalQuantile(.05)
	chi := math.Max(df*math.Pow(1-2/(9*df)+z*math.Sqrt(2/(9*df)), 3), 1e-12)
	upper := math.Sqrt(df * variance / chi)
	required := 3

	if upper > 0 {
		estimate := math.Pow((normalQuantile(1-.05/float64(f.size))+normalQuantile(.9))*upper/math.Log1p(f.margin), 2)
		if estimate > float64(math.MaxInt) {
			return errors.New("sample size overflow")
		}

		required = max(int(math.Ceil(estimate)), 3)
	}

	capped := min(required, 6)
	entry.Status = statusComplete
	entry.SDUpper = &upper
	entry.RequiredBlocks = &required
	entry.ConfirmatoryBlocks = &capped
	entry.Underpowered = required > 6

	return nil
}

func collectSizingLogRatios(entry *SizingScenario, ctrl, treat map[string]float64, lower bool) []float64 {
	blockset := map[string]bool{}
	for b := range ctrl {
		blockset[b] = true
	}

	for b := range treat {
		blockset[b] = true
	}

	blocks := make([]string, 0, len(blockset))
	for b := range blockset {
		blocks = append(blocks, b)
	}

	sort.Strings(blocks)

	logs := []float64{}

	for _, b := range blocks {
		a, aok := ctrl[b]

		z, zok := treat[b]
		if !aok || !zok {
			entry.MissingBlocks = append(entry.MissingBlocks, b)
			continue
		}

		v := math.Log(z) - math.Log(a)
		if lower {
			v = -v
		}

		logs = append(logs, v)
		entry.PairedBlocks = append(entry.PairedBlocks, b)
	}

	return logs
}
