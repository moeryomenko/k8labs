package freeze

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"strconv"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/cpulimits"
)

// Calibration is a pilot-only policy recommendation. Admission separately
// verifies provenance, policy identity and readback before any live use.
type Calibration struct {
	Protocol string              `json:"protocol"`
	Status   string              `json:"status"`
	Target   map[string]float64  `json:"throttled_period_ratio_target"`
	Policies []CalibrationPolicy `json:"policies"`
}
type CalibrationPolicy struct {
	Workload   string                `json:"workload"`
	Fit        int                   `json:"fit_millicores"`
	Low        int                   `json:"low_millicores"`
	Status     string                `json:"status"`
	Evidence   []CalibrationEvidence `json:"evidence"`
	Limitation *string               `json:"limitation"`
}
type CalibrationEvidence struct {
	Block  string  `json:"block_id"`
	Cell   string  `json:"cell_id"`
	Level  string  `json:"level"`
	Policy string  `json:"policy"`
	Quota  *int    `json:"quota_millicores"`
	Ratio  float64 `json:"throttled_period_ratio"`
	InBand bool    `json:"in_target_band"`
}
type (
	calibrationBlock  struct{ run, block, cell, workload, policy string }
	calibrationSample struct {
		calibrationBlock
		level string
		quota *int
		ratio float64
	}
)

