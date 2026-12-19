package catalog

import (
	"encoding/json"
	"fmt"
	"sort"

	"github.com/moeryomenko/k8labs/experiment/dsl"
)

// Registry owns explicitly registered protocol definitions.
type Registry struct{ protocols map[string]dsl.Protocol }

func NewRegistry() *Registry { return &Registry{protocols: make(map[string]dsl.Protocol)} }
func (r *Registry) Register(p dsl.Protocol) error {
	if p.Kind == "" {
		p.Kind = modeFactorial
	}

	switch p.Kind {
	case modeFactorial, modeClassic, placementLabel, "topology", "modes", "delta", "steal", qosLabel, "cpu", "phase8":
	default:
		return fmt.Errorf("unsupported protocol kind")
	}

	if p.ID == "" || p.Revision <= 0 || len(p.Factors) == 0 {
		return fmt.Errorf("invalid protocol identity or factors")
	}

	if err := checkProtocolIdentity(r, &p); err != nil {
		return err
	}

	return registerValidatedProtocol(r, p)
}

func registerValidatedProtocol(r *Registry, p dsl.Protocol) error {
	if p.Metric.Name == "" || p.Metric.Unit == "" || p.Metric.Source == "" {
		return fmt.Errorf("missing metric or unit")
	}

	if err := validateMetadata(p); err != nil {
		return err
	}

	cloned, err := clone(p)
	if err != nil {
		return err
	}

	r.protocols[p.ID] = cloned

	return nil
}

func checkProtocolIdentity(r *Registry, p *dsl.Protocol) error {
	if _, ok := r.protocols[p.ID]; ok {
		return fmt.Errorf("duplicate protocol %q", p.ID)
	}

	seen := map[string]bool{}
	for _, f := range p.Factors {
		if f.Name == "" || seen[f.Name] || len(f.Values) == 0 {
			return fmt.Errorf("invalid factor %q", f.Name)
		}

		seen[f.Name] = true

		values := map[string]bool{}
		for _, v := range f.Values {
			if v == "" || values[v] {
				return fmt.Errorf("invalid factor value %q", v)
			}

			values[v] = true
		}
	}

	return nil
}

func clone(p dsl.Protocol) (dsl.Protocol, error) {
	b, e := json.Marshal(p)
	if e != nil {
		return dsl.Protocol{}, e
	}

	var out dsl.Protocol

	e = json.Unmarshal(b, &out)

	return out, e
}

func (r *Registry) Get(id string) (dsl.Protocol, bool) {
	p, ok := r.protocols[id]
	if !ok {
		return dsl.Protocol{}, false
	}

	c, e := clone(p)
	if e != nil {
		return dsl.Protocol{}, false
	}

	return c, true
}

func (r *Registry) IDs() []string {
	ids := make([]string, 0, len(r.protocols))
	for id := range r.protocols {
		ids = append(ids, id)
	}

	sort.Strings(ids)

	return ids
}

func QuotaHTTP() dsl.Protocol {
	return dsl.Protocol{
		ID:       "linux-sched/quota-v3/http",
		Revision: 3,
		Kind:     modeFactorial,
		Factors: []dsl.Factor{
			{Name: "scheduler", Values: []string{modeEevdf, "scx_bpfland", "scx_lavd", "scx_mavd", "scx_mlfq", "scx_nitosis"}},
			{Name: "policy", Values: []string{"unlimited", "limited"}},
		},
		Claims: []string{"lab", "worker-scheduler", "worker-cgroups"},
		Metric: dsl.Metric{Name: httpP99Field, Unit: "ms", Source: wrk2Label, Direction: lowerLabel},
	}
}

