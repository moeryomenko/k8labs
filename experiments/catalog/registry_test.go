package catalog

import (
	"testing"

	"github.com/moeryomenko/k8labs/experiment/dsl"
)

func TestRegistryCopiesAndRejectsDuplicate(t *testing.T) {
	r := NewRegistry()

	p := dsl.Protocol{
		ID:       "test/example",
		Revision: 1,
		Factors: []dsl.Factor{
			{Name: "scheduler", Values: []string{"one", "two"}},
			{Name: "policy", Values: []string{"unlimited", "limited"}},
		},
		Metric: dsl.Metric{Name: "latency", Unit: "ms", Source: "probe"},
	}
	if err := r.Register(p); err != nil {
		t.Fatal(err)
	}

	p.Factors[0].Values[0] = "changed"

	got, ok := r.Get("test/example")
	if !ok || got.Factors[0].Values[0] != "one" {
		t.Fatal("registry aliases caller data")
	}

	if err := r.Register(p); err == nil {
		t.Fatal("duplicate accepted")
	}
}

func TestRejectInvalidProtocolMetadata(t *testing.T) {
	r := NewRegistry()
	p := QuotaHTTP()
	p.ID = "test/invalid"

	p.Metric.Unit = "fortnights"
	if r.Register(p) == nil {
		t.Fatal("invalid unit accepted")
	}

	p = QuotaHTTP()
	p.ID = "test/orphan"
	p.Observers = []dsl.Observer{{Name: podWatchLabel, Required: true}}

	p.RequiredEvidence = []dsl.EvidenceRequirement{{Name: "metric", Observer: "missing"}}
	if r.Register(p) == nil {
		t.Fatal("unknown observer accepted")
	}
}
