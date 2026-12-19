// Package modes reduces saved sched-core-modes matrix observations.
package modes

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
)

type Row struct {
	Scenario         string   `json:"scenario"`
	Mode             string   `json:"mode"`
	Group            string   `json:"group"`
	Kind             string   `json:"kind"`
	Parent           string   `json:"parent"`
	Rep              int      `json:"rep"`
	Usage            int64    `json:"usage_usec"`
	Elapsed          float64  `json:"elapsed_s"`
	Weight           int      `json:"weight"`
	Threads          int      `json:"threads"`
	CPUs             int      `json:"cpus"`
	Iterations       int64    `json:"iterations"`
	ContextSwitches  int64    `json:"ctxt"`
	ThrottledUS      int64    `json:"throttled_usec"`
	Periods          int64    `json:"nr_periods"`
	ThrottledPeriods int64    `json:"nr_throttled"`
	P50              *float64 `json:"p50_us"`
	P99              *float64 `json:"p99_us"`
	P999             *float64 `json:"p999_us"`
	Max              *float64 `json:"max_us"`
}
type Meta struct {
	CPUs      int      `json:"cpus"`
	Reps      int      `json:"reps"`
	Rows      int      `json:"rows"`
	Modes     []string `json:"modes"`
	Scenarios []string `json:"scenarios"`
}
type Share struct {
	Scenario               string   `json:"scenario"`
	Mode                   string   `json:"mode"`
	Group                  string   `json:"group"`
	Kind                   string   `json:"kind"`
	Parent                 string   `json:"parent"`
	Weight                 int      `json:"weight"`
	Threads                int      `json:"threads"`
	CPUMax                 string   `json:"cpu_max"`
	ShareMeanPct           float64  `json:"share_mean_pct"`
	ShareSDPct             float64  `json:"share_sd_pct"`
	ShareN                 int      `json:"share_n"`
	ExpectedPct            *float64 `json:"expected_pct"`
	DeltaPP                *float64 `json:"delta_pp"`
	RelativeToSMP          *float64 `json:"relative_to_smp"`
	RelativeToSMPSD        *float64 `json:"relative_to_smp_sd"`
	PerTaskMeanPct         float64  `json:"per_task_mean_pct"`
	PerTaskSDPct           float64  `json:"per_task_sd_pct"`
	PerTaskExpectedPct     *float64 `json:"per_task_expected_pct"`
	IterationsPerS         float64  `json:"iterations_per_s"`
	IterationsPerSSD       float64  `json:"iterations_per_s_sd"`
	IterationsPerThreadS   float64  `json:"iterations_per_thread_s"`
	IterationsPerThreadSSD float64  `json:"iterations_per_thread_s_sd"`
}
type PodShare struct {
	Scenario     string  `json:"scenario"`
	Mode         string  `json:"mode"`
	Parent       string  `json:"parent"`
	Child        string  `json:"child"`
	Weight       int     `json:"weight"`
	Threads      int     `json:"threads"`
	MeanPct      float64 `json:"share_within_parent_pct"`
	SDPct        float64 `json:"share_within_parent_sd_pct"`
	MachinePct   float64 `json:"share_of_machine_pct"`
	MachineSDPct float64 `json:"share_of_machine_sd_pct"`
	N            int     `json:"n"`
}
type Result struct {
	Synthetic        bool             `json:"synthetic"`
	Scope            string           `json:"scope"`
	CampaignEligible bool             `json:"campaign_eligible"`
	Provenance       *SmokeProvenance `json:"provenance,omitempty"`
	Shares           []Share          `json:"shares"`
	Pods             []PodShare       `json:"pods"`
	Metrics          []Metric         `json:"metrics"`
}
type Metric struct {
	Scenario string   `json:"scenario"`
	Mode     string   `json:"mode"`
	Group    string   `json:"group"`
	Kind     string   `json:"kind"`
	Parent   string   `json:"parent"`
	Weight   int      `json:"weight"`
	Threads  int      `json:"threads"`
	CPUMax   string   `json:"cpu_max"`
	Metric   string   `json:"metric"`
	Mean     float64  `json:"mean"`
	SD       float64  `json:"sd"`
	N        int      `json:"n"`
	Unit     string   `json:"unit"`
	Expected *float64 `json:"expected"`
	Delta    *float64 `json:"delta"`
	Note     string   `json:"note"`
}

