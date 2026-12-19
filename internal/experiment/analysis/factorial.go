package analysis

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
)

type FactorialRow struct {
	Block     string `json:"block_id"`
	Workload  string `json:"workload"`
	Metric    string `json:"metric"`
	Scheduler string `json:"scheduler"`
	Policy    string `json:"policy"`
	Direction string `json:"direction"`
	Value     string `json:"value"`
	Phase     string `json:"phase,omitempty"`
	Synthetic *bool  `json:"synthetic,omitempty"`
}

func (r *FactorialRow) UnmarshalJSON(data []byte) error {
	type row FactorialRow
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{"phase", "synthetic"} {
		if v, ok := fields[key]; ok && bytes.Equal(bytes.TrimSpace(v), []byte("null")) {
			return fmt.Errorf("null %s provenance", key)
		}
	}
	var parsed row
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&parsed); err != nil {
		return err
	}
	*r = FactorialRow(parsed)
	return nil
}

type FactorialVerdict struct {
	Workload      string  `json:"workload"`
	Metric        string  `json:"metric"`
	Scheduler     string  `json:"scheduler"`
	Policy        string  `json:"policy,omitempty"`
	Contrast      string  `json:"contrast"`
	Family        string  `json:"family"`
	Blocks        int     `json:"blocks"`
	Ratio         float64 `json:"geometric_mean_ratio"`
	CILow         float64 `json:"ci_low"`
	CIHigh        float64 `json:"ci_high"`
	BootstrapLow  float64 `json:"bootstrap_low"`
	BootstrapHigh float64 `json:"bootstrap_high"`
	Decision      string  `json:"decision"`
	Effect        float64 `json:"effect"`
	Descriptive   bool    `json:"descriptive"`
}

func (v FactorialVerdict) MarshalJSON() ([]byte, error) {
	type fields FactorialVerdict
	var policy *string
	if v.Policy != "" {
		policy = &v.Policy
	}
	return json.Marshal(struct {
		fields
		Policy *string `json:"policy"`
	}{fields: fields(v), Policy: policy})
}

type FactorialSkip struct {
	Workload     string `json:"workload"`
	Metric       string `json:"metric"`
	Scheduler    string `json:"scheduler,omitempty"`
	Reason       string `json:"reason"`
	SharedBlocks *int   `json:"shared_blocks,omitempty"`
}
type FactorialResult struct {
	Verdicts           []FactorialVerdict `json:"verdicts"`
	Skipped            []FactorialSkip    `json:"skipped"`
	BootstrapAvailable bool               `json:"bootstrap_available"`
}
type (
	groupKey   struct{ workload, metric, direction string }
	comparison struct {
		FactorialVerdict
		mean, se float64
		df       int
		scores   [3]float64
	}
)

func tCritical(p float64, df int) float64 {
	z := math.Sqrt2 * math.Erfinv(2*p-1)
	d := float64(df)
	z2 := z * z
	z3 := z * z2
	z5 := z3 * z2
	z7 := z5 * z2
	return z + (z3+z)/(4*d) + (5*z5+16*z3+3*z)/(96*d*d) + (3*z7+19*z5+17*z3-15*z)/(384*d*d*d)
}

func score(n, se float64) float64 {
	if se > 0 {
		return n / se
	}
	if n > 0 {
		return math.Inf(1)
	}
	if n < 0 {
		return math.Inf(-1)
	}
	return 0
}

// AnalyzeFactorial computes paired contrasts and planned-family Holm decisions.
// Bootstrap uses the historical fixed CPython resampling stream.
func AnalyzeFactorial(rows []FactorialRow) (FactorialResult, error) {
	return analyzeFactorial(rows, nil, false)
}

// AnalyzeHistoricalFactorial calculates historical, unverified observations.
// Incomplete results are excluded from Holm correction; renderers must mask
// their interval fields. This calculation does not establish provenance.
func AnalyzeHistoricalFactorial(rows []FactorialRow, required map[[2]string]int) (FactorialResult, error) {
	for k, n := range required {
		if k[0] == "" || k[1] == "" || n < 1 {
			return FactorialResult{}, errors.New("invalid frozen count")
		}
	}
	return analyzeFactorial(rows, required, true)
}

