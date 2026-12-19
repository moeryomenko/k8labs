// Package historical validates and preserves explicitly supplied legacy orders.
package historical

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

type Import struct {
	Format     string          `json:"format"`
	Family     string          `json:"family"`
	SHA256     string          `json:"sha256"`
	Executable bool            `json:"executable"`
	Original   json.RawMessage `json:"original"`
}

func unique(values []string, allowed map[string]bool) error {
	seen := map[string]bool{}
	for _, v := range values {
		if !allowed[v] || seen[v] {
			return fmt.Errorf("invalid or duplicate value %q", v)
		}
		seen[v] = true
	}
	if len(seen) != len(allowed) {
		return errors.New("incomplete order")
	}
	return nil
}

func set(v ...string) map[string]bool {
	m := map[string]bool{}
	for _, s := range v {
		m[s] = true
	}
	return m
}

// Read preserves the exact saved order for audit; imported previews cannot run.
func Read(family string, data []byte) (Import, error) {
	if !json.Valid(data) {
		return Import{}, errors.New("invalid saved JSON")
	}
	switch family {
	case "kube-sched", "linux-sched":
		if err := validateHistoricalBlockOrder(family, data); err != nil {
			return Import{}, err
		}
	case "sched-core-modes", "sched-core-delta", "sched-core-delta-steal":
		if err := validateRepetitionPlan(family, data); err != nil {
			return Import{}, err
		}
	case "cpu-limits-phase8":
		var x struct {
			BudgetCap  int `json:"budget_cap"`
			Fractional struct {
				Cells        []map[string]int `json:"cells"`
				FullCells    int              `json:"full_cells"`
				PlannedCells int              `json:"planned_cells"`
				Repetitions  int              `json:"repetitions"`
				Total        int              `json:"total_trials"`
			} `json:"fractional"`
		}
		if err := json.Unmarshal(data, &x); err != nil {
			return Import{}, err
		}
		f := x.Fractional
		if f.FullCells < 2 || f.PlannedCells < 2 || f.PlannedCells != len(f.Cells) || f.Repetitions < 1 ||
			f.Total != f.PlannedCells*f.Repetitions ||
			f.Total > x.BudgetCap {
			return Import{}, errors.New("invalid fractional plan")
		}
		seen := map[string]bool{}
		for _, c := range f.Cells {
			b, _ := json.Marshal(c)
			k := string(b)
			if len(c) != 3 || seen[k] {
				return Import{}, errors.New("invalid fractional cell")
			}
			seen[k] = true
		}
	case "cpu-limits":
		if err := validateHistoricalCellBlocks(data); err != nil {
			return Import{}, err
		}
	default:
		return Import{}, fmt.Errorf("unsupported historical family %q", family)
	}
	h := sha256.Sum256(data)
	return Import{
		Format:     "k8labs.saved-order/v1",
		Family:     family,
		SHA256:     hex.EncodeToString(h[:]),
		Executable: false,
		Original:   append(json.RawMessage(nil), data...),
	}, nil
}

func validateHistoricalBlockOrder(family string, data []byte) error {
	var x struct {
		Blocks []struct {
			Block int      `json:"block"`
			Order []string `json:"order"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(data, &x); err != nil {
		return err
	}
	if len(x.Blocks) == 0 {
		return errors.New("missing blocks")
	}
	allowed := set("least-allocated", "most-allocated", "topology-spread")
	if family == "linux-sched" {
		allowed = set("eevdf", "scx_bpfland", "scx_lavd", "scx_mavd", "scx_mlfq", "scx_nitosis")
	}
	for i, b := range x.Blocks {
		if b.Block != i+1 {
			return errors.New("invalid block order")
		}
		if err := unique(b.Order, allowed); err != nil {
			return err
		}
	}
	return nil
}

func validateHistoricalCellBlocks(data []byte) error {
	var x struct {
		Blocks []struct {
			Block int `json:"block"`
			Cells []struct {
				ID string `json:"cell_id"`
			} `json:"cells"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(data, &x); err != nil {
		return err
	}
	if len(x.Blocks) == 0 {
		return errors.New("missing blocks")
	}
	for i, b := range x.Blocks {
		if b.Block != i+1 || len(b.Cells) != 36 {
			return errors.New("incomplete block")
		}
		seen := map[string]bool{}
		for _, c := range b.Cells {
			if c.ID == "" || seen[c.ID] {
				return errors.New("invalid cell identity")
			}
			seen[c.ID] = true
		}
	}
	return nil
}

func validateRepetitionPlan(family string, data []byte) error {
	var x struct {
		Plan struct {
			Reps []struct {
				Rep           int      `json:"rep"`
				ModeOrder     []string `json:"mode_order"`
				ScenarioOrder []string `json:"scenario_order"`
			} `json:"reps"`
			Scenarios map[string]json.RawMessage `json:"scenarios"`
		} `json:"plan"`
	}
	if err := json.Unmarshal(data, &x); err != nil {
		return err
	}
	if len(x.Plan.Reps) == 0 || len(x.Plan.Scenarios) == 0 {
		return errors.New("missing repetitions or scenarios")
	}
	allowed := set("up", "smp", "concur", "max", "tasks")
	if family == "sched-core-delta" {
		allowed = set("slice", "fairness", "wakeup", "churn", "quota")
	}
	if family == "sched-core-delta-steal" {
		allowed = set("steal")
	}
	for i, r := range x.Plan.Reps {
		if r.Rep != i+1 {
			return errors.New("invalid repetition order")
		}
		order := r.ModeOrder
		if family != "sched-core-modes" {
			order = r.ScenarioOrder
		}
		if err := unique(order, allowed); err != nil {
			return err
		}
	}
	return nil
}
