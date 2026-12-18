package cpulimits

import (
	"errors"
	"math"
	"sort"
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
	if err := validateCells(cells, "pilot"); err != nil {
		return SizingResult{}, err
	}
	families := []family{{"limit_effect", "fit", "burstable-low", "solo", 0.05, 4}, {"request_weight", "request-high", "request-low", "contention", 0.05, 4}, {"guaranteed_vs_burstable", "burstable-low", "guaranteed-low", "contention", 0.05, 4}, {"throttle_gap", "fit", "burstable-low", "solo", 0.1, 8}}
	result := SizingResult{Protocol: "cpu-limits-v1", Phase: "pilot", Status: "PASS", Power: .9, SDUpperConfidence: .95, Cap: 6}
	namesSet := map[string]bool{}
	for _, c := range cells {
		if !c.Synthetic || c.Phase != "pilot" {
			return result, errors.New("only synthetic pilot supported")
		}
		namesSet[c.Workload] = true
	}
	names := []string{}
	for n := range namesSet {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, f := range families {
		for _, name := range names {
			entry := SizingScenario{Family: f.name, Workload: name, Control: f.control, Treatment: f.treatment, Condition: f.condition, Margin: f.margin, PlannedFamilySize: f.size, PairedBlocks: []string{}, MissingBlocks: []string{}, Power: .9, SDUpperConfidence: .95, Status: "incomplete"}
			ctrl := map[string]float64{}
			treat := map[string]float64{}
			lower := false
			for _, c := range cells {
				if c.Workload != name || c.Condition != f.condition {
					continue
				}
				v := c.Throughput
				if f.name == "throttle_gap" {
					v = c.ThrottledRatio
				} else if (name == "io-bound" || name == "hybrid") && c.Latency != nil {
					v = c.Latency
					lower = true
				}
				if v == nil || *v <= 0 {
					continue
				}
				switch c.Policy {
				case f.control:
					ctrl[c.BlockID] = *v
				case f.treatment:
					treat[c.BlockID] = *v
				}
			}
			blockset := map[string]bool{}
			for b := range ctrl {
				blockset[b] = true
			}
			for b := range treat {
				blockset[b] = true
			}
			blocks := []string{}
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
				v := math.Log(z / a)
				if lower {
					v = -v
				}
				logs = append(logs, v)
				entry.PairedBlocks = append(entry.PairedBlocks, b)
			}
			if len(entry.MissingBlocks) > 0 || len(logs) < 3 {
				result.Status = "FAIL"
				result.Scenarios = append(result.Scenarios, entry)
				continue
			}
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
					return result, errors.New("sample size overflow")
				}
				required = max(int(math.Ceil(estimate)), 3)
			}
			capped := min(required, 6)
			entry.Status = "complete"
			entry.SDUpper = &upper
			entry.RequiredBlocks = &required
			entry.ConfirmatoryBlocks = &capped
			entry.Underpowered = required > 6
			result.Scenarios = append(result.Scenarios, entry)
		}
	}
	return result, nil
}