func analyzeFactorial(rows []FactorialRow, required map[[2]string]int, historical bool) (FactorialResult, error) {
	groups, groupsErr := groupFactorialObservations(rows, historical)
	if groupsErr != nil {
		return FactorialResult{}, groupsErr
	}
	keys := make([]groupKey, 0, len(groups))
	for k := range groups {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].workload == keys[j].workload {
			return keys[i].metric < keys[j].metric
		}
		return keys[i].workload < keys[j].workload
	})
	result := FactorialResult{Verdicts: []FactorialVerdict{}, Skipped: []FactorialSkip{}, BootstrapAvailable: true}
	cs := []comparison{}
	for _, k := range keys {
		byArm := groups[k]
		control := byArm["eevdf"]
		if control == nil {
			if !historical {
				return result, fmt.Errorf("missing control for %s", k.workload)
			}
			result.Skipped = append(
				result.Skipped,
				FactorialSkip{Workload: k.workload, Metric: k.metric, Reason: "no control arm"},
			)
			continue
		}
		arms := make([]string, 0, len(byArm))
		for arm := range byArm {
			if arm != "eevdf" {
				arms = append(arms, arm)
			}
		}
		sort.Strings(arms)
		lower := k.direction == "lower-is-better"
		lower = lowerIsBetter(k, lower)
		throttle := strings.Contains(strings.ToLower(k.metric), "throttl")
		allPolicies := map[string]bool{}
		for _, p := range byArm {
			for name := range p {
				allPolicies[name] = true
			}
		}
		for _, arm := range arms {
			policies := byArm[arm]
			capable := supportsBandwidthControl(historical, arm)
			if throttle && !capable {
				result.Skipped = append(
					result.Skipped,
					FactorialSkip{Workload: k.workload, Metric: k.metric, Scheduler: arm, Reason: "scheduler cannot honour cpu.max"},
				)
				continue
			}
			modes := []struct {
				policy, contrast, family string
				effect                   float64
			}{}
			if throttle {
				policy := modeLimited
				policy = selectHistoricalPolicy(historical, allPolicies, policy)
				modes = append(modes, struct {
					policy, contrast, family string
					effect                   float64
				}{policy, fieldThrottling, fieldThrottling, 0.1})
			} else {
				if !historical || (control[modeUnlimited] != nil && policies[modeUnlimited] != nil) {
					modes = append(modes, struct {
						policy, contrast, family string
						effect                   float64
					}{modeUnlimited, "performance", schedulerUnlimitedLabel, 0.05})
				} else if len(allPolicies) <= 1 {
					names := []string{}
					for name := range policies {
						names = append(names, name)
					}
					sort.Strings(names)
					for _, name := range names {
						modes = append(modes, struct {
							policy, contrast, family string
							effect                   float64
						}{name, "performance", schedulerUnlimitedLabel, .05})
					}
				}
				if supportsBandwidthComparison(historical, control, policies, capable) {
					modes = append(modes, struct {
						policy, contrast, family string
						effect                   float64
					}{"", performanceInteractionLabel, "quota_interaction", 0.05})
				}
			}
			for _, mode := range modes {
				names := []string{}
				policy := mode.policy
				if mode.contrast == performanceInteractionLabel {
					policy = modeUnlimited
				}
				for name := range control[policy] {
					names = append(names, name)
				}
				sort.Strings(names)
				logs := []float64{}
				for _, name := range names {
					if mode.contrast == performanceInteractionLabel {
						cu, cok := control[modeUnlimited][name]
						cl, lok := control[modeLimited][name]
						au, aok := policies[modeUnlimited][name]
						al, bok := policies[modeLimited][name]
						if !cok || !lok || !aok || !bok {
							continue
						}
						x := math.Log(al/cl) - math.Log(au/cu)
						if lower {
							x = -x
						}
						logs = append(logs, x)
					} else {
						a, ok := policies[mode.policy][name]
						c, cok := control[mode.policy][name]
						if !ok || !cok {
							continue
						}
						x := math.Log(a / c)
						if lower {
							x = -x
						}
						logs = append(logs, x)
					}
				}
				if len(logs) < 3 {
					skip := FactorialSkip{Workload: k.workload, Metric: k.metric, Scheduler: arm, Reason: "fewer than 3 paired blocks"}
					if historical {
						n := len(logs)
						skip.SharedBlocks = &n
					}
					result.Skipped = append(result.Skipped, skip)
					continue
				}
				n := len(logs)
				mean := 0.0
				for _, v := range logs {
					mean += v
				}
				mean /= float64(n)
				variance := 0.0
				for _, v := range logs {
					variance += (v - mean) * (v - mean)
				}
				se := math.Sqrt(variance / float64(n-1) / float64(n))
				half := tCritical(0.975, n-1) * se
				rng := newPythonRandom(20261015)
				resamples := make([]float64, 10000)
				resampleFactorialLogs(logs, n, rng, resamples)
				sort.Float64s(resamples)
				bootLow := math.Exp(resamples[249])
				bootHigh := math.Exp(resamples[9749])
				bandLow := math.Log(1 - mode.effect)
				bandHigh := math.Log(1 + mode.effect)
				c := comparison{
					Workload:      k.workload,
					Metric:        k.metric,
					Scheduler:     arm,
					Policy:        mode.policy,
					Contrast:      mode.contrast,
					Family:        mode.family,
					Blocks:        n,
					Ratio:         math.Exp(mean),
					CILow:         math.Exp(mean - half),
					CIHigh:        math.Exp(mean + half),
					BootstrapLow:  bootLow,
					BootstrapHigh: bootHigh,
					Decision:      statusInconclusive,
					Effect:        mode.effect,
					Descriptive:   false,
					mean:          mean,
					se:            se,
					df:            n - 1,
				}
				if required[[2]string{k.workload, k.metric}] > n {
					c.Decision = "incomplete"
					result.Verdicts = append(result.Verdicts, c.FactorialVerdict)
					continue
				}
				c.scores = [3]float64{score(mean, se), score(mean-bandLow, se), score(mean-bandHigh, se)}
				if c.Descriptive {
					c.Decision = modeDescriptive
				}
				cs = append(cs, c)
			}
		}
	}
	sizes := map[string]int{schedulerUnlimitedLabel: 25, "quota_interaction": 10, fieldThrottling: 20}
	for family, size := range sizes {
		indices := []int{}
		for i := range cs {
			c := &cs[i]
			if c.Family == family && !c.Descriptive && c.Decision != "incomplete" {
				indices = append(indices, i)
			}
		}
		if len(indices) > size {
			return FactorialResult{}, fmt.Errorf("more contrasts than declared family %s", family)
		}
		for _, equiv := range []bool{false, true} {
			sort.Slice(indices, func(i, j int) bool {
				a, b := cs[indices[i]], cs[indices[j]]
				if equiv {
					return math.Min(a.scores[1], -a.scores[2]) > math.Min(b.scores[1], -b.scores[2])
				}
				return math.Abs(a.scores[0]) > math.Abs(b.scores[0])
			})
			for pos, index := range indices {
				c := &cs[index]
				value := math.Abs(c.scores[0])
				sided := 2.0
				if equiv {
					value = math.Min(c.scores[1], -c.scores[2])
					sided = 1
				}
				if value < tCritical(1-0.05/(sided*float64(size-pos)), c.df) {
					break
				}
				switch {
				case equiv:
					if c.Decision == statusInconclusive {
						c.Decision = equivalentLabel
					}
				case c.mean >= math.Log(1+c.Effect):
					c.Decision = "improvement"
				case c.mean <= -math.Log(1+c.Effect):
					c.Decision = "regression"
				}
			}
		}
	}
	for i := range cs {
		c := &cs[i]
		result.Verdicts = append(result.Verdicts, c.FactorialVerdict)
	}
	return result, nil
}