func metric(
	scenario, mode, group, kind, parent string,
	weight, threads int,
	cpuMax, name string,
	values []float64,
	unit string,
	expected *float64,
	note string,
) Metric {
	mean, sd := meanSD(values)

	m := Metric{
		Scenario: scenario,
		Mode:     mode,
		Group:    group,
		Kind:     kind,
		Parent:   parent,
		Weight:   weight,
		Threads:  threads,
		CPUMax:   cpuMax,
		Metric:   name,
		Mean:     rounded(mean, 6),
		SD:       rounded(sd, 6),
		N:        len(values),
		Unit:     unit,
		Note:     note,
	}
	if expected != nil {
		m.Expected = new(rounded(*expected, 6))
		m.Delta = new(rounded(mean-*expected, 6))
	}

	return m
}

type unit struct {
	name            string
	weight, threads int
	kind            string
}

func Parse(raw, metaRaw []byte) ([]Row, Meta, error) {
	meta, err := parseModesMeta(metaRaw)
	if err != nil {
		return nil, meta, err
	}

	rows, err := parseModeRows(raw)
	if err != nil {
		return nil, meta, err
	}

	return rows, meta, nil
}

func parseModesMeta(metaRaw []byte) (Meta, error) {
	var (
		meta       Meta
		metaFields map[string]json.RawMessage
	)
	if err := json.Unmarshal(metaRaw, &metaFields); err != nil {
		return meta, err
	}

	for _, key := range []string{"run_id", "node", "kernel", fieldCpus, "reps", "modes", "scenarios", "rows", "duration_s", "warmup_s"} {
		if value, ok := metaFields[key]; !ok || string(value) == nullText {
			return meta, fmt.Errorf("missing metadata %s", key)
		}
	}

	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		return meta, err
	}

	return meta, nil
}

func parseModeRows(raw []byte) ([]Row, error) {
	var rows []Row

	s := bufio.NewScanner(bytes.NewReader(raw))
	s.Buffer(make([]byte, 4096), 1<<20)

	for s.Scan() {
		if len(bytes.TrimSpace(s.Bytes())) == 0 {
			continue
		}

		row, err := parseModeRow(s.Bytes())
		if err != nil {
			return nil, err
		}

		rows = append(rows, row)
	}

	if err := s.Err(); err != nil {
		return nil, err
	}

	return rows, nil
}

func parseModeRow(line []byte) (Row, error) {
	var (
		row    Row
		fields map[string]json.RawMessage
	)
	if err := json.Unmarshal(line, &fields); err != nil {
		return row, err
	}

	for _, key := range []string{"scenario", "mode", fieldGroup, "kind", "rep", "usage_usec", "elapsed_s", "weight", "threads", fieldCpus} {
		if value, ok := fields[key]; !ok || string(value) == nullText {
			return row, fmt.Errorf("missing row %s", key)
		}
	}

	if err := json.Unmarshal(line, &row); err != nil {
		return row, err
	}

	return row, nil
}

type key struct {
	scenario, mode, group string
	rep                   int
}

func meanSD(values []float64) (resultMean, resultSD float64) {
	if len(values) == 0 {
		return 0, 0
	}

	sum := 0.0
	for _, v := range values {
		sum += v
	}

	mean := sum / float64(len(values))
	if len(values) == 1 {
		return mean, 0
	}

	var variance float64
	for _, v := range values {
		variance += (v - mean) * (v - mean)
	}

	return mean, math.Sqrt(variance / float64(len(values)-1))
}

