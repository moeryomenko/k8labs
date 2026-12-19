package analysis

import (
	"errors"
	"math"
	"sort"
)

type DeltaRow struct {
	Block      string             `json:"block"`
	Arm        string             `json:"arm"`
	Scenario   string             `json:"scenario"`
	Group      string             `json:"group"`
	Repetition int                `json:"repetition"`
	Metrics    map[string]float64 `json:"metrics"`
}
type DeltaSpec struct {
	Scenario  string `json:"scenario"`
	Group     string `json:"group"`
	Metric    string `json:"metric"`
	Contrast  string `json:"contrast"`
	Direction string `json:"direction"`
	Expected  string `json:"expected"`
}
type DeltaPair struct {
	Block     string  `json:"block"`
	Control   float64 `json:"control"`
	Treatment float64 `json:"treatment"`
}
type DeltaResult struct {
	Control             string      `json:"control"`
	Treatment           string      `json:"treatment"`
	Pairs               []DeltaPair `json:"per_block"`
	Missing             []string    `json:"missing_blocks"`
	ControlMedian       *float64    `json:"control_median"`
	TreatmentMedian     *float64    `json:"treatment_median"`
	Ratio               *float64    `json:"ratio"`
	OrientedRatio       *float64    `json:"oriented_ratio"`
	CILow               *float64    `json:"ci_low"`
	CIHigh              *float64    `json:"ci_high"`
	Decision            string      `json:"decision"`
	Status              string      `json:"status"`
	AttributionVerified bool        `json:"attribution_verified"`
}

func median(values []float64) float64 {
	sort.Float64s(values)

	n := len(values)
	if n%2 == 1 {
		return values[n/2]
	}

	return (values[n/2-1] + values[n/2]) / 2
}

// AnalyzeDelta aggregates repetition medians, then bootstraps paired blocks.
// Host/kernel identity and eligibility require separate verified evidence.
func AnalyzeDelta(rows []DeltaRow, s DeltaSpec, seed uint32) (DeltaResult, error) {
	return AnalyzeDeltaWithResamples(rows, s, seed, 10000)
}

// AnalyzeDeltaWithResamples permits a bounded caller-selected bootstrap count.
func AnalyzeDeltaWithResamples(rows []DeltaRow, s DeltaSpec, seed uint32, resamples int) (DeltaResult, error) {
	control, treatment, controlErr := validateDeltaInputs(s, resamples)
	if controlErr != nil {
		return DeltaResult{}, controlErr
	}

	groups, blocks, groupsErr := collectDeltaGroups(rows, s, control, treatment)
	if groupsErr != nil {
		return DeltaResult{}, groupsErr
	}

	names := sortedDeltaBlocks(blocks)
	result := DeltaResult{
		Control:   control,
		Treatment: treatment,
		Pairs:     []DeltaPair{},
		Missing:   []string{},
		Decision:  "missing",
		Status:    "INCONCLUSIVE",
	}
	appendDeltaPairs(&result, names, groups, control, treatment, s.Expected)

	if len(result.Pairs) == 0 {
		if s.Expected == modeDescriptive {
			result.Status = modeDescriptive
		}

		return result, nil
	}

	logs, loggable := initializeDeltaSummary(s, &result)
	if loggable {
		summarizeDelta(s, &result, logs, seed, resamples)
	}

	return result, nil
}

type deltaKey struct{ block, arm string }

type deltaObservation struct {
	key deltaKey
	rep int
}

func collectDeltaGroups(
	rows []DeltaRow,
	s DeltaSpec,
	control, treatment string,
) (groups map[deltaKey][]float64, blocks map[string]bool, err error) {
	groups = map[deltaKey][]float64{}
	seen := map[deltaObservation]bool{}
	blocks = map[string]bool{}

	for _, r := range rows {
		if r.Scenario != s.Scenario || r.Group != s.Group {
			continue
		}

		if invalidDeltaRowIdentity(control, treatment, r) {
			return nil, nil, errors.New("invalid delta row identity")
		}

		k := deltaKey{r.Block, r.Arm}

		id := deltaObservation{k, r.Repetition}
		if seen[id] {
			return nil, nil, errors.New("duplicate repetition")
		}

		seen[id] = true
		blocks[r.Block] = true

		v, ok := r.Metrics[s.Metric]
		if !ok {
			continue
		}

		if math.IsNaN(v) || math.IsInf(v, 0) {
			return nil, nil, errors.New("non-finite metric")
		}

		groups[k] = append(groups[k], v)
	}

	return groups, blocks, nil
}

func sortedDeltaBlocks(blocks map[string]bool) []string {
	names := make([]string, 0, len(blocks))
	for b := range blocks {
		names = append(names, b)
	}

	sort.Strings(names)

	return names
}

func appendDeltaPairs(
	result *DeltaResult,
	names []string,
	groups map[deltaKey][]float64,
	control, treatment, expected string,
) {
	for _, b := range names {
		a, z := groups[deltaKey{b, control}], groups[deltaKey{b, treatment}]
		if len(a) == 0 || len(z) == 0 {
			result.Missing = append(result.Missing, b)
			continue
		}

		av, zv := median(a), median(z)
		if (av <= 0 || zv <= 0) && expected != modeDescriptive {
			result.Missing = append(result.Missing, b)
			continue
		}

		result.Pairs = append(result.Pairs, DeltaPair{b, av, zv})
	}
}