func resampleFactorialLogs(logs []float64, n int, rng *pythonRandom, resamples []float64) {
	for i := range resamples {
		sum := 0.0
		for range n {
			sum += logs[rng.below(n)]
		}
		resamples[i] = sum / float64(n)
	}
}

func lowerIsBetter(k groupKey, lower bool) bool {
	if k.direction == "" {
		switch k.metric {
		case "latency_p99_ms",
			"latency_p50_ms",
			"submit_to_scheduled_p99_ms",
			"runqlat_p99_us",
			"runqlen_p99",
			"throttled_period_ratio",
			"throttled_usec",
			"throttled_time_ms",
			"throttled_time_us":
			lower = true
		}
	}
	return lower
}

func selectHistoricalPolicy(historical bool, allPolicies map[string]bool, policy string) string {
	if historical && !allPolicies[policy] {
		policy = ""
		if allPolicies[modeUnlimited] {
			policy = modeUnlimited
		}
	}
	return policy
}

func groupFactorialObservations(
	rows []FactorialRow,
	historical bool,
) (map[groupKey]map[string]map[string]map[string]float64, error) {
	if len(rows) == 0 {
		return nil, errors.New("missing factorial rows")
	}
	groups := map[groupKey]map[string]map[string]map[string]float64{}
	for i := range rows {
		r := &rows[i]
		if err := validateFactorialMetadata(historical, r); err != nil {
			return nil, err
		}
		value, valueErr := parseFactorialObservation(r)
		if valueErr != nil {
			return nil, valueErr
		}
		if err := recordFactorialObservation(groups, r, value); err != nil {
			return nil, err
		}
	}
	return groups, nil
}

