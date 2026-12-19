// cpu-phase7-workloads plans or replays recorded phase 7.1-7.3 observations.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"

	"github.com/moeryomenko/k8labs/internal/experiment/evidencefile"
)

const image = "docker.io/library/nginx@sha256:09369da6b10306312cd908661320086bf87fbae1b6b0c49a1f50ba531fef2eab"

type arm struct {
	Name          string `json:"name"`
	Request       string `json:"cpu_request,omitempty"`
	Limit         string `json:"cpu_limit,omitempty"`
	MemoryRequest string `json:"memory_request,omitempty"`
	MemoryLimit   string `json:"memory_limit,omitempty"`
	Burners       int    `json:"burners,omitempty"`
	BurnerRequest string `json:"burner_cpu_request,omitempty"`
	BurnerLimit   string `json:"burner_cpu_limit,omitempty"`
}

func plan(topic string) (map[string]any, error) {
	var arms []arm

	rate, duration := 0, 0

	switch topic {
	case version71:
		rate, duration = 12000, 60
		arms = []arm{
			{Name: "no-limit", Request: fiftyMilliCPU},
			{Name: "light", Request: fiftyMilliCPU, Limit: "120m"},
			{Name: "moderate", Request: fiftyMilliCPU, Limit: tenthCPU},
			{Name: "heavy", Request: fiftyMilliCPU, Limit: "70m"},
		}
	case version72:
		rate, duration = 4000, 60
		arms = []arm{
			{Name: "besteffort"},
			{Name: "burstable", Request: halfCPU, MemoryRequest: memoryRequest128Mi, MemoryLimit: memory512Mi},
			{Name: "guaranteed", Request: "1000m", Limit: "1000m", MemoryRequest: memory512Mi, MemoryLimit: memory512Mi},
		}
	case version73:
		rate, duration = 3000, 45
		arms = []arm{
			{
				Name:          "unlimited",
				Request:       "250m",
				Limit:         halfCPU,
				MemoryRequest: memoryRequest128Mi,
				MemoryLimit:   "256Mi",
				Burners:       4,
				BurnerRequest: tenthCPU,
			},
			{
				Name:          "limited",
				Request:       "250m",
				Limit:         halfCPU,
				MemoryRequest: memoryRequest128Mi,
				MemoryLimit:   "256Mi",
				Burners:       4,
				BurnerRequest: tenthCPU,
				BurnerLimit:   "200m",
			},
		}
	default:
		return nil, errors.New("topic must be 7.1, 7.2 or 7.3")
	}

	return map[string]any{
		"topic":                   topic,
		"scope":                   "historical offline plan",
		"live_dispatch_available": false,
		"image":                   image,
		"historical_rate_rps":     rate,
		"historical_duration_sec": duration,
		"arms":                    arms,
	}, nil
}

type latency struct {
	P50  *float64 `json:"p50"`
	P90  *float64 `json:"p90"`
	P99  *float64 `json:"p99"`
	P999 *float64 `json:"p99.9"`
	Max  *float64 `json:"max"`
	Mean *float64 `json:"mean"`
}
type load struct {
	Achieved     *float64       `json:"achieved_rps"`
	RPS          *float64       `json:"requests_per_sec"`
	Latency      latency        `json:"latency_ms"`
	P50          *float64       `json:"latency_p50_ms"`
	P99          *float64       `json:"latency_p99_ms"`
	Dispatched   *int           `json:"dispatched"`
	Completed    *int           `json:"completed"`
	Errors       *int           `json:"errors"`
	StatusCounts map[string]int `json:"status_counts"`
}
type record struct {
	Config         string            `json:"config"`
	Class          string            `json:"class"`
	Scenario       string            `json:"scenario"`
	Status         string            `json:"status"`
	Error          string            `json:"error"`
	LoadError      string            `json:"load_error"`
	ReportedQoS    string            `json:"reported_qos"`
	DerivedQoS     string            `json:"derived_qos"`
	Delta          json.RawMessage   `json:"cgroup_delta"`
	Load           *load             `json:"load"`
	Contention     *load             `json:"under_contention"`
	Warmup         *load             `json:"warmup_reading_not_baseline"`
	Weight         *int              `json:"cpu_weight"`
	CPUMax         *cpuMax           `json:"cpu_max"`
	BurnerMax      *cpuMax           `json:"burner_cpu_max"`
	BurnerCPU      json.RawMessage   `json:"burner_cpu_seconds"`
	VictimCPU      *float64          `json:"victim_cpu_seconds"`
	BurnerTotal    *float64          `json:"burner_total_cpu_seconds"`
	BurnerThrottle *float64          `json:"burner_throttle_pct_mean"`
	Burners        *int              `json:"burners"`
	Rate           *float64          `json:"rate_rps"`
	Duration       *float64          `json:"duration_sec"`
	LoadRate       *float64          `json:"load_rate_rps"`
	LoadDuration   *float64          `json:"load_duration_sec"`
	RequestedCPU   *string           `json:"requested_cpu"`
	LimitCPU       *string           `json:"limit_cpu"`
	VictimRequests map[string]string `json:"victim_requests"`
	VictimLimits   map[string]string `json:"victim_limits"`
	BurnerLimits   map[string]string `json:"burner_limits"`
	Requests       map[string]string `json:"requests"`
	Limits         map[string]string `json:"limits"`
}
type cpuMax struct {
	Quota  *uint64 `json:"quota"`
	Period uint64  `json:"period"`
}
type document struct {
	Topic      string   `json:"topic"`
	Results    []record `json:"results"`
	Control    []record `json:"control_plane"`
	Contention struct {
		Status  string   `json:"status"`
		Records []record `json:"records"`
	} `json:"contention"`
	Scenarios []record `json:"scenarios"`
}