func rounded(v float64, digits int) float64 {
	p := math.Pow10(digits)
	return math.RoundToEven(v*p) / p
}

func scale(values []float64, factor float64) []float64 {
	out := make([]float64, len(values))
	for i, v := range values {
		out[i] = v * factor
	}

	return out
}

// Analyze matches by scenario, mode, group and repetition, rather than pairing
// rows by order. Synthetic provenance must be established by the caller.
func Analyze(rows []Row, meta Meta) (Result, error) {
	scenarios := map[string][]unit{
		"weighted_threads": {
			{"w400-t1", 400, 1, fieldGroup},
			{"w200-t2", 200, 2, fieldGroup},
			{"w100-t4", 100, 4, fieldGroup},
		},
		valueQosNested: {{valueQosGuaranteed, 100, 1, "parent"}, {qosBurstableLabel, 100, 4, "parent"}},
		modeQuota:      {{modeLimited, 100, 2, fieldGroup}, {"open", 100, 2, fieldGroup}},
		fieldLatency:   {{"load", 400, 2, fieldGroup}, {"probe", 100, 1, fieldGroup}},
	}
	validModes := map[string]bool{"up": true, "smp": true, modeConcur: true, "max": true, "tasks": true}

	if invalidModesMetadata(rows, meta) {
		return Result{}, errors.New("invalid or incomplete matrix metadata")
	}

	modeSet, scenarioSet := map[string]bool{}, map[string]bool{}
	if err := validateModesAndScenarios(meta, scenarios, validModes, modeSet, scenarioSet); err != nil {
		return Result{}, err
	}

	index, first, err := buildMatrixRows(rows, meta, scenarios, modeSet, scenarioSet)
	if err != nil {
		return Result{}, err
	}

	shares := make(map[key]float64)
	if err := calculateObservedShares(meta, scenarios, index, shares); err != nil {
		return Result{}, err
	}

	result := Result{Synthetic: true, Scope: "synthetic", Shares: []Share{}, Pods: []PodShare{}, Metrics: []Metric{}}
	if err := appendScenarioMetrics(meta, scenarios, modeSet, index, first, shares, &result); err != nil {
		return Result{}, err
	}

	return result, nil
}

func buildMatrixRows(
	rows []Row,
	meta Meta,
	scenarios map[string][]unit,
	modeSet, scenarioSet map[string]bool,
) (index, first map[key]Row, err error) {
	index = make(map[key]Row)
	first = make(map[key]Row)

	for i := range rows {
		row := &rows[i]
		if invalidRowIdentity(row, meta, modeSet, scenarioSet) || invalidRowMeasurements(row) {
			return nil, nil, errors.New("invalid matrix row")
		}

		k := key{row.Scenario, row.Mode, row.Group, row.Rep}
		if _, ok := index[k]; ok {
			return nil, nil, errors.New("duplicate matrix row")
		}

		if !knownScenarioUnit(row, scenarios[row.Scenario]) && !isQoSChild(row) {
			return nil, nil, fmt.Errorf("unrecognized matrix unit %s", row.Group)
		}

		index[k] = *row

		firstKey := key{row.Scenario, row.Mode, "", row.Rep}
		if _, ok := first[firstKey]; !ok {
			first[firstKey] = *row
		}
	}

	return index, first, nil
}

func appendScenarioMetrics(
	meta Meta,
	scenarios map[string][]unit,
	modeSet map[string]bool,
	index, first map[key]Row,
	shares map[key]float64,
	result *Result,
) error {
	for _, scenario := range meta.Scenarios {
		units := scenarios[scenario]
		for _, mode := range meta.Modes {
			if err := appendModeMetrics(meta, units, scenario, mode, modeSet, index, first, shares, result); err != nil {
				return err
			}
		}
	}

	return nil
}

