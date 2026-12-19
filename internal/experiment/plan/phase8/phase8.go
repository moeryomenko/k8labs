// Package phase8 plans the explicitly budgeted CPU-limits factorial campaign.
package phase8

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"sort"
)

type Factor struct {
	Name   string `json:"name"`
	Levels []int  `json:"levels"`
}
type Config struct {
	Repetitions           int   `json:"repetitions"`
	Seed                  int64 `json:"seed"`
	BudgetCap             int   `json:"budget_cap"`
	Confirmed             bool  `json:"confirmed"`
	AllowFractional       bool  `json:"allow_fractional"`
	SecondsPerTrial       int   `json:"seconds_per_trial"`
	CPUMillicoresPerTrial int   `json:"cpu_millicores_per_trial"`
}
type BlockCell struct {
	ID      string         `json:"id"`
	Factors map[string]int `json:"factors"`
}
type Block struct {
	ID           string      `json:"id"`
	OrderedCells []BlockCell `json:"ordered_cells"`
}
type Plan struct {
	Format                       string           `json:"format"`
	Case                         string           `json:"case"`
	Phase                        string           `json:"phase"`
	Factors                      []Factor         `json:"factors"`
	Config                       Config           `json:"config"`
	Blocks                       []Block          `json:"blocks"`
	Unresolved                   []string         `json:"unresolved"`
	Exclusions                   []string         `json:"exclusions"`
	Claims                       []string         `json:"claims"`
	Design                       string           `json:"design"`
	Ordering                     string           `json:"ordering"`
	FullCells                    int              `json:"full_cells"`
	Cells                        []map[string]int `json:"cells"`
	TotalTrials                  int              `json:"total_trials"`
	EstimatedSeconds             int64            `json:"estimated_seconds"`
	EstimatedCPUMillicoreSeconds int64            `json:"estimated_cpu_millicore_seconds"`
	Seed                         int64            `json:"seed"`
	Repetitions                  int              `json:"repetitions"`
	Executable                   bool             `json:"executable"`
}

var ErrBudget = errors.New("campaign exceeds budget")

// Compile uses a versioned Go ordering. Historical orders require saved-order import.
func Compile(factors []Factor, cfg Config) (Plan, error) {
	if err := validateCampaignConfig(factors, cfg); err != nil {
		return Plan{}, err
	}

	products, err := expandFactorialProducts(factors)
	if err != nil {
		return Plan{}, err
	}

	full := len(products)
	if cfg.Repetitions > math.MaxInt/full {
		return Plan{}, errors.New("trial count overflow")
	}

	cells, design, err := selectCampaignCells(products, cfg)
	if err != nil {
		return Plan{}, err
	}

	total := len(cells) * cfg.Repetitions
	if total > 100000 {
		return Plan{}, errors.New("planned trial count too large")
	}

	seconds, err := campaignEstimate(total, cfg)
	if err != nil {
		return Plan{}, err
	}

	blocks := buildCampaignBlocks(cfg.Repetitions, cells)

	return Plan{
		Format:                       "k8labs.phase8-preview/v1",
		Case:                         "cpu-limits/phase8",
		Phase:                        "preview",
		Factors:                      factors,
		Config:                       cfg,
		Blocks:                       blocks,
		Unresolved:                   []string{"factor units", "workload identity", "verified binding"},
		Exclusions:                   []string{"incomplete blocks", "synthetic evidence from confirmatory analysis"},
		Claims:                       []string{"lab", "workload-cluster"},
		Design:                       design,
		Ordering:                     "phase8-sha256/v1",
		FullCells:                    full,
		Cells:                        cells,
		TotalTrials:                  total,
		EstimatedSeconds:             seconds,
		EstimatedCPUMillicoreSeconds: seconds * int64(cfg.CPUMillicoresPerTrial),
		Seed:                         cfg.Seed,
		Repetitions:                  cfg.Repetitions,
		Executable:                   false,
	}, nil
}