func validFloat(v *float64) bool {
	return v == nil || (!math.IsNaN(*v) && !math.IsInf(*v, 0) && *v >= 0)
}

func matched(a, b *float64) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}

	return *a > 0 && *a == *b
}

func validLoad(l *load) bool {
	if l == nil {
		return true
	}

	for _, v := range []*float64{l.Achieved, l.RPS, l.P50, l.P99, l.Latency.P50, l.Latency.P90, l.Latency.P99, l.Latency.P999, l.Latency.Max, l.Latency.Mean} {
		if !validFloat(v) {
			return false
		}
	}

	for _, v := range []*int{l.Dispatched, l.Completed, l.Errors} {
		if v != nil && *v < 0 {
			return false
		}
	}

	for _, v := range l.StatusCounts {
		if v < 0 {
			return false
		}
	}

	return true
}

func percent(base, next *float64) *float64 {
	if base == nil || next == nil || *base <= 0 || !validFloat(base) || !validFloat(next) {
		return nil
	}

	v := (*next - *base) / *base * 100
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil
	}

	return &v
}

func observationName(topic string, r *record) string {
	name := r.Config
	if topic == version72 {
		name = r.Class
	}

	if topic == version73 {
		name = r.Scenario
	}

	return name
}

func prepareObservationIdentity(topic string, controlLen int, seen map[string]bool, i int, r *record) (string, error) {
	name := observationName(topic, r)
	if name == "" {
		return "", errors.New("missing observation name")
	}

	if err := validateObservationIdentity(topic, controlLen, seen, i, r, name); err != nil {
		return "", err
	}

	return name, nil
}

func addObservationMessages(r *record, row map[string]any) error {
	if len(r.Error) > 4096 || len(r.LoadError) > 4096 {
		return errors.New("failure reason too long")
	}

	if r.Error != "" {
		row["error"] = r.Error
	}

	if r.LoadError != "" {
		row["load_error"] = r.LoadError
	}

	return nil
}

func applyObservationSection(topic string, i, controlLen int, contentionStatus string, r *record, row map[string]any) {
	if topic == version72 && i >= controlLen {
		row["status"] = contentionStatus
		row["section"] = "contention"

		return
	}

	if topic == version72 {
		row["section"] = "control"
		row["reported_qos"] = r.ReportedQoS
		row["derived_qos"] = r.DerivedQoS
	}
}

func addVictimCPU(r *record, row map[string]any) error {
	if !validFloat(r.VictimCPU) {
		return errors.New("invalid CPU usage")
	}

	if r.VictimCPU != nil {
		row["victim_cpu_seconds"] = *r.VictimCPU
	}

	return nil
}

func attachObservationLoad(
	topic, name string,
	r *record,
	row map[string]any,
	arms map[string]*load,
	conditions map[string]*record,
) error {
	l := r.Load
	if r.Contention != nil {
		l = r.Contention
	}

	if l == nil {
		return nil
	}

	if !validLoad(l) {
		return errors.New("invalid load observation")
	}

	row["load"] = l
	if topic == version73 && r.Status == "ok" {
		arms[name] = l
		conditions[name] = r
	}

	return nil
}