// Builtins returns a registry populated with the available factorial protocols.
func Builtins() *Registry {
	registry := NewRegistry()

	variants := []struct {
		name   string
		metric dsl.Metric
	}{
		{"http", dsl.Metric{Name: httpP99Field, Unit: "ms", Source: wrk2Label, Direction: lowerLabel}},
		{"mixed-http-ffmpeg", dsl.Metric{Name: httpP99Field, Unit: "ms", Source: wrk2Label, Direction: lowerLabel}},
		{"ffmpeg", dsl.Metric{Name: "frames_per_second", Unit: "frames/s", Source: "ffmpeg", Direction: higherLabel}},
		{
			"postgres",
			dsl.Metric{Name: "transactions_per_second", Unit: "transactions/s", Source: "postgres", Direction: higherLabel},
		},
		{
			"stress-ng",
			dsl.Metric{Name: "bogo_ops_per_second", Unit: "bogo-ops/s", Source: "stress-ng", Direction: higherLabel},
		},
	}
	for _, v := range variants {
		p := QuotaHTTP()
		p.ID = "linux-sched/quota-v3/" + v.name
		p.Metric = v.metric
		enrich(&p)

		if err := registry.Register(p); err != nil {
			panic(err)
		}
	}

	for _, v := range variants {
		p := QuotaHTTP()
		p.ID = "linux-sched/classic/" + v.name
		p.Revision = 1
		p.Kind = modeClassic
		p.Factors = p.Factors[:1]
		p.Factors[0].Values = []string{modeEevdf, "scx_bpfland", "scx_lavd"}
		p.Metric = v.metric
		enrich(&p)

		if err := registry.Register(p); err != nil {
			panic(err)
		}
	}

	placement := Definitions()[0]

	protocols := []dsl.Protocol{
		{
			ID:        placement.ID,
			Revision:  placement.Revision,
			Kind:      placementLabel,
			Placement: &placement,
			Factors:   []dsl.Factor{{Name: "profile", Values: placement.Profiles}},
			Claims:    placement.Claims,
			Metric:    placement.Metrics[0],
		},
		{
			ID:       "kube-sched/topology",
			Revision: 1,
			Kind:     "topology",
			Factors:  []dsl.Factor{{Name: "profile", Values: []string{"topology-spread"}}},
			Metric:   dsl.Metric{Name: "skew", Unit: fieldCount, Source: podWatchLabel},
		},
		{
			ID:       "sched-core-modes/matrix",
			Revision: 1,
			Kind:     "modes",
			Factors:  []dsl.Factor{{Name: "mode", Values: []string{"up", "smp", "concur", "max", "tasks"}}},
			Metric:   dsl.Metric{Name: cpuUsageField, Unit: secondsLabel, Source: cgroupLabel},
		},
		{
			ID:       "sched-core-modes/kubernetes-qos",
			Revision: 1,
			Kind:     qosLabel,
			Factors:  []dsl.Factor{{Name: qosLabel, Values: []string{"guaranteed", "burstable", "besteffort", "quota"}}},
			Metric:   dsl.Metric{Name: "cpu_weight", Unit: fieldCount, Source: cgroupLabel},
		},
		{
			ID:       "sched-core-delta/kernel",
			Revision: 1,
			Kind:     "delta",
			Factors:  []dsl.Factor{{Name: "arm", Values: []string{"stock", "custom"}}},
			Metric:   dsl.Metric{Name: cpuUsageField, Unit: secondsLabel, Source: cgroupLabel},
		},
		{
			ID:       "sched-core-delta/steal",
			Revision: 1,
			Kind:     "steal",
			Factors:  []dsl.Factor{{Name: "arm", Values: []string{"custom-nogov", "custom-gov"}}},
			Metric:   dsl.Metric{Name: cpuUsageField, Unit: secondsLabel, Source: cgroupLabel},
		},
		{
			ID:       "cpu-limits/design",
			Revision: 1,
			Kind:     "cpu",
			Factors:  []dsl.Factor{{Name: "condition", Values: []string{"solo", "contention"}}},
			Metric:   dsl.Metric{Name: "throughput", Unit: operationsPerSecond, Source: "workload"},
		},
		{
			ID:       "cpu-limits/phase8",
			Revision: 1,
			Kind:     "phase8",
			Factors:  []dsl.Factor{{Name: "input", Values: []string{"user-supplied"}}},
			Metric:   dsl.Metric{Name: "throughput", Unit: operationsPerSecond, Source: "workload"},
		},
	}
	for i := range protocols {
		enrich(&protocols[i])

		if err := registry.Register(protocols[i]); err != nil {
			panic(err)
		}
	}

	return registry
}