func appendModeMetrics(
	meta Meta,
	units []unit,
	scenario, mode string,
	modeSet map[string]bool,
	index, first map[key]Row,
	shares map[key]float64,
	result *Result,
) error {
	effective := make(map[string]float64)

	var total float64

	total = accumulateEffectiveWeights(meta, mode, units, effective, total)
	for _, u := range units {
		appendUnitMetrics(meta, scenario, mode, u, effective, total, modeSet, index, shares, result)
	}

	appendSwitchMetrics(meta, scenario, mode, first, result)

	if scenario == valueQosNested {
		if err := appendQoSMetrics(meta, scenario, mode, effective, shares, index, result); err != nil {
			return err
		}
	}

	appendQuotaMetrics(meta, index, result, scenario, mode)

	if err := appendLatencyMetrics(meta, index, result, scenario, mode); err != nil {
		return err
	}

	return nil
}

func appendUnitMetrics(
	meta Meta,
	scenario, mode string,
	u unit,
	effective map[string]float64,
	total float64,
	modeSet map[string]bool,
	index map[key]Row,
	shares map[key]float64,
	result *Result,
) {
	values, ratios, throughput, perThread := collectUnitSeries(meta, scenario, mode, u, modeSet, index, shares)
	s := buildShare(scenario, mode, u, values, ratios, throughput, perThread, effective, total)
	result.Shares = append(result.Shares, s)
	expectedShare, expectedTask, note := expectedUnitMetrics(scenario, u, effective, total)
	result.Metrics = append(
		result.Metrics,
		metric(
			scenario,
			mode,
			u.name,
			u.kind,
			"",
			u.weight,
			u.threads,
			s.CPUMax,
			"cpu_share_pct",
			scale(values, 100),
			"percent",
			expectedShare,
			note,
		),
		metric(
			scenario,
			mode,
			u.name,
			u.kind,
			"",
			u.weight,
			u.threads,
			s.CPUMax,
			"per_task_share_pct",
			scale(values, 100/float64(u.threads)),
			"percent",
			expectedTask,
			"CPU share divided by the group's thread count",
		),
	)

	if len(ratios) > 0 {
		one := 1.0
		result.Metrics = append(
			result.Metrics,
			metric(
				scenario,
				mode,
				u.name,
				u.kind,
				"",
				u.weight,
				u.threads,
				s.CPUMax,
				"relative_to_smp",
				ratios,
				"ratio",
				&one,
				"paired by repetition against the smp baseline",
			),
		)
	}

	if len(throughput) > 0 {
		result.Metrics = append(
			result.Metrics,
			metric(
				scenario,
				mode,
				u.name,
				u.kind,
				"",
				u.weight,
				u.threads,
				s.CPUMax,
				"iterations_per_s",
				throughput,
				"iterations/s",
				nil,
				"",
			),
			metric(
				scenario,
				mode,
				u.name,
				u.kind,
				"",
				u.weight,
				u.threads,
				s.CPUMax,
				"iterations_per_thread_s",
				perThread,
				"iterations/s/thread",
				nil,
				"",
			),
		)
	}
}

func collectUnitSeries(
	meta Meta,
	scenario, mode string,
	u unit,
	modeSet map[string]bool,
	index map[key]Row,
	shares map[key]float64,
) (values, ratios, throughput, perThread []float64) {
	for rep := 1; rep <= meta.Reps; rep++ {
		k := key{scenario, mode, u.name, rep}
		v := shares[k]
		values = append(values, v)

		if modeSet["smp"] {
			baseline := shares[key{scenario, "smp", u.name, rep}]
			if baseline > 0 {
				ratios = append(ratios, v/baseline)
			}
		}

		row := index[k]
		if row.Iterations > 0 {
			throughput = append(throughput, float64(row.Iterations)/row.Elapsed)
			perThread = append(perThread, float64(row.Iterations)/row.Elapsed/float64(row.Threads))
		}
	}

	return values, ratios, throughput, perThread
}

