// sched-core-matrix provides offline plans; worker execution remains gated.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/legacyrand"
	"github.com/moeryomenko/k8labs/internal/experiment/scenarios"
)

func modeData() ([]byte, error) {
	all := map[string][]scenarios.ModeGroup{}

	for _, name := range scenarios.ModeScenarioNames() {
		groups, err := scenarios.ModeGroups(name)
		if err != nil {
			return nil, err
		}

		all[name] = groups
	}

	return json.Marshal(all)
}

func deltaData() ([]byte, error) {
	all := map[string][]scenarios.DeltaGroup{}

	for _, name := range scenarios.DeltaScenarioNames() {
		groups, err := scenarios.DeltaGroups(name)
		if err != nil {
			return nil, err
		}

		all[name] = groups
	}

	return json.Marshal(all)
}

type repetition struct {
	Rep           int      `json:"rep"`
	ModeOrder     []string `json:"mode_order,omitempty"`
	ScenarioOrder []string `json:"scenario_order,omitempty"`
}

func split(s string) []string {
	return strings.Split(s, ",")
}

func shuffle(values []string, seed int64) []string {
	u := legacyrand.SeedMagnitude(seed)
	rng := legacyrand.New(u)

	out := append([]string(nil), values...)
	rng.Shuffle(len(out), func(i, j int) { out[i], out[j] = out[j], out[i] })

	return out
}

func plan(
	family, arm, block, runID string,
	reps int,
	duration, warmup, cooldown float64,
	seed int64,
	scenariosList, selectedModes []string,
	weight, cpus int,
	kernel, node string,
) (map[string]any, error) {
	if !validPlanFamily(family) {
		return nil, errors.New("unknown family")
	}

	if !validPlanInputs(reps, duration, warmup, cooldown, seed, cpus) {
		return nil, errors.New("invalid plan inputs")
	}

	raw, err := loadPlanData(family, arm, weight)
	if err != nil {
		return nil, err
	}

	groups, err := planGroups(family, arm, scenariosList, raw)
	if err != nil {
		return nil, err
	}

	if family == modesLabel {
		if err := validateSelectedModes(selectedModes); err != nil {
			return nil, err
		}
	}

	order := buildPlanOrder(family, reps, seed, scenariosList, selectedModes)

	p := map[string]any{
		"run_id":     runID,
		"reps":       order,
		"scenarios":  groups,
		"duration_s": duration,
		"warmup_s":   warmup,
		"cooldown_s": cooldown,
		"cpus":       cpus,
		"kernel":     kernel,
		"node":       node,
		"executable": false,
		"scope":      "offline-preview",
	}
	if family == modesLabel {
		p[modesLabel] = selectedModes
	} else {
		p["arm"] = arm
		p["block"] = block
		p["parent_weight"] = weight
	}

	return p, nil
}

func validPlanFamily(family string) bool {
	return family == modesLabel || family == deltaLabel
}

func validPlanInputs(reps int, duration, warmup, cooldown float64, seed int64, cpus int) bool {
	return validPlanCounts(reps, seed) && validPlanTiming(duration, warmup, cooldown) && cpus >= 1
}

func validPlanCounts(reps int, seed int64) bool {
	return reps >= 1 && reps <= 100000 && seed <= math.MaxInt64-int64(reps)
}

func validPlanTiming(duration, warmup, cooldown float64) bool {
	return validDuration(duration) && validNonnegativeDuration(warmup) && validNonnegativeDuration(cooldown)
}

func validDuration(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v > 0
}

func validNonnegativeDuration(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0) && v >= 0
}

func loadPlanData(family, arm string, weight int) ([]byte, error) {
	raw, err := modeData()
	if err != nil {
		return nil, err
	}

	if family != deltaLabel {
		return raw, nil
	}

	raw, err = deltaData()
	if err != nil {
		return nil, err
	}

	if !validDeltaArm(arm) {
		return nil, errors.New("invalid arm")
	}

	if weight < 1 || weight > 10000 {
		return nil, errors.New("invalid parent weight")
	}

	return raw, nil
}

func validDeltaArm(arm string) bool {
	return arm == "stock" || arm == "custom" || arm == "custom-nogov" || arm == "custom-gov"
}

func planGroups(family, arm string, scenariosList []string, raw []byte) (map[string]json.RawMessage, error) {
	var available map[string]json.RawMessage
	if e := json.Unmarshal(raw, &available); e != nil {
		return nil, e
	}

	if len(scenariosList) == 0 {
		return nil, errors.New("no scenarios")
	}

	groups := map[string]json.RawMessage{}

	for _, name := range scenariosList {
		value, ok := available[name]
		if !ok {
			return nil, fmt.Errorf("unknown scenario %s", name)
		}

		if _, exists := groups[name]; exists {
			return nil, fmt.Errorf("duplicate scenario %s", name)
		}

		if family == deltaLabel && name == stealLabel && !strings.HasPrefix(arm, "custom-") {
			return nil, errors.New("steal requires custom governor arm")
		}

		groups[name] = value
	}

	return groups, nil
}

func validateSelectedModes(selectedModes []string) error {
	if len(selectedModes) == 0 {
		return errors.New("no modes")
	}

	seen := map[string]bool{}
	for _, name := range selectedModes {
		if seen[name] {
			return fmt.Errorf("duplicate mode %s", name)
		}

		seen[name] = true
		switch name {
		case "up", "smp", "concur", "max", "tasks":
		default:
			return fmt.Errorf("unknown mode %s", name)
		}
	}

	return nil
}

func buildPlanOrder(
	family string,
	reps int,
	seed int64,
	scenariosList, selectedModes []string,
) []repetition {
	order := make([]repetition, 0, reps)
	for i := 1; i <= reps; i++ {
		r := repetition{Rep: i}
		if family == modesLabel {
			r.ModeOrder = shuffle(selectedModes, seed+int64(i))
		} else {
			r.ScenarioOrder = shuffle(scenariosList, seed+int64(i))
		}

		order = append(order, r)
	}

	return order
}

func main() {
	family := flag.String("family", "", "modes or delta")
	arm := flag.String("arm", "", "")
	block := flag.String("block", "", "")
	id := flag.String("run-id", "", "")
	reps := flag.Int("reps", 3, "")
	duration := flag.Float64("duration", 8, "")
	warmup := flag.Float64("warmup", 2, "")
	cooldown := flag.Float64("cooldown", 1, "")
	seed := flag.Int64("seed", 20261024, "")
	scenariosFlag := flag.String("scenarios", "", "")
	modeNames := flag.String(modesLabel, "up,smp,concur,max,tasks", "")
	weight := flag.Int("parent-weight", 10000, "")

	flag.Parse()

	if *scenariosFlag == "" {
		if *family == modesLabel {
			*scenariosFlag = "weighted_threads,qos_nested,quota,latency"
		} else {
			*scenariosFlag = "wakeup,slice,fairness,quota,churn"
		}
	}

	if *id == "" {
		*id = time.Now().UTC().Format("20060102T150405Z")
	}

	var mask unix.CPUSet
	if err := unix.SchedGetaffinity(0, &mask); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	var u unix.Utsname
	if err := unix.Uname(&u); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	node, _ := os.Hostname()
	kernel := unix.ByteSliceToString(u.Release[:])

	p, e := plan(
		*family,
		*arm,
		*block,
		*id,
		*reps,
		*duration,
		*warmup,
		*cooldown,
		*seed,
		split(*scenariosFlag),
		split(*modeNames),
		*weight,
		mask.Count(),
		kernel,
		node,
	)
	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}

	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")

	if e = encoder.Encode(p); e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}
}