func readCalibrationCSV(input io.Reader, required ...string) ([]map[string]string, error) {
	data, err := io.ReadAll(io.LimitReader(input, (32<<20)+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 32<<20 {
		return nil, errors.New("CSV exceeds size limit")
	}

	r := csv.NewReader(bytes.NewReader(data))

	rows, err := r.ReadAll()
	if err != nil {
		return nil, err
	}

	return validateCalibrationRows(required, rows)
}

func validateCalibrationRows(required []string, rows [][]string) ([]map[string]string, error) {
	if len(rows) == 0 {
		return nil, errors.New("empty CSV")
	}

	headers := map[string]int{}
	for i, k := range rows[0] {
		if _, ok := headers[k]; ok {
			return nil, fmt.Errorf("duplicate CSV column %q", k)
		}

		headers[k] = i
	}

	for _, k := range required {
		if _, ok := headers[k]; !ok {
			return nil, fmt.Errorf("missing CSV column %q", k)
		}
	}

	out := make([]map[string]string, 0, len(rows)-1)
	for _, row := range rows[1:] {
		m := make(map[string]string, len(headers))
		for k, i := range headers {
			m[k] = row[i]
		}

		out = append(out, m)
	}

	return out, nil
}

// CalibrateCPU checks complete pilot rows, never synthesizes missing evidence,
// and retains explicit FAIL policies if no finite target-band sample exists.
// Synthetic, wrong-phase, duplicated or contradictory inputs are rejected.
func CalibrateCPU(blocksInput, cgroupsInput io.Reader) (Calibration, error) {
	result := Calibration{
		Protocol: cpuLimitsV1Label,
		Status:   statusFAIL,
		Target:   map[string]float64{"minimum": 0.10, "maximum": 0.40},
		Policies: []CalibrationPolicy{},
	}
	if blocksInput == nil || cgroupsInput == nil {
		return result, errors.New("pilot inputs required")
	}

	rows, err := readCalibrationCSV(blocksInput, "run_id", "block_id", "cell_id", "workload", "policy", "status", "phase")
	if err != nil {
		return result, err
	}

	workloads := []string{workloadCpuBound, valueIoBound, valueMemoryBound, modeHybrid}

	allowed := map[string]bool{}
	for _, w := range workloads {
		allowed[w] = true
	}

	blocks, indices, err := collectCalibrationBlocks(rows, allowed)
	if err != nil {
		return result, err
	}

	cgroups, err := readCalibrationCSV(cgroupsInput, "run_id", "block_id", "cell_id", "window", "level", "key", "value")
	if err != nil {
		return result, err
	}

	values, err := collectCalibrationValues(cgroups, indices)
	if err != nil {
		return result, err
	}

	samples, err := collectCalibrationSamples(blocks, values)
	if err != nil {
		return result, err
	}

	defaults := calibrationDefaults()

	result.Status = statusPASS
	for _, workload := range workloads {
		policy := buildCalibrationPolicy(&result, workload, defaults[workload], samples)
		result.Policies = append(result.Policies, policy)
	}

	return result, nil
}

func collectCalibrationBlocks(
	rows []map[string]string,
	allowed map[string]bool,
) ([]calibrationBlock, map[string]int, error) {
	blocks := []calibrationBlock{}
	indices := map[string]int{}

	for _, row := range rows {
		if err := validateCalibrationProvenance(row); err != nil {
			return nil, nil, err
		}

		if row["phase"] != "pilot" {
			return nil, nil, errors.New("pilot calibration requires non-synthetic pilot rows")
		}

		if row["status"] != "complete" {
			continue
		}

		b := calibrationBlock{row["run_id"], row["block_id"], row["cell_id"], row["workload"], row["policy"]}

		key := b.run + "\x00" + b.block + "\x00" + b.cell
		if !validCalibrationBlock(b, allowed) {
			return nil, nil, errors.New("invalid pilot block")
		}

		if _, ok := indices[key]; ok {
			return nil, nil, errors.New("duplicate pilot cell")
		}

		indices[key] = len(blocks)
		blocks = append(blocks, b)
	}

	return blocks, indices, nil
}

func validCalibrationBlock(b calibrationBlock, allowed map[string]bool) bool {
	return b.run != "" && b.block != "" && b.cell != "" && b.policy != "" && allowed[b.workload]
}

func collectCalibrationValues(
	cgroups []map[string]string,
	indices map[string]int,
) (map[string]map[string]string, error) {
	values := map[string]map[string]string{}

	for _, row := range cgroups {
		if err := validateCalibrationProvenance(row); err != nil {
			return nil, err
		}

		base := row["run_id"] + "\x00" + row["block_id"] + "\x00" + row["cell_id"]
		if _, ok := indices[base]; !ok {
			continue
		}

		level, ok := calibrationCgroupLevel(row)
		if !ok {
			continue
		}

		key, ok := calibrationCgroupKey(row)
		if !ok {
			continue
		}

		if row["value"] == "" {
			return nil, errors.New("empty cgroup value")
		}

		group := base + "\x00" + level
		if err := recordCalibrationCgroupValue(values, group, key, row["value"]); err != nil {
			return nil, err
		}
	}

	return values, nil
}

func calibrationCgroupLevel(row map[string]string) (string, bool) {
	level := row["level"]
	if level != "container_leaf" && level != "container_scope" && level != "pod_slice" {
		return "", false
	}

	return level, true
}

func calibrationCgroupKey(row map[string]string) (string, bool) {
	key := row["key"]
	switch key {
	case "cpu.stat.nr_periods", "cpu.stat.nr_throttled":
		if row["window"] != "measurement_delta" {
			return "", false
		}
	case "cpu.max.quota", "cpu.max.period":
		if row["window"] != "start" && row["window"] != "end" {
			return "", false
		}
	default:
		return "", false
	}

	return key, true
}

func recordCalibrationCgroupValue(
	values map[string]map[string]string,
	group, key, value string,
) error {
	if values[group] == nil {
		values[group] = map[string]string{}
	}

	if prior, ok := values[group][key]; ok && prior != value {
		return errors.New("conflicting cgroup values")
	}

	values[group][key] = value

	return nil
}

func calibrationDefaults() map[string][2]int {
	defaults := map[string][2]int{}

	for _, c := range cpulimits.Cells() {
		if c.Condition != modeSolo || c.Limit == nil {
			continue
		}

		v := defaults[c.Workload]
		if c.Policy == fitLabel {
			v[0] = *c.Limit
		}

		if c.Policy == "burstable-low" {
			v[1] = *c.Limit
		}

		defaults[c.Workload] = v
	}

	return defaults
}

func buildCalibrationPolicy(
	result *Calibration,
	workload string,
	d [2]int,
	samples []calibrationSample,
) CalibrationPolicy {
	policy := CalibrationPolicy{
		Workload: workload,
		Fit:      d[0],
		Low:      d[1],
		Status:   statusFAIL,
		Evidence: []CalibrationEvidence{},
	}
	fit := d[0]

	var best *calibrationSample

	for i := range samples {
		s := &samples[i]
		if s.workload != workload {
			continue
		}

		if s.policy == fitLabel && s.quota != nil && *s.quota > fit {
			fit = *s.quota
		}

		inBand := s.ratio >= 0.1 && s.ratio <= 0.4

		policy.Evidence = append(
			policy.Evidence,
			CalibrationEvidence{s.block, s.cell, s.level, s.policy, s.quota, s.ratio, inBand},
		)
		if preferCalibrationSample(s, best, inBand) {
			best = s
		}
	}

	setCalibrationPolicy(result, &policy, fit, best)

	return policy
}

func preferCalibrationSample(s, best *calibrationSample, inBand bool) bool {
	if s.quota == nil || !inBand {
		return false
	}

	if best == nil {
		return true
	}

	dist := math.Abs(s.ratio - .25)

	bestDist := math.Abs(best.ratio - .25)
	if dist < bestDist {
		return true
	}

	return dist == bestDist && *s.quota < *best.quota
}

func collectCalibrationSamples(
	blocks []calibrationBlock,
	values map[string]map[string]string,
) ([]calibrationSample, error) {
	samples := []calibrationSample{}

	for _, b := range blocks {
		for _, level := range []string{"container_leaf", "container_scope", "pod_slice"} {
			v := values[b.run+"\x00"+b.block+"\x00"+b.cell+"\x00"+level]
			if v["cpu.stat.nr_periods"] == "" || v["cpu.stat.nr_throttled"] == "" {
				continue
			}

			periods, throttled, periodsErr := parseThrottleCounters(v)
			if periodsErr != nil {
				return nil, periodsErr
			}

			quota, quotaErr := parseCalibrationQuota(v)
			if quotaErr != nil {
				return nil, quotaErr
			}

			samples = append(samples, calibrationSample{b, level, quota, float64(throttled) / float64(periods)})

			break
		}
	}

	return samples, nil
}

func setCalibrationPolicy(result *Calibration, policy *CalibrationPolicy, fit int, best *calibrationSample) {
	if best != nil && *best.quota <= fit {
		policy.Fit = fit
		policy.Low = *best.quota
		policy.Status = statusPASS
	} else {
		reason := "pilot calibration did not produce a finite quota with a 10 to 40 percent throttled-period ratio; approved defaults remain in use"
		if best != nil {
			reason = "target-band quota exceeds fit policy; approved defaults remain in use"
		}

		policy.Limitation = &reason
		result.Status = statusFAIL
	}
}

func parseThrottleCounters(v map[string]string) (periods, throttled int64, err error) {
	periods, e := strconv.ParseInt(v["cpu.stat.nr_periods"], 10, 64)
	if e != nil || periods <= 0 {
		return 0, 0, errors.New("invalid nr_periods")
	}

	throttled, e = strconv.ParseInt(v["cpu.stat.nr_throttled"], 10, 64)
	if e != nil || throttled < 0 || throttled > periods {
		return 0, 0, errors.New("invalid nr_throttled")
	}

	if v["cpu.max.quota"] == "" || v["cpu.max.period"] == "" {
		return 0, 0, errors.New("missing cpu.max observation")
	}

	return periods, throttled, nil
}

func parseCalibrationQuota(v map[string]string) (*int, error) {
	var quota *int

	if q := v["cpu.max.quota"]; q != "" && q != "max" {
		number, e := strconv.ParseInt(q, 10, 64)
		if e != nil || number <= 0 {
			return nil, errors.New("invalid quota")
		}

		period, e := strconv.ParseInt(v["cpu.max.period"], 10, 64)
		if e != nil || period <= 0 {
			return nil, errors.New("invalid quota period")
		}

		milli := math.RoundToEven(1000 * float64(number) / float64(period))
		if milli <= 0 || milli > math.MaxInt32 {
			return nil, errors.New("invalid quota millicores")
		}

		v := int(milli)
		quota = &v
	}

	return quota, nil
}

// FailedCalibration returns explicit failed defaults when pilot input cannot be
// read or validated; it never grants admission.
func FailedCalibration(cause error) Calibration {
	result := Calibration{
		Protocol: cpuLimitsV1Label,
		Status:   statusFAIL,
		Target:   map[string]float64{"minimum": 0.1, "maximum": 0.4},
		Policies: []CalibrationPolicy{},
	}
	defaults := map[string][2]int{}

	for _, c := range cpulimits.Cells() {
		if c.Condition != modeSolo || c.Limit == nil {
			continue
		}

		v := defaults[c.Workload]
		if c.Policy == fitLabel {
			v[0] = *c.Limit
		}

		if c.Policy == "burstable-low" {
			v[1] = *c.Limit
		}

		defaults[c.Workload] = v
	}

	reason := "pilot calibration input failed"
	if cause != nil {
		reason += ": " + cause.Error()
	}

	for _, workload := range []string{workloadCpuBound, valueIoBound, valueMemoryBound, modeHybrid} {
		v := defaults[workload]
		result.Policies = append(
			result.Policies,
			CalibrationPolicy{
				Workload:   workload,
				Fit:        v[0],
				Low:        v[1],
				Status:     statusFAIL,
				Evidence:   []CalibrationEvidence{},
				Limitation: &reason,
			},
		)
	}

	return result
}

// Optional provenance columns must be explicit and consistent when supplied.
func validateCalibrationProvenance(row map[string]string) error {
	if v, ok := row["synthetic"]; ok && v != "false" {
		return errors.New("synthetic or unknown calibration provenance")
	}

	if v, ok := row["protocol"]; ok && v != cpuLimitsV1Label {
		return errors.New("invalid calibration protocol")
	}

	return nil
}