func buildShare(
	scenario, mode string,
	u unit,
	values, ratios, throughput, perThread []float64,
	effective map[string]float64,
	total float64,
) Share {
	mean, sd := meanSD(values)
	rm, rs := meanSD(ratios)
	tm, ts := meanSD(throughput)
	pm, ps := meanSD(perThread)

	s := Share{
		Scenario:               scenario,
		Mode:                   mode,
		Group:                  u.name,
		Kind:                   u.kind,
		Weight:                 u.weight,
		Threads:                u.threads,
		ShareMeanPct:           rounded(mean*100, 3),
		ShareSDPct:             rounded(sd*100, 3),
		ShareN:                 len(values),
		PerTaskMeanPct:         rounded(mean*100/float64(u.threads), 3),
		PerTaskSDPct:           rounded(sd*100/float64(u.threads), 3),
		IterationsPerS:         rounded(tm, 1),
		IterationsPerSSD:       rounded(ts, 1),
		IterationsPerThreadS:   rounded(pm, 1),
		IterationsPerThreadSSD: rounded(ps, 1),
	}
	if scenario == modeQuota && u.name == modeLimited {
		s.CPUMax = "50000 100000"
	}

	if scenario != modeQuota && scenario != fieldLatency {
		expected := effective[u.name] / total
		s.ExpectedPct = new(rounded(expected*100, 3))
		s.DeltaPP = new(rounded((mean-expected)*100, 3))
		s.PerTaskExpectedPct = new(rounded(expected*100/float64(u.threads), 3))
	}

	if len(ratios) > 0 {
		s.RelativeToSMP = new(rounded(rm, 4))
		s.RelativeToSMPSD = new(rounded(rs, 4))
	}

	return s
}

func expectedUnitMetrics(
	scenario string,
	u unit,
	effective map[string]float64,
	total float64,
) (expectedShare, expectedTask *float64, note string) {
	note = "quota-capped; no mode expectation"

	if scenario != modeQuota && scenario != fieldLatency {
		expected := effective[u.name] / total * 100
		expectedShare = &expected
		task := expected / float64(u.threads)
		expectedTask = &task
		note = "idealized full-concurrency model"
	}

	return expectedShare, expectedTask, note
}

func appendSwitchMetrics(meta Meta, scenario, mode string, first map[key]Row, result *Result) {
	var switches []float64

	for rep := 1; rep <= meta.Reps; rep++ {
		row := first[key{scenario, mode, "", rep}]
		switches = append(switches, float64(row.ContextSwitches)/row.Elapsed)
	}

	result.Metrics = append(
		result.Metrics,
		metric(
			scenario,
			mode,
			"",
			"scenario",
			"",
			0,
			0,
			"",
			"ctxt_per_s",
			switches,
			"context switches/s",
			nil,
			"whole-node counter during the measurement window",
		),
	)
}

func appendQoSMetrics(
	meta Meta,
	scenario, mode string,
	effective map[string]float64,
	shares map[key]float64,
	index map[key]Row,
	result *Result,
) error {
	var qos []float64

	for rep := 1; rep <= meta.Reps; rep++ {
		base := shares[key{scenario, mode, valueQosGuaranteed, rep}]
		if base > 0 {
			qos = append(qos, shares[key{scenario, mode, qosBurstableLabel, rep}]/base)
		}
	}

	if len(qos) > 0 {
		expected := effective[qosBurstableLabel] / effective[valueQosGuaranteed]
		result.Metrics = append(
			result.Metrics,
			metric(
				scenario,
				mode,
				"qos-burstable/qos-guaranteed",
				"scenario",
				"",
				0,
				0,
				"",
				"qos_ratio",
				qos,
				"ratio",
				&expected,
				"QoS-class CPU ratio",
			),
		)
	}

	return appendQoSPodMetrics(meta, index, result, scenario, mode)
}

func invalidRowIdentity(row *Row, meta Meta, modes, scenarios map[string]bool) bool {
	return !modes[row.Mode] || !scenarios[row.Scenario] || row.Rep < 1 || row.Rep > meta.Reps || row.CPUs != meta.CPUs ||
		row.Weight < 1 ||
		row.Threads < 1
}

