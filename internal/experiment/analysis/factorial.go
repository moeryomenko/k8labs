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

type factorialAnalyzer struct {
	historical  bool
	required    map[[2]string]int
	result      FactorialResult
	comparisons []comparison
}

type factorialMode struct {
	policy, contrast, family string
	effect                   float64
}

func analyzeFactorial(rows []FactorialRow, required map[[2]string]int, historical bool) (FactorialResult, error) {
	groups, groupsErr := groupFactorialObservations(rows, historical)
	if groupsErr != nil {
		return FactorialResult{}, groupsErr
	}

	a := &factorialAnalyzer{
		historical: historical,
		required:   required,
		result: FactorialResult{
			Verdicts:           []FactorialVerdict{},
			Skipped:            []FactorialSkip{},
			BootstrapAvailable: true,
		},
		comparisons: []comparison{},
	}
	for _, k := range sortedFactorialKeys(groups) {
		if err := a.analyzeGroup(k, groups[k]); err != nil {
			return a.result, err
		}
	}

	if err := a.applyFamilySizes(); err != nil {
		return FactorialResult{}, err
	}

	for i := range a.comparisons {
		a.result.Verdicts = append(a.result.Verdicts, a.comparisons[i].FactorialVerdict)
	}

	return a.result, nil
}

func sortedFactorialKeys(groups map[groupKey]map[string]map[string]map[string]float64) []groupKey {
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

	return keys
}

func (a *factorialAnalyzer) analyzeGroup(k groupKey, byArm map[string]map[string]map[string]float64) error {
	control := byArm["eevdf"]
	if control == nil {
		if !a.historical {
			return fmt.Errorf("missing control for %s", k.workload)
		}

		a.result.Skipped = append(
			a.result.Skipped,
			FactorialSkip{Workload: k.workload, Metric: k.metric, Reason: "no control arm"},
		)

		return nil
	}

	arms := factorialArms(byArm)
	lower := lowerIsBetter(k, k.direction == "lower-is-better")
	throttle := strings.Contains(strings.ToLower(k.metric), "throttl")

	allPolicies := factorialPolicies(byArm)
	for _, arm := range arms {
		a.analyzeArm(k, arm, byArm[arm], control, allPolicies, lower, throttle)
	}

	return nil
}

func factorialArms(byArm map[string]map[string]map[string]float64) []string {
	arms := make([]string, 0, len(byArm))
	for arm := range byArm {
		if arm != "eevdf" {
			arms = append(arms, arm)
		}
	}

	sort.Strings(arms)

	return arms
}

func factorialPolicies(byArm map[string]map[string]map[string]float64) map[string]bool {
	allPolicies := map[string]bool{}

	for _, p := range byArm {
		for name := range p {
			allPolicies[name] = true
		}
	}

	return allPolicies
}

func (a *factorialAnalyzer) analyzeArm(
	k groupKey,
	arm string,
	policies, control map[string]map[string]float64,
	allPolicies map[string]bool,
	lower, throttle bool,
) {
	capable := supportsBandwidthControl(a.historical, arm)
	if throttle && !capable {
		a.result.Skipped = append(
			a.result.Skipped,
			FactorialSkip{Workload: k.workload, Metric: k.metric, Scheduler: arm, Reason: "scheduler cannot honour cpu.max"},
		)

		return
	}

	for _, mode := range factorialModes(a.historical, control, policies, allPolicies, capable, throttle) {
		a.analyzeMode(k, arm, mode, policies, control, lower)
	}
}

func factorialModes(
	historical bool,
	control, policies map[string]map[string]float64,
	allPolicies map[string]bool,
	capable, throttle bool,
) []factorialMode {
	if throttle {
		policy := selectHistoricalPolicy(historical, allPolicies, modeLimited)
		return []factorialMode{{policy, fieldThrottling, fieldThrottling, 0.1}}
	}

	modes := []factorialMode{}
	if !historical || (control[modeUnlimited] != nil && policies[modeUnlimited] != nil) {
		modes = append(modes, factorialMode{modeUnlimited, "performance", schedulerUnlimitedLabel, 0.05})
	} else if len(allPolicies) <= 1 {
		for _, name := range sortedPolicyNames(policies) {
			modes = append(modes, factorialMode{name, "performance", schedulerUnlimitedLabel, .05})
		}
	}

	if supportsBandwidthComparison(historical, control, policies, capable) {
		modes = append(modes, factorialMode{"", performanceInteractionLabel, "quota_interaction", 0.05})
	}

	return modes
}

func sortedPolicyNames(m map[string]map[string]float64) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

func sortedBlockNames(m map[string]float64) []string {
	names := make([]string, 0, len(m))
	for name := range m {
		names = append(names, name)
	}

	sort.Strings(names)

	return names
}