func summarizeDelta(s DeltaSpec, result *DeltaResult, logs []float64, seed uint32, resamples int) {
	mean := 0.0
	for _, x := range logs {
		mean += x
	}

	mean /= float64(len(logs))
	ratio := math.Exp(mean)
	rng := newPythonRandom(seed)
	samples := make([]float64, resamples)
	resampleDeltaLogs(logs, rng, samples)
	sort.Float64s(samples)
	lo, hi := math.Exp(samples[int(.025*float64(resamples-1))]), math.Exp(samples[int(.975*float64(resamples-1))])

	oriented, orientedLo, orientedHi := ratio, lo, hi
	if s.Direction == "lower" {
		oriented, orientedLo, orientedHi = 1/ratio, 1/hi, 1/lo
	}

	result.Ratio = new(ratio)
	result.OrientedRatio = new(oriented)
	result.CILow = new(lo)

	result.CIHigh = new(hi)
	if s.Expected != modeDescriptive && len(result.Pairs) >= 3 {
		applyDeltaDecision(s, result, oriented, orientedLo, orientedHi)
	}
}

func applyDeltaDecision(s DeltaSpec, result *DeltaResult, oriented, orientedLo, orientedHi float64) {
	switch {
	case deltaEquivalentWithin(s, orientedLo, orientedHi):
		result.Decision = equivalentLabel
	case deltaEquivalentOutside(s, orientedLo, orientedHi):
		result.Decision = "different"
	case deltaImproved(s, oriented, orientedLo):
		result.Decision = "improved"
	case deltaRegressed(s, oriented, orientedHi):
		result.Decision = "regressed"
	case deltaNonInferiorEquivalent(s, orientedLo, orientedHi):
		result.Decision = equivalentLabel
	}

	setDeltaStatus(s, result)
}

func deltaEquivalentWithin(s DeltaSpec, lo, hi float64) bool {
	return s.Direction == equivalentLabel && lo >= .95 && hi <= 1.05
}

func deltaEquivalentOutside(s DeltaSpec, lo, hi float64) bool {
	return s.Direction == equivalentLabel && (lo > 1.05 || hi < .95)
}

func deltaImproved(s DeltaSpec, oriented, lo float64) bool {
	return s.Direction != equivalentLabel && lo > 1 && oriented > 1.05
}

func deltaRegressed(s DeltaSpec, oriented, hi float64) bool {
	return s.Direction != equivalentLabel && hi < 1 && oriented < .95
}

func deltaNonInferiorEquivalent(s DeltaSpec, lo, hi float64) bool {
	return s.Direction != equivalentLabel && lo >= .95 && hi <= 1.05
}

func initializeDeltaSummary(s DeltaSpec, result *DeltaResult) ([]float64, bool) {
	a := make([]float64, 0, len(result.Pairs))
	z := make([]float64, 0, len(result.Pairs))
	logs := []float64{}
	loggable := true

	for _, p := range result.Pairs {
		a = append(a, p.Control)

		z = append(z, p.Treatment)
		if p.Control <= 0 || p.Treatment <= 0 {
			loggable = false
		} else {
			logs = append(logs, math.Log(p.Treatment/p.Control))
		}
	}

	result.ControlMedian = new(median(a))
	result.TreatmentMedian = new(median(z))

	result.Decision = statusInconclusive
	if s.Expected == modeDescriptive {
		result.Decision = modeDescriptive
		result.Status = modeDescriptive
	}

	return logs, loggable
}

func resampleDeltaLogs(logs []float64, rng *pythonRandom, samples []float64) {
	for i := range samples {
		total := 0.0
		for range logs {
			total += logs[rng.below(len(logs))]
		}

		samples[i] = total / float64(len(logs))
	}
}

func setDeltaStatus(s DeltaSpec, result *DeltaResult) {
	if result.Decision != statusInconclusive {
		expected := map[string]string{"improve": "improved", "regress": "regressed", equivalentLabel: equivalentLabel}[s.Expected]
		if result.Decision == expected {
			result.Status = "PASS"
		} else {
			result.Status = "FAIL"
		}
	}
}

func invalidDeltaRowIdentity(control, treatment string, r DeltaRow) bool {
	return r.Block == "" || r.Repetition < 1 || (r.Arm != control && r.Arm != treatment)
}

func validateDeltaInputs(s DeltaSpec, resamples int) (controlArm, treatmentArm string, validationErr error) {
	if resamples < 1 || resamples > 1000000 {
		return "", "", errors.New("invalid bootstrap count")
	}

	if invalidDeltaSpec(s) {
		return "", "", errors.New("invalid delta specification")
	}

	control, treatment := "stock", "custom"

	if s.Contrast == "governor" {
		if s.Scenario != "steal" {
			return "", "", errors.New("governor contrast requires steal")
		}

		control, treatment = "custom-nogov", "custom-gov"
	} else if s.Contrast != kernelLabel || s.Scenario == "steal" {
		return "", "", errors.New("invalid scenario contrast")
	}

	return control, treatment, nil
}

func invalidDeltaSpec(s DeltaSpec) bool {
	return s.Scenario == "" || s.Group == "" || s.Metric == "" ||
		(s.Direction != "higher" && s.Direction != "lower" && s.Direction != equivalentLabel) ||
		(s.Expected != "improve" && s.Expected != "regress" && s.Expected != equivalentLabel && s.Expected != modeDescriptive)
}