func invalidRowMeasurements(row *Row) bool {
	return row.Usage < 0 || row.Iterations < 0 || row.ContextSwitches < 0 || row.ThrottledUS < 0 || row.Periods < 0 ||
		row.ThrottledPeriods < 0 ||
		row.Elapsed <= 0 ||
		math.IsNaN(row.Elapsed) ||
		math.IsInf(row.Elapsed, 0)
}

func knownScenarioUnit(row *Row, units []unit) bool {
	for _, u := range units {
		if row.Group == u.name && row.Kind == u.kind && row.Weight == u.weight && row.Threads == u.threads {
			return true
		}
	}

	return false
}

func isQoSChild(row *Row) bool {
	return row.Scenario == valueQosNested && row.Kind == "child" && row.Parent == qosBurstableLabel && row.Weight == 100 &&
		row.Threads == 2 &&
		(row.Group == qosBurstablePodALabel || row.Group == valueQosBurstablePodB)
}

func appendQoSPodMetrics(meta Meta, index map[key]Row, result *Result, scenario, mode string) error {
	for _, child := range []string{qosBurstablePodALabel, valueQosBurstablePodB} {
		var values, machine []float64

		for rep := 1; rep <= meta.Reps; rep++ {
			a, okA := index[key{scenario, mode, qosBurstablePodALabel, rep}]

			b, okB := index[key{scenario, mode, valueQosBurstablePodB, rep}]
			if !okA || !okB || a.Usage > math.MaxInt64-b.Usage || a.Usage+b.Usage <= 0 {
				return errors.New("missing or empty QoS pod data")
			}

			n := a.Usage
			if child == b.Group {
				n = b.Usage
			}

			fraction := float64(n) / float64(a.Usage+b.Usage)
			values = append(values, fraction*100)
			parentTotal := index[key{scenario, mode, qosBurstableLabel, rep}].Usage + index[key{scenario, mode, valueQosGuaranteed, rep}].Usage
			machine = append(machine, float64(n)/float64(parentTotal)*100)
		}

		mean, sd := meanSD(values)
		mm, ms := meanSD(machine)
		result.Pods = append(
			result.Pods,
			PodShare{
				Scenario:     scenario,
				Mode:         mode,
				Parent:       qosBurstableLabel,
				Child:        child,
				Weight:       100,
				Threads:      2,
				MeanPct:      rounded(mean, 3),
				SDPct:        rounded(sd, 3),
				MachinePct:   rounded(mm, 3),
				MachineSDPct: rounded(ms, 3),
				N:            len(values),
			},
		)
		expected := 50.0
		result.Metrics = append(
			result.Metrics,
			metric(
				scenario,
				mode,
				child,
				"child",
				qosBurstableLabel,
				100,
				2,
				"",
				"pod_share_within_parent_pct",
				values,
				"percent",
				&expected,
				"equal pod weights and thread counts",
			),
		)
	}

	return nil
}

func appendLatencyMetrics(meta Meta, index map[key]Row, result *Result, scenario, mode string) error {
	if scenario == fieldLatency {
		for _, field := range []struct {
			name string
			get  func(Row) *float64
		}{{"wakeup_p50_us", func(r Row) *float64 { return r.P50 }}, {"wakeup_p99_us", func(r Row) *float64 { return r.P99 }}, {"wakeup_p999_us", func(r Row) *float64 { return r.P999 }}, {"wakeup_max_us", func(r Row) *float64 { return r.Max }}} {
			var values []float64

			for rep := 1; rep <= meta.Reps; rep++ {
				value := field.get(index[key{scenario, mode, "probe", rep}])
				if value != nil {
					if math.IsNaN(*value) || math.IsInf(*value, 0) || *value < 0 {
						return errors.New("invalid wakeup latency")
					}

					values = append(values, *value)
				}
			}

			if len(values) > 0 {
				result.Metrics = append(
					result.Metrics,
					metric(scenario, mode, "probe", fieldGroup, "", 100, 1, "", field.name, values, "microseconds", nil, "1 ms timer"),
				)
			}
		}
	}

	return nil
}