func validateCampaignConfig(factors []Factor, cfg Config) error {
	if cfg.Repetitions < 1 || cfg.BudgetCap < 1 || cfg.SecondsPerTrial < 1 || cfg.CPUMillicoresPerTrial < 1 ||
		len(factors) == 0 {
		return errors.New("invalid campaign configuration")
	}

	return nil
}

type rankedCell struct {
	key  [32]byte
	cell map[string]int
}

func selectCampaignCells(products []map[string]int, cfg Config) (cells []map[string]int, design string, err error) {
	total := len(products) * cfg.Repetitions

	fractional := total > cfg.BudgetCap && cfg.AllowFractional
	if total > cfg.BudgetCap && !fractional && !cfg.Confirmed {
		return nil, "", ErrBudget
	}

	baseline := products[0]
	if fractional {
		products = products[1:]
	}

	rankedCells := rankCampaignCells(products, cfg.Seed)
	cells = []map[string]int{}
	design = "full"

	if fractional {
		limit := cfg.BudgetCap / cfg.Repetitions
		if limit < 2 {
			return nil, "", ErrBudget
		}

		cells = append(cells, baseline)
		rankedCells = rankedCells[:limit-1]
		design = "fractional"
	}

	for _, cell := range rankedCells {
		cells = append(cells, cell.cell)
	}

	return cells, design, nil
}

func rankCampaignCells(products []map[string]int, seed int64) []rankedCell {
	ranked := make([]rankedCell, 0, len(products))
	for _, cell := range products {
		b, _ := json.Marshal(cell)
		key := sha256.Sum256(append([]byte(fmt.Sprintf("phase8-sha256/v1:%d:", seed)), b...))
		ranked = append(ranked, rankedCell{key: key, cell: cell})
	}

	sort.Slice(ranked, func(i, j int) bool { return string(ranked[i].key[:]) < string(ranked[j].key[:]) })

	return ranked
}

func campaignEstimate(total int, cfg Config) (int64, error) {
	if int64(total) > math.MaxInt64/int64(cfg.SecondsPerTrial) {
		return 0, errors.New("estimate overflow")
	}

	seconds := int64(total) * int64(cfg.SecondsPerTrial)
	if seconds > math.MaxInt64/int64(cfg.CPUMillicoresPerTrial) {
		return 0, errors.New("estimate overflow")
	}

	return seconds, nil
}

func buildCampaignBlocks(repetitions int, cells []map[string]int) []Block {
	blocks := make([]Block, 0, repetitions)
	for i := 0; i < repetitions; i++ {
		id := fmt.Sprintf("b%03d", i+1)

		block := Block{ID: id}
		for j, cell := range cells {
			block.OrderedCells = append(
				block.OrderedCells,
				BlockCell{ID: fmt.Sprintf("%s-p%03d", id, j+1), Factors: cell},
			)
		}

		blocks = append(blocks, block)
	}

	return blocks
}

func expandFactorialProducts(factors []Factor) ([]map[string]int, error) {
	names := map[string]bool{}
	products := []map[string]int{{}}

	for _, factor := range factors {
		if factor.Name == "" || names[factor.Name] || len(factor.Levels) < 2 {
			return nil, errors.New("invalid factor")
		}

		names[factor.Name] = true
		if len(products) > 100000/len(factor.Levels) {
			return nil, errors.New("factorial too large")
		}

		seen := map[int]bool{}
		next := []map[string]int{}

		for _, prior := range products {
			for _, value := range factor.Levels {
				cell := map[string]int{}
				maps.Copy(cell, prior)
				cell[factor.Name] = value
				next = append(next, cell)
			}
		}

		for _, v := range factor.Levels {
			if seen[v] {
				return nil, errors.New("duplicate factor level")
			}

			seen[v] = true
		}

		products = next
	}

	return products, nil
}
