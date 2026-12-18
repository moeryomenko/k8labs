// Package cpulimits implements the restricted 36-cell CPU limits design.
package cpulimits

import (
	"crypto/sha256"
	"fmt"
	"sort"
)

type Cell struct {
	ID         string `json:"cell_id"`
	InstanceID string `json:"instance_id,omitempty"`
	Workload   string `json:"workload"`
	Policy     string `json:"policy"`
	Condition  string `json:"condition"`
	Request    *int   `json:"request_millicores"`
	Limit      *int   `json:"limit_millicores"`
}
type Block struct {
	ID    string `json:"id"`
	Cells []Cell `json:"cells"`
}

//go:fix inline
func number(n int) *int { return new(n) }
func Cells() []Cell {
	workloads := []struct {
		name     string
		fit, low int
	}{{"cpu-bound", 2000, 500}, {"io-bound", 1000, 250}, {"memory-bound", 1000, 500}, {"hybrid", 1000, 500}}
	result := make([]Cell, 0, 36)
	for _, condition := range []string{"solo", "contention"} {
		policies := []string{"fit", "best-effort", "request-low", "burstable-low"}
		if condition == "contention" {
			policies = []string{"fit", "request-low", "request-high", "guaranteed-low", "burstable-low"}
		}
		for _, w := range workloads {
			for _, policy := range policies {
				c := Cell{ID: condition + "-" + w.name + "-" + policy, Workload: w.name, Policy: policy, Condition: condition}
				switch policy {
				case "fit":
					c.Request, c.Limit = new(w.fit), new(w.fit)
				case "request-low":
					c.Request = new(100)
				case "request-high":
					c.Request = new(w.fit)
				case "guaranteed-low":
					c.Request, c.Limit = new(w.low), new(w.low)
				case "burstable-low":
					c.Request, c.Limit = new(100), new(w.low)
				}
				result = append(result, c)
			}
		}
	}
	return result
}

// Schedule generates complete blocks using a documented Go-specific order.
func Schedule(blocks int, seed int64) ([]Block, error) {
	if blocks < 1 || blocks > 100000 {
		return nil, fmt.Errorf("invalid block count")
	}
	result := make([]Block, blocks)
	for b := range result {
		cells := Cells()
		sort.Slice(cells, func(i, j int) bool {
			a := sha256.Sum256([]byte(fmt.Sprintf("cpu-limits-order/v1:%d:%d:%s", seed, b, cells[i].ID)))
			z := sha256.Sum256([]byte(fmt.Sprintf("cpu-limits-order/v1:%d:%d:%s", seed, b, cells[j].ID)))
			return string(a[:]) < string(z[:])
		})
		blockID := fmt.Sprintf("b%03d", b+1)
		for i := range cells {
			cells[i].InstanceID = blockID + "-" + cells[i].ID
		}
		result[b] = Block{ID: blockID, Cells: cells}
	}
	return result, nil
}
