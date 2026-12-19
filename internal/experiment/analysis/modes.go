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

	totals, indexed, totalsErr := collectModeUsage(rows)
	if totalsErr != nil {
		return nil, totalsErr
	}

	shares, sharesErr := computeModeShares(indexed, totals)
	if sharesErr != nil {
		return nil, sharesErr
	}

	result, resultErr := buildModeShares(shares)
	if resultErr != nil {
		return nil, resultErr
	}

	sort.Slice(result, func(i, j int) bool {
		a, b := result[i], result[j]
		return modeShareLess(a, b)
	})

	return result, nil
}

type modeGroup struct {
	scenario, mode, kind, parent string
	rep                          int
}

type modeItem struct {
	modeGroup
	name string
}

func collectModeUsage(
	rows []ModeRow,
) (totals map[modeGroup]int64, indexed map[modeItem]int64, err error) {
	totals = map[modeGroup]int64{}
	indexed = map[modeItem]int64{}

	for _, r := range rows {
		if err := validateModeRow(r); err != nil {
			return nil, nil, err
		}

		parent := ""
		if r.Kind == childLabel {
			parent = r.Parent
		}

		k := modeGroup{r.Scenario, r.Mode, r.Kind, parent, r.Repetition}

		id := modeItem{k, r.Group}
		if _, ok := indexed[id]; ok {
			return nil, nil, errors.New("duplicate mode row")
		}

		indexed[id] = r.UsageUS
		if r.UsageUS > math.MaxInt64-totals[k] {
			return nil, nil, errors.New("usage overflow")
		}

		totals[k] += r.UsageUS
	}

	return totals, indexed, nil
}

func computeModeShares(indexed map[modeItem]int64, totals map[modeGroup]int64) (map[modeItem]float64, error) {
	shares := map[modeItem]float64{}

	for id, v := range indexed {
		denom := totals[id.modeGroup]
		if denom <= 0 {
			return nil, fmt.Errorf("zero group usage")
		}

		shares[id] = float64(v) / float64(denom)
	}

	return shares, nil
}

func buildModeShares(shares map[modeItem]float64) ([]ModeShare, error) {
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