func (a *factorialAnalyzer) analyzeMode(
	k groupKey,
	arm string,
	mode factorialMode,
	policies, control map[string]map[string]float64,
	lower bool,
) {
	policy := mode.policy
	if mode.contrast == performanceInteractionLabel {
		policy = modeUnlimited
	}

	names := sortedBlockNames(control[policy])

	logs := factorialLogs(names, mode, policies, control, lower)
	if len(logs) < 3 {
		skip := FactorialSkip{Workload: k.workload, Metric: k.metric, Scheduler: arm, Reason: "fewer than 3 paired blocks"}

		if a.historical {
			n := len(logs)
			skip.SharedBlocks = &n
		}

		a.result.Skipped = append(a.result.Skipped, skip)

		return
	}

	n := len(logs)

	c := buildFactorialComparison(k, arm, mode, logs)
	if a.required[[2]string{k.workload, k.metric}] > n {
		c.Decision = "incomplete"
		a.result.Verdicts = append(a.result.Verdicts, c.FactorialVerdict)

		return
	}

	c.scores = [3]float64{
		score(c.mean, c.se),
		score(c.mean-math.Log(1-mode.effect), c.se),
		score(c.mean-math.Log(1+mode.effect), c.se),
	}
	if c.Descriptive {
		c.Decision = modeDescriptive
	}

	a.comparisons = append(a.comparisons, c)
}

func factorialLogs(
	names []string,
	mode factorialMode,
	policies, control map[string]map[string]float64,
	lower bool,
) []float64 {
	logs := []float64{}

	for _, name := range names {
		var (
			x  float64
			ok bool
		)
		if mode.contrast == performanceInteractionLabel {
			x, ok = interactionLog(name, policies, control, lower)
		} else {
			x, ok = contrastLog(name, mode.policy, policies, control, lower)
		}

		if !ok {
			continue
		}

		logs = append(logs, x)
	}

	return logs
}

func interactionLog(name string, policies, control map[string]map[string]float64, lower bool) (float64, bool) {
	cu, cok := control[modeUnlimited][name]
	cl, lok := control[modeLimited][name]
	au, aok := policies[modeUnlimited][name]

	al, bok := policies[modeLimited][name]
	if !cok || !lok || !aok || !bok {
		return 0, false
	}

	x := math.Log(al/cl) - math.Log(au/cu)
	if lower {
		x = -x
	}

	return x, true
}

func contrastLog(name, policy string, policies, control map[string]map[string]float64, lower bool) (float64, bool) {
	a, ok := policies[policy][name]

	c, cok := control[policy][name]
	if !ok || !cok {
		return 0, false
	}

	x := math.Log(a / c)
	if lower {
		x = -x
	}

	return x, true
}

func buildFactorialComparison(k groupKey, arm string, mode factorialMode, logs []float64) comparison {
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

	return comparison{
		FactorialVerdict: FactorialVerdict{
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
		},
		mean: mean,
		se:   se,
		df:   n - 1,
	}
}

func (a *factorialAnalyzer) applyFamilySizes() error {
	sizes := map[string]int{schedulerUnlimitedLabel: 25, "quota_interaction": 10, fieldThrottling: 20}
	for family, size := range sizes {
		if err := applyFamilyDecisions(a.comparisons, family, size); err != nil {
			return err
		}
	}

	return nil
}

func applyFamilyDecisions(cs []comparison, family string, size int) error {
	indices := factorialFamilyIndices(cs, family)
	if len(indices) > size {
		return fmt.Errorf("more contrasts than declared family %s", family)
	}

	for _, equiv := range []bool{false, true} {
		sortFamilyIndices(cs, indices, equiv)

		for pos, index := range indices {
			if applyFamilyDecision(&cs[index], equiv, size, pos) {
				break
			}
		}
	}

	return nil
}

func factorialFamilyIndices(cs []comparison, family string) []int {
	indices := []int{}

	for i := range cs {
		c := &cs[i]
		if c.Family == family && !c.Descriptive && c.Decision != "incomplete" {
			indices = append(indices, i)
		}
	}

	return indices
}

func sortFamilyIndices(cs []comparison, indices []int, equiv bool) {
	sort.Slice(indices, func(i, j int) bool {
		a, b := cs[indices[i]], cs[indices[j]]
		if equiv {
			return math.Min(a.scores[1], -a.scores[2]) > math.Min(b.scores[1], -b.scores[2])
		}

		return math.Abs(a.scores[0]) > math.Abs(b.scores[0])
	})
}

func applyFamilyDecision(c *comparison, equiv bool, size, pos int) bool {
	value := math.Abs(c.scores[0])
	sided := 2.0

	if equiv {
		value = math.Min(c.scores[1], -c.scores[2])
		sided = 1
	}

	if value < tCritical(1-0.05/(sided*float64(size-pos)), c.df) {
		return true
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

	return false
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