func supportsBandwidthComparison(historical bool, control, policies map[string]map[string]float64, capable bool) bool {
	return capable &&
		(!historical || (control[modeLimited] != nil && control[modeUnlimited] != nil && policies[modeLimited] != nil && policies[modeUnlimited] != nil))
}

func validateFactorialMetadata(historical bool, r *FactorialRow) error {
	if err := validateFactorialProvenance(historical, r); err != nil {
		return err
	}
	if (r.Policy != modeUnlimited && r.Policy != modeLimited && (!historical || r.Policy != "")) ||
		(r.Direction != "lower-is-better" && r.Direction != "higher-is-better" && (!historical || r.Direction != "")) {
		return errors.New("unsupported policy or direction")
	}
	return nil
}

func supportsBandwidthControl(historical bool, arm string) bool {
	capable := arm == "scx_lavd" || arm == "scx_mavd"
	if historical {
		normalized := strings.TrimPrefix(strings.ToLower(strings.TrimSpace(arm)), "scx_")
		capable = normalized == "lavd" || normalized == "mavd"
	}
	return capable
}

func recordFactorialObservation(
	groups map[groupKey]map[string]map[string]map[string]float64,
	r *FactorialRow,
	value float64,
) error {
	k := groupKey{r.Workload, r.Metric, r.Direction}
	if groups[k] == nil {
		groups[k] = map[string]map[string]map[string]float64{}
	}
	if groups[k][r.Scheduler] == nil {
		groups[k][r.Scheduler] = map[string]map[string]float64{}
	}
	if groups[k][r.Scheduler][r.Policy] == nil {
		groups[k][r.Scheduler][r.Policy] = map[string]float64{}
	}
	p := groups[k][r.Scheduler][r.Policy]
	if _, ok := p[r.Block]; ok {
		return errors.New("duplicate factorial observation")
	}
	p[r.Block] = value
	return nil
}

func validateFactorialProvenance(historical bool, r *FactorialRow) error {
	if r.Phase != "" && r.Phase != modeConfirmatory {
		return errors.New("non-confirmatory factorial observation")
	}
	if r.Synthetic != nil && !*r.Synthetic {
		return errors.New("non-synthetic observation in synthetic factorial evidence")
	}
	if !historical {
		switch r.Scheduler {
		case "eevdf", "scx_bpfland", "scx_lavd", "scx_mavd", "scx_mlfq", "scx_nitosis":
		default:
			return errors.New("unknown scheduler arm")
		}
	}
	return nil
}

func parseFactorialObservation(r *FactorialRow) (float64, error) {
	value, e := strconv.ParseFloat(r.Value, 64)
	if e != nil || value <= 0 || math.IsNaN(value) || math.IsInf(value, 0) || r.Block == "" || r.Workload == "" ||
		r.Metric == "" ||
		r.Scheduler == "" {
		return 0, errors.New("invalid factorial row")
	}
	return value, nil
}