func enrich(p *dsl.Protocol) {
	p.Prerequisites = []string{"exclusive lease", "verified binding"}

	p.Replacement = dsl.ReplacementRule{Allowed: false, Unit: "whole-block"}
	switch p.Kind {
	case modeClassic, modeFactorial:
		p.WorkloadKind = "linux-scheduler-workload"

		p.FrozenInputs = []dsl.FrozenInput{
			{Name: "sample_count", Unit: fieldCount, Required: true},
			{Name: "measurement_duration", Unit: "ms", Required: true},
		}
		if p.Kind == modeFactorial {
			p.FrozenInputs = append(p.FrozenInputs, dsl.FrozenInput{Name: "cpu_quota", Unit: "millicores", Required: true})
		}

		p.Windows = []dsl.Window{{Name: "measurement", FrozenInput: "measurement_duration"}}
		p.Observers = []dsl.Observer{
			{Name: p.Metric.Source, Required: true},
			{Name: "runqlat", Required: true},
			{Name: "runqlen", Required: true},
			{Name: "sched-trace", Required: true},
			{Name: "perf-sched", Required: true},
		}
		p.RequiredEvidence = []dsl.EvidenceRequirement{{Name: p.Metric.Name, Observer: p.Metric.Source}}
		p.Outcomes = []dsl.Metric{p.Metric}
		p.Estimators = []dsl.Estimator{{Name: "paired-geometric-ratio", Outcome: p.Metric.Name, Unit: "ratio"}}
	case placementLabel:
		p.WorkloadKind = "capacity-burst"
		p.Windows = []dsl.Window{{Name: "stability", DurationMS: 10000}, {Name: "timeout", DurationMS: 120000}}
		p.Observers = []dsl.Observer{{Name: podWatchLabel, Required: true}}
		p.RequiredEvidence = []dsl.EvidenceRequirement{{Name: placementLabel, Observer: podWatchLabel}}
		p.Outcomes = append([]dsl.Metric(nil), p.Placement.Metrics...)
	}
}

func validateMetadata(p dsl.Protocol) error {
	units := map[string]bool{
		fieldCount:          true,
		"ms":                true,
		secondsLabel:        true,
		"millicores":        true,
		"frames/s":          true,
		"transactions/s":    true,
		"bogo-ops/s":        true,
		operationsPerSecond: true,
		"bool":              true,
		"ratio":             true,
		"ns":                true,
		"us":                true,
		"bytes":             true,
		"percent":           true,
		"MiB":               true,
	}

	inputs, err := validateMetricAndInputs(p, units)
	if err != nil {
		return err
	}

	if err := validateWindows(p, inputs); err != nil {
		return err
	}

	if err := validateObservers(p); err != nil {
		return err
	}

	if err := validateOutcomes(p, units); err != nil {
		return err
	}

	if p.Replacement.Allowed && p.Replacement.Unit != "whole-block" {
		return fmt.Errorf("invalid replacement unit")
	}

	return nil
}

func validateMetricAndInputs(p dsl.Protocol, units map[string]bool) (map[string]bool, error) {
	if p.Metric.Direction != "" && p.Metric.Direction != lowerLabel && p.Metric.Direction != higherLabel {
		return nil, fmt.Errorf("invalid metric direction")
	}

	if !units[p.Metric.Unit] {
		return nil, fmt.Errorf("invalid metric unit %q", p.Metric.Unit)
	}

	inputs := map[string]bool{}
	for _, v := range p.FrozenInputs {
		if v.Name == "" || inputs[v.Name] || !units[v.Unit] {
			return nil, fmt.Errorf("invalid frozen input")
		}

		inputs[v.Name] = true
	}

	return inputs, nil
}

func validateWindows(p dsl.Protocol, inputs map[string]bool) error {
	windows := map[string]bool{}
	for _, w := range p.Windows {
		if w.Name == "" || windows[w.Name] || w.DurationMS < 0 || (w.DurationMS == 0) == (w.FrozenInput == "") ||
			w.FrozenInput != "" && !inputs[w.FrozenInput] {
			return fmt.Errorf("invalid window")
		}

		windows[w.Name] = true
	}

	return nil
}

func validateObservers(p dsl.Protocol) error {
	observers := map[string]bool{}
	for _, o := range p.Observers {
		if o.Name == "" || observers[o.Name] {
			return fmt.Errorf("invalid observer")
		}

		observers[o.Name] = true
	}

	evidence := map[string]bool{}
	for _, e := range p.RequiredEvidence {
		if e.Name == "" || evidence[e.Name] || !observers[e.Observer] {
			return fmt.Errorf("invalid evidence")
		}

		evidence[e.Name] = true
	}

	return nil
}

func validateOutcomes(p dsl.Protocol, units map[string]bool) error {
	outcomes := map[string]bool{}
	for _, o := range p.Outcomes {
		if o.Name == "" || o.Source == "" || outcomes[o.Name] || !units[o.Unit] {
			return fmt.Errorf("invalid outcome")
		}

		outcomes[o.Name] = true
	}

	for _, e := range p.Estimators {
		if e.Name == "" || !outcomes[e.Outcome] || !units[e.Unit] {
			return fmt.Errorf("invalid estimator")
		}
	}

	return nil
}
