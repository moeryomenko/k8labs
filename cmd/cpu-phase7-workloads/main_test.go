package main

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestHistoricalPlans(t *testing.T) {
	for _, tc := range []struct {
		topic       string
		rate, count int
	}{{version71, 12000, 4}, {version72, 4000, 3}, {version73, 3000, 2}} {
		p, e := plan(tc.topic)
		if e != nil || p["historical_rate_rps"] != tc.rate || len(p["arms"].([]arm)) != tc.count ||
			p["live_dispatch_available"] != false {
			t.Fatalf("%v %v", p, e)
		}
	}

	if _, e := plan("7.4"); e == nil {
		t.Fatal("unknown topic accepted")
	}
}

func TestReplayRatiosAndUnavailable(t *testing.T) {
	raw := []byte(
		`{"topic":"7.3","scenarios":[{"scenario":"unlimited","status":"ok","load":{"achieved_rps":100,"latency_ms":{"p50":2,"p99":10,"p99.9":20}}},{"scenario":"limited","status":"ok","load":{"achieved_rps":120,"latency_ms":{"p50":4,"p99":5,"p99.9":20}}}]}`,
	)

	v, e := replay(raw)
	if e != nil {
		t.Fatal(e)
	}

	c := v["limited_vs_unlimited"].(map[string]any)
	if *c["p50_change_pct"].(*float64) != 100 || *c["p99_change_pct"].(*float64) != -50 ||
		*c["throughput_change_pct"].(*float64) != 20 {
		t.Fatal(c)
	}

	raw = []byte(
		`{"topic":"7.1","results":[{"config":"no-limit","status":"ok","cgroup_delta":{"usage_usec":10,"nr_periods":0,"nr_throttled":0,"throttled_usec":0}}]}`,
	)

	v, e = replay(raw)
	if e != nil {
		t.Fatal(e)
	}

	rows := v["observations"].([]map[string]any)
	if rows[0]["throttle_pct"] != nil {
		t.Fatal(rows)
	}
}

func TestReplayRejectsInvalid(t *testing.T) {
	for _, raw := range []string{`{"topic":"7.1","results":[{"config":"no-limit","status":"ok","cgroup_delta":{"usage_usec":10,"nr_periods":2,"nr_throttled":3,"throttled_usec":0}}]}`, `{"topic":"7.3","scenarios":[{"scenario":"bad","status":"ok"}]}`, `{"topic":"7.3","scenarios":[{"scenario":"limited","status":"ok"},{"scenario":"limited","status":"ok"}]}`, `{"topic":"7.1","topic":"7.2"}`} {
		if _, err := replay([]byte(raw)); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}

	if err := run(nil, &bytes.Buffer{}); err == nil {
		t.Fatal("live operation accepted")
	}

	var out bytes.Buffer
	if err := run([]string{"--plan", "--topic", version72}, &out); err != nil || !json.Valid(out.Bytes()) {
		t.Fatal(err)
	}
}

func TestQoSReplayAndMismatchedConditions(t *testing.T) {
	raw := []byte(
		`{"topic":"7.2","control_plane":[{"class":"burstable","status":"ok","reported_qos":"Burstable","derived_qos":"Burstable","requests":{"cpu":"500m","memory":"128Mi"},"limits":{"memory":"512Mi"},"cpu_weight":20,"cpu_max":{"quota":null,"period":100000}}],"contention":{"status":"ok","records":[{"class":"burstable","burner_cpu_seconds":2.5,"burner_cpu_max":{"quota":null,"period":100000},"warmup_reading_not_baseline":{"achieved_rps":100,"latency_ms":{"p99":2}},"under_contention":{"achieved_rps":80,"latency_ms":{"p99":4}}}]}}`,
	)

	v, err := replay(raw)
	if err != nil {
		t.Fatal(err)
	}

	rows := v["observations"].([]map[string]any)
	if len(rows) != 2 || rows[0]["cpu_weight"] != 20 || rows[1]["burner_cpu_seconds"] != 2.5 ||
		rows[1]["warmup_reading_not_baseline"] == nil {
		t.Fatal(rows)
	}

	bad := []byte(
		`{"topic":"7.1","results":[{"config":"light","status":"ok","cgroup_delta":{"usage_usec":null,"nr_periods":1,"nr_throttled":1,"throttled_usec":0}}]}`,
	)
	if _, err = replay(bad); err == nil {
		t.Fatal("null delta accepted")
	}

	if _, err = replay([]byte(`{"topic":"7.1","results":[{"config":"light","status":"ok","cgroup_delta":null}]}`)); err == nil {
		t.Fatal("null delta object accepted")
	}

	input := []byte(
		`{"topic":"7.3","scenarios":[{"scenario":"unlimited","status":"ok","rate_rps":100,"duration_sec":5,"burner_cpu_seconds":[1,null,2],"load":{"achieved_rps":100,"latency_ms":{"p50":2}}},{"scenario":"limited","status":"ok","rate_rps":200,"duration_sec":5,"error":"partial result","load":{"achieved_rps":200,"latency_ms":{"p50":4}}}]}`,
	)

	v, err = replay(input)
	if err != nil {
		t.Fatal(err)
	}

	if _, ok := v["limited_vs_unlimited"]; ok {
		t.Fatal("compared mismatched rates")
	}

	rows = v["observations"].([]map[string]any)
	if rows[1]["error"] != "partial result" || rows[0]["burner_cpu_seconds"] == nil {
		t.Fatal(rows)
	}
}
