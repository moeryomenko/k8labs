package plan

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/moeryomenko/k8labs/experiment/dsl"
)

// CompileClassic previews one balanced three-block cycle; it is not eligible
// for execution until workload rates, sample count and binding are frozen.
func CompileClassic(protocol dsl.Protocol, seed int64) ([]byte, error) {
	metric := protocol.Metric
	caseID := protocol.ID

	if !validUnit(metric.Unit) || metric.Name == "" || metric.Source == "" {
		return nil, fmt.Errorf("invalid metric")
	}

	type ranked struct {
		name string
		key  [32]byte
	}

	arms := []ranked{}
	for _, arm := range []string{"eevdf", "scx_bpfland", "scx_lavd"} {
		arms = append(arms, ranked{arm, sha256.Sum256([]byte(fmt.Sprintf("classic-order/v1:%d:%s", seed, arm)))})
	}

	sort.Slice(arms, func(i, j int) bool { return string(arms[i].key[:]) < string(arms[j].key[:]) })

	blocks := []FactorialBlock{}

	for i := range 3 {
		id := fmt.Sprintf("b%03d", i+1)

		block := FactorialBlock{ID: id}
		for j := range 3 {
			cellID := fmt.Sprintf("%s-p%02d", id, j+1)
			arm := arms[(i+j)%3].name
			block.OrderedCells = append(
				block.OrderedCells,
				FactorialCell{
					ID:                cellID,
					Factors:           map[string]string{schedulerLabel: arm},
					ObserverDirectory: id + "/" + cellID + "/observers",
				},
			)
		}

		blocks = append(blocks, block)
	}

	doc := FactorialPreview{
		Exclusions: []string{incompleteBlocksLabel, valueSyntheticEvidenceFromConfirmatoryAnalysis},
		Units:      map[string]string{"outcome": metric.Unit},
		Protocol:   &protocol,
		Format:     "k8labs.classic-preview/v1",
		Case:       caseID,
		Revision:   1,
		Phase:      modePreview,
		Seed:       seed,
		Ordering:   "sha256-arm-rotation/v1",
		Executable: false,
		Unresolved: []string{"frozen sample count", "frozen workload rate", "verified binding"},
		Claims:     []string{labLabel, "worker-scheduler"},
		Metric:     metric,
		Blocks:     blocks,
		Cost:       CostEstimate{Cells: len(blocks) * len(blocks[0].OrderedCells)},
	}

	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}
