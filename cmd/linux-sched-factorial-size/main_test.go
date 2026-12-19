package main

import (
	"fmt"
	"strings"
	"testing"
)

const pilot = "block_id,scheduler,workload,metric,value,direction,policy\nb1,eevdf,http,throughput_rps,100,higher-is-better,limited\nb2,eevdf,http,throughput_rps,101,higher-is-better,limited\nb3,eevdf,http,throughput_rps,99,higher-is-better,limited\nb1,scx_bpfland,http,throughput_rps,103,higher-is-better,limited\nb2,scx_bpfland,http,throughput_rps,104,higher-is-better,limited\nb3,scx_bpfland,http,throughput_rps,102,higher-is-better,limited\n"

func TestHistoricalPilot(t *testing.T) {
	r, err := build([]byte(pilot))
	if err != nil {
		t.Fatal(err)
	}

	s := r["scenarios"].([]scenario)[0]
	if s.Raw != 3 || s.Floored != 12 || s.Count != 12 || s.Upper != 12 || len(s.Contrasts) != 1 ||
		s.Contrasts[0].SD != .000291 ||
		s.Contrasts[0].Upper != .001465 ||
		s.Contrasts[0].Kind != "performance" {
		t.Fatal(s)
	}
}

func TestInteractionsAndThrottle(t *testing.T) {
	var b strings.Builder
	b.WriteString("block_id,scheduler,workload,metric,value,direction,policy\n")

	for i := 1; i <= 3; i++ {
		for _, arm := range []string{"eevdf", "scx_lavd"} {
			for _, policy := range []string{modeLimited, unlimitedLabel} {
				fmt.Fprintf(&b, "b%d,%s,http,throughput,100,higher-is-better,%s\n", i, arm, policy)
			}

			fmt.Fprintf(&b, "b%d,%s,http,throttled_period_ratio,0.2,lower-is-better,limited\n", i, arm)
		}
	}

	r, err := build([]byte(b.String()))
	if err != nil {
		t.Fatal(err)
	}

	got := r["scenarios"].([]scenario)
	if len(got) != 2 || got[0].Contrasts[0].Kind != "throttling" || got[1].Contrasts[0].Kind != "performance_interaction" {
		t.Fatalf("%+v", got)
	}
}

func TestInvalid(t *testing.T) {
	for _, s := range []string{pilot + "b1,eevdf,http,throughput_rps,100,higher-is-better,limited\n", strings.Replace(pilot, "b1,eevdf,http,throughput_rps,100,higher-is-better,limited\n", "", 1), strings.Replace(pilot, ",100,", ",NaN,", 1)} {
		if _, err := build([]byte(s)); err == nil {
			t.Fatal("accepted invalid data")
		}
	}
}

func TestOptionalPolicy(t *testing.T) {
	input := strings.ReplaceAll(pilot, ",policy\n", "\n")
	input = strings.ReplaceAll(input, ",limited\n", "\n")

	r, err := build([]byte(input))
	if err != nil {
		t.Fatal(err)
	}

	s := r["scenarios"].([]scenario)[0]
	if string(s.Contrasts[0].Policy) != "null" {
		t.Fatal(s)
	}
}