func buildObservationRow(
	topic string,
	controlLen int,
	contentionStatus string,
	i int,
	r *record,
	seen map[string]bool,
	arms map[string]*load,
	conditions map[string]*record,
) (map[string]any, error) {
	name, err := prepareObservationIdentity(topic, controlLen, seen, i, r)
	if err != nil {
		return nil, err
	}

	row := map[string]any{"name": name, "status": r.Status}
	if err := addObservationMessages(r, row); err != nil {
		return nil, err
	}

	applyObservationSection(topic, i, controlLen, contentionStatus, r, row)

	if err := addCPUControls(r, row); err != nil {
		return nil, err
	}

	if err := addVictimCPU(r, row); err != nil {
		return nil, err
	}

	if err := addBurnerCPU(topic, r, row); err != nil {
		return nil, err
	}

	if err := addResourceSettings(r, row); err != nil {
		return nil, err
	}

	if err := addLoadMeasurements(r, row); err != nil {
		return nil, err
	}

	if err := addCgroupDeltas(r, row); err != nil {
		return nil, err
	}

	if err := attachObservationLoad(topic, name, r, row, arms, conditions); err != nil {
		return nil, err
	}

	return row, nil
}

func topicRecords(d *document) []record {
	switch d.Topic {
	case version71:
		return d.Results
	case version72:
		return append(append([]record(nil), d.Control...), d.Contention.Records...)
	case version73:
		return d.Scenarios
	default:
		return nil
	}
}

func addLimitedComparison(result map[string]any, arms map[string]*load, conditions map[string]*record) {
	a, b := arms["unlimited"], arms["limited"]
	if a == nil || b == nil {
		return
	}

	if !matched(conditions["unlimited"].Rate, conditions["limited"].Rate) ||
		!matched(conditions["unlimited"].Duration, conditions["limited"].Duration) {
		return
	}

	result["limited_vs_unlimited"] = map[string]any{
		"p50_change_pct":        percent(a.Latency.P50, b.Latency.P50),
		"p99_change_pct":        percent(a.Latency.P99, b.Latency.P99),
		"p999_change_pct":       percent(a.Latency.P999, b.Latency.P999),
		"throughput_change_pct": percent(a.Achieved, b.Achieved),
	}
}

func replay(raw []byte) (map[string]any, error) {
	if err := evidencefile.ValidateJSON(raw, 8<<20); err != nil {
		return nil, err
	}

	var d document
	if err := json.Unmarshal(raw, &d); err != nil {
		return nil, err
	}

	if _, err := plan(d.Topic); err != nil {
		return nil, err
	}

	records := topicRecords(&d)
	if len(records) == 0 || len(records) > 64 {
		return nil, errors.New("missing or excessive observations")
	}

	seen := map[string]bool{}
	observed := []map[string]any{}
	arms := map[string]*load{}

	conditions := map[string]*record{}
	for i := range records {
		row, err := buildObservationRow(d.Topic, len(d.Control), d.Contention.Status, i, &records[i], seen, arms, conditions)
		if err != nil {
			return nil, err
		}

		observed = append(observed, row)
	}

	result := map[string]any{
		"topic":            d.Topic,
		"scope":            "historical input; provenance and continuity unverified",
		"campaign_verdict": false,
		"observations":     observed,
	}
	if d.Topic == version73 {
		addLimitedComparison(result, arms, conditions)
	}

	return result, nil
}

func validateObservationIdentity(
	topic string,
	controlCount int,
	seen map[string]bool,
	i int,
	r *record,
	name string,
) error {
	allowed := map[string][]string{
		version71: {"no-limit", "light", "moderate", "heavy"},
		version72: {"besteffort", "burstable", "guaranteed"},
		version73: {"unlimited", "limited"},
	}
	known := false

	for _, candidate := range allowed[topic] {
		if name == candidate {
			known = true
			break
		}
	}

	if !known {
		return errors.New("unknown observation name")
	}

	key := name

	if topic == version72 {
		if i < controlCount {
			key = "control/" + name
		} else {
			key = "contention/" + name
		}
	}

	if seen[key] {
		return errors.New("duplicate observation")
	}

	seen[key] = true

	if r.Status == "" && (topic != version72 || i < controlCount) {
		return errors.New("missing observation status")
	}

	return nil
}

func addBurnerCPU(topic string, r *record, row map[string]any) error {
	if len(r.BurnerCPU) > 0 && string(r.BurnerCPU) != "null" {
		if topic == version73 {
			var values []*float64
			if err := json.Unmarshal(r.BurnerCPU, &values); err != nil || len(values) > 128 {
				return errors.New("invalid burner CPU observations")
			}

			for _, v := range values {
				if !validFloat(v) {
					return errors.New("invalid burner CPU observation")
				}
			}

			row["burner_cpu_seconds"] = values
		} else {
			var value float64
			if err := json.Unmarshal(r.BurnerCPU, &value); err != nil || !validFloat(&value) {
				return errors.New("invalid burner CPU observation")
			}

			row["burner_cpu_seconds"] = value
		}
	}

	return nil
}

