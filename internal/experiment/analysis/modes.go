package analysis

import (
	"errors"
	"fmt"
	"math"
	"sort"
)

type ModeRow struct {
	Scenario   string `json:"scenario"`
	Mode       string `json:"mode"`
	Repetition int    `json:"repetition"`
	Group      string `json:"group"`
	Kind       string `json:"kind"`
	Parent     string `json:"parent"`
	UsageUS    int64  `json:"usage_usec"`
}
type ModeShare struct {
	Scenario      string   `json:"scenario"`
	Mode          string   `json:"mode"`
	Repetition    int      `json:"repetition"`
	Group         string   `json:"group"`
	Kind          string   `json:"kind"`
	Parent        string   `json:"parent,omitempty"`
	Share         float64  `json:"share"`
	RelativeToSMP *float64 `json:"relative_to_smp"`
}

// ModeShares separates parent and child cgroups so their usage is not double
// counted. Ratios compare matching repetitions to the smp mode.
func ModeShares(rows []ModeRow) ([]ModeShare, error) {
	if len(rows) == 0 {
		return nil, errors.New("missing mode rows")
	}
	type group struct {
		scenario, mode, kind, parent string
		rep                          int
	}
	type item struct {
		group
		name string
	}
	totals := map[group]int64{}
	indexed := map[item]int64{}
	for _, r := range rows {
		if err := validateModeRow(r); err != nil {
			return nil, err
		}
		parent := ""
		if r.Kind == childLabel {
			parent = r.Parent
		}
		k := group{r.Scenario, r.Mode, r.Kind, parent, r.Repetition}
		id := item{k, r.Group}
		if _, ok := indexed[id]; ok {
			return nil, errors.New("duplicate mode row")
		}
		indexed[id] = r.UsageUS
		if r.UsageUS > math.MaxInt64-totals[k] {
			return nil, errors.New("usage overflow")
		}
		totals[k] += r.UsageUS
	}
	shares := map[item]float64{}
	for id, v := range indexed {
		denom := totals[id.group]
		if denom <= 0 {
			return nil, fmt.Errorf("zero group usage")
		}
		shares[id] = float64(v) / float64(denom)
	}
	result := make([]ModeShare, 0, len(shares))
	for id, value := range shares {
		base := id
		base.mode = "smp"
		baseValue, ok := shares[base]
		if !ok || baseValue <= 0 {
			return nil, errors.New("missing or zero smp baseline")
		}
		ratio := value / baseValue
		result = append(
			result,
			ModeShare{
				Scenario:      id.scenario,
				Mode:          id.mode,
				Repetition:    id.rep,
				Group:         id.name,
				Kind:          id.kind,
				Parent:        id.parent,
				Share:         value,
				RelativeToSMP: &ratio,
			},
		)
	}
	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		return modeShareLess(a, b)
	})
	return result, nil
}

func modeShareLess(a, b ModeShare) bool {
	if a.Scenario != b.Scenario {
		return a.Scenario < b.Scenario
	}
	if a.Mode != b.Mode {
		return a.Mode < b.Mode
	}
	if a.Repetition != b.Repetition {
		return a.Repetition < b.Repetition
	}
	if a.Kind != b.Kind {
		return a.Kind < b.Kind
	}
	if a.Parent != b.Parent {
		return a.Parent < b.Parent
	}
	return a.Group < b.Group
}

func validateModeRow(r ModeRow) error {
	if invalidModeIdentity(r) || (r.Kind != "group" && r.Kind != "parent" && r.Kind != childLabel) {
		return errors.New("invalid mode row")
	}
	if r.Kind == childLabel && r.Parent == "" {
		return errors.New("child missing parent")
	}
	return nil
}

func invalidModeIdentity(r ModeRow) bool {
	return r.Scenario == "" || r.Group == "" || r.Repetition < 1 || r.UsageUS < 0 ||
		(r.Mode != "up" && r.Mode != "smp" && r.Mode != "concur" && r.Mode != "max" && r.Mode != "tasks")
}