func appendQuotaMetrics(meta Meta, index map[key]Row, result *Result, scenario, mode string) {
	if scenario == modeQuota {
		var usage, wall, periods []float64

		for rep := 1; rep <= meta.Reps; rep++ {
			row := index[key{scenario, mode, modeLimited, rep}]
			if row.Usage > 0 {
				usage = append(usage, float64(row.ThrottledUS)/float64(row.Usage)*100)
			}

			wall = append(wall, float64(row.ThrottledUS)/(row.Elapsed*1e6)*100)
			if row.Periods > 0 {
				periods = append(periods, float64(row.ThrottledPeriods)/float64(row.Periods)*100)
			}
		}

		for _, v := range []struct {
			name, note string
			values     []float64
		}{{"throttled_usage_pct", "throttled_usec / usage_usec", usage}, {"throttled_wall_pct", "throttled_usec / wall time", wall}, {"throttled_periods_pct", "nr_throttled / nr_periods", periods}} {
			if len(v.values) > 0 {
				result.Metrics = append(
					result.Metrics,
					metric(
						scenario,
						mode,
						modeLimited,
						fieldGroup,
						"",
						100,
						2,
						"50000 100000",
						v.name,
						v.values,
						"percent",
						nil,
						v.note,
					),
				)
			}
		}
	}
}

func invalidModesMetadata(rows []Row, meta Meta) bool {
	return meta.CPUs < 1 || meta.Reps < 1 || meta.Rows != len(rows) || len(rows) == 0 || len(meta.Modes) == 0 ||
		len(meta.Scenarios) == 0
}

func calculateObservedShares(meta Meta, scenarios map[string][]unit, index map[key]Row, shares map[key]float64) error {
	for _, scenario := range meta.Scenarios {
		for _, mode := range meta.Modes {
			for rep := 1; rep <= meta.Reps; rep++ {
				var total int64

				for _, u := range scenarios[scenario] {
					row, ok := index[key{scenario, mode, u.name, rep}]
					if !ok {
						return fmt.Errorf("missing %s/%s/%s rep %d", scenario, mode, u.name, rep)
					}

					if row.Usage > math.MaxInt64-total {
						return errors.New("CPU usage overflow")
					}

					total += row.Usage
				}

				if total <= 0 {
					return errors.New("zero total CPU usage")
				}

				for _, u := range scenarios[scenario] {
					k := key{scenario, mode, u.name, rep}
					shares[k] = float64(index[k].Usage) / float64(total)
				}
			}
		}
	}

	return nil
}

func accumulateEffectiveWeights(
	meta Meta,
	mode string,
	units []unit,
	effective map[string]float64,
	total float64,
) float64 {
	for _, u := range units {
		multiplier := 1

		switch mode {
		case modeConcur:
			multiplier = min(u.threads, meta.CPUs)
		case "max":
			multiplier = meta.CPUs
		case "tasks":
			multiplier = u.threads
		}

		effective[u.name] = float64(u.weight) * float64(multiplier)
		total += effective[u.name]
	}

	return total
}

func validateModesAndScenarios(
	meta Meta,
	scenarios map[string][]unit,
	validModes, modeSet, scenarioSet map[string]bool,
) error {
	for _, m := range meta.Modes {
		if !validModes[m] || modeSet[m] {
			return fmt.Errorf("invalid mode %q", m)
		}

		modeSet[m] = true
	}

	for _, s := range meta.Scenarios {
		if _, ok := scenarios[s]; !ok || scenarioSet[s] {
			return fmt.Errorf("invalid scenario %q", s)
		}

		scenarioSet[s] = true
	}

	return nil
}
