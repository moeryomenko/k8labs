package plan

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/moeryomenko/k8labs/experiment/dsl"
)

type FactorialCell struct {
	ID                string            `json:"id"`
	Factors           map[string]string `json:"factors"`
	ObserverDirectory string            `json:"observer_directory"`
}
type FactorialBlock struct {
	ID           string          `json:"id"`
	OrderedCells []FactorialCell `json:"ordered_cells"`
}
type CostEstimate struct {
	Cells      int    `json:"cells"`
	DurationMS *int64 `json:"duration_ms"`
}
type FactorialPreview struct {
	Exclusions []string          `json:"exclusions"`
	Units      map[string]string `json:"units"`
	Cost       CostEstimate      `json:"cost"`
	Protocol   *dsl.Protocol     `json:"protocol,omitempty"`
	Format     string            `json:"format"`
	Case       string            `json:"case"`
	Revision   int               `json:"revision"`
	Phase      string            `json:"phase"`
	Seed       int64             `json:"seed"`
	Ordering   string            `json:"ordering"`
	Executable bool              `json:"executable"`
	Unresolved []string          `json:"unresolved"`
	Claims     []string          `json:"claims"`
	Metric     dsl.Metric        `json:"metric"`
	Blocks     []FactorialBlock  `json:"blocks"`
}

// CompileFactorial previews one block of a scheduler-by-policy protocol.
// A frozen sample count, quota, workload and verified binding are still needed.
func CompileFactorial(p dsl.Protocol, seed int64) ([]byte, error) {
	return compileFactorial(p, seed, 12)
}

// CompileFactorialBlocks renders the separately frozen confirmatory block count.
func CompileFactorialBlocks(p dsl.Protocol, seed int64, blocks int) ([]byte, error) {
	if blocks < 12 || blocks%12 != 0 || blocks > 12000 {
		return nil, fmt.Errorf("invalid frozen confirmatory block count")
	}

	return compileFactorial(p, seed, blocks)
}

func compileFactorial(p dsl.Protocol, seed int64, blockCount int) ([]byte, error) {
	if invalidFactorialProtocol(&p) {
		return nil, fmt.Errorf("invalid scheduler protocol")
	}

	if len(p.Factors[0].Values) == 0 || len(p.Factors[1].Values) != 2 || p.Factors[1].Values[0] != "unlimited" ||
		p.Factors[1].Values[1] != "limited" {
		return nil, fmt.Errorf("invalid scheduler or policy values")
	}

	return buildFactorialPreview(&p, seed, blockCount)
}

func buildFactorialPreview(p *dsl.Protocol, seed int64, blockCount int) ([]byte, error) {
	type ranked struct {
		name string
		key  [32]byte
	}

	arms := make([]ranked, 0, len(p.Factors[0].Values))

	seen := map[string]bool{}
	for _, name := range p.Factors[0].Values {
		if name == "" || seen[name] {
			return nil, fmt.Errorf("duplicate scheduler")
		}

		seen[name] = true
		arms = append(arms, ranked{name, sha256.Sum256([]byte(fmt.Sprintf("k8labs.scheduler-order/v1:%d:%s", seed, name)))})
	}

	sort.Slice(arms, func(i, j int) bool { return string(arms[i].key[:]) < string(arms[j].key[:]) })

	blocks := make([]FactorialBlock, 0, blockCount)
	for i := range blockCount {
		blockID := fmt.Sprintf("b%03d", i+1)
		block := FactorialBlock{ID: blockID}

		for j := range arms {
			arm := arms[(i+j)%len(arms)]
			for _, policy := range p.Factors[1].Values {
				id := fmt.Sprintf("%s-p%02d", blockID, len(block.OrderedCells)+1)
				block.OrderedCells = append(
					block.OrderedCells,
					FactorialCell{
						ID:                id,
						Factors:           map[string]string{schedulerLabel: arm.name, "policy": policy},
						ObserverDirectory: blockID + "/" + id + "/observers",
					},
				)
			}
		}

		blocks = append(blocks, block)
	}

	d := FactorialPreview{
		Exclusions: []string{incompleteBlocksLabel, valueSyntheticEvidenceFromConfirmatoryAnalysis},
		Units:      map[string]string{"outcome": p.Metric.Unit},
		Protocol:   p,
		Format:     "k8labs.factorial-preview/v1",
		Case:       p.ID,
		Revision:   p.Revision,
		Phase:      modePreview,
		Seed:       seed,
		Ordering:   "sha256-arm-rotation/v1",
		Executable: false,
		Unresolved: []string{"frozen sample size", "frozen quota and workload inputs", "verified binding"},
		Claims:     p.Claims,
		Metric:     p.Metric,
		Blocks:     blocks,
		Cost:       CostEstimate{Cells: len(blocks) * len(blocks[0].OrderedCells)},
	}

	b, e := json.MarshalIndent(d, "", "  ")
	if e != nil {
		return nil, e
	}

	return append(b, '\n'), nil
}

func invalidFactorialProtocol(p *dsl.Protocol) bool {
	return p.ID == "" || p.Revision <= 0 || len(p.Factors) != 2 || p.Factors[0].Name != schedulerLabel ||
		p.Factors[1].Name != "policy" ||
		!validUnit(p.Metric.Unit) ||
		p.Metric.Source == ""
}

func validUnit(unit string) bool {
	switch unit {
	case "ms", "frames/s", "transactions/s", "bogo-ops/s":
		return true
	}

	return false
}