func addLoadMeasurements(r *record, row map[string]any) error {
	for name, value := range map[string]*float64{"burner_total_cpu_seconds": r.BurnerTotal, "burner_throttle_pct_mean": r.BurnerThrottle, "rate_rps": r.Rate, "duration_sec": r.Duration, "load_rate_rps": r.LoadRate, "load_duration_sec": r.LoadDuration} {
		if !validFloat(value) {
			return errors.New("invalid observation")
		}

		if value != nil {
			row[name] = *value
		}
	}

	if !validLoad(r.Warmup) {
		return errors.New("invalid warmup observation")
	}

	if r.Warmup != nil {
		row["warmup_reading_not_baseline"] = r.Warmup
	}

	if r.BurnerThrottle != nil && *r.BurnerThrottle > 100 {
		return errors.New("invalid throttle percentage")
	}

	return nil
}

func addBurnerCount(row map[string]any, burners *int) error {
	if burners == nil {
		return nil
	}

	if *burners < 0 || *burners > 128 {
		return errors.New("invalid burner count")
	}

	row["burners"] = *burners

	return nil
}

func addResourceSettings(r *record, row map[string]any) error {
	if r.Requests != nil {
		row["requests"] = r.Requests
	}

	if r.Limits != nil {
		row["limits"] = r.Limits
	}

	if r.VictimRequests != nil {
		row["victim_requests"] = r.VictimRequests
	}

	if r.VictimLimits != nil {
		row["victim_limits"] = r.VictimLimits
	}

	if r.BurnerLimits != nil {
		row["burner_limits"] = r.BurnerLimits
	}

	if r.RequestedCPU != nil {
		row["requested_cpu"] = *r.RequestedCPU
	}

	if r.LimitCPU != nil {
		row["limit_cpu"] = *r.LimitCPU
	}

	return addBurnerCount(row, r.Burners)
}

func addCgroupDeltas(r *record, row map[string]any) error {
	if len(r.Delta) > 0 {
		var delta map[string]*int64
		if err := json.Unmarshal(r.Delta, &delta); err != nil || delta == nil {
			return errors.New("invalid cgroup delta")
		}

		for _, n := range []string{"usage_usec", "nr_periods", "nr_throttled", "throttled_usec"} {
			v, ok := delta[n]
			if !ok || v == nil || *v < 0 {
				return errors.New("missing or negative cgroup delta")
			}
		}

		if *delta["nr_throttled"] > *delta["nr_periods"] {
			return errors.New("throttled periods exceed total")
		}

		row["cgroup_delta"] = delta
		if *delta["nr_periods"] > 0 {
			row["throttle_pct"] = float64(*delta["nr_throttled"]) * 100 / float64(*delta["nr_periods"])
		} else {
			row["throttle_pct"] = nil
		}
	}

	return nil
}

func addCPUControls(r *record, row map[string]any) error {
	if r.Weight != nil {
		if *r.Weight < 1 || *r.Weight > 10000 {
			return errors.New("invalid CPU weight")
		}

		row["cpu_weight"] = *r.Weight
	}

	for name, value := range map[string]*cpuMax{"cpu_max": r.CPUMax, "burner_cpu_max": r.BurnerMax} {
		if value != nil {
			if value.Period < 1000 || value.Period > 1000000 || (value.Quota != nil && *value.Quota < 1000) {
				return errors.New("invalid CPU quota")
			}

			row[name] = value
		}
	}

	return nil
}

func run(args []string, out io.Writer) error {
	f := flag.NewFlagSet("cpu-phase7-workloads", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	topic := f.String("topic", "", "")
	makePlan := f.Bool("plan", false, "")

	input := f.String("input", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || (*makePlan == (*input != "")) {
		return errors.New("use --plan --topic 7.1|7.2|7.3 or --input FILE; live dispatch is unqualified")
	}

	var (
		v   map[string]any
		err error
	)
	if *makePlan {
		v, err = plan(*topic)
	} else {
		if *topic != "" {
			return errors.New("topic is taken from input")
		}

		var raw []byte

		raw, err = evidencefile.ReadJSON(*input, 8<<20)
		if err == nil {
			v, err = replay(raw)
		}
	}

	if err != nil {
		return err
	}

	return json.NewEncoder(out).Encode(v)
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Println("Usage: cpu-phase7-workloads --plan --topic 7.1|7.2|7.3 OR --input historical.json")
			return
		}

		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
