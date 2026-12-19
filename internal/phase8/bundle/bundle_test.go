package bundle

import (
	"encoding/json"
	"strings"
	"testing"
)

const body = `{
 "model_id":"mixed-http-v1", "created_at":"2026-10-27T18:00:00Z",
 "provenance":{"generator":"phase8","campaign_id":"campaign-1","protocol_version":"phase8/v1","trials_total":1,"trials_usable":1},
 "workload":{"profile":"mixed-http","contract_version":"db-cache-mixed/v1","containers":[{"name":"app","role":"app"}]},
 "telemetry":{"contract_version":"cpu-limit-telemetry/v1","required_signals":["request.p99_latency_ms"]},
 "factors":{"cpu_limit_millicores":{"min":100,"max":400},"replicas":{"min":1,"max":2},"request_rate_per_second":{"min":10,"max":50},"mix":["balanced"],"contention":["none"],"cpu_request_millicores":{"min":50,"max":200},"node_capacity_millicores":{"min":4000,"max":4000}},
 "slo":{"max_p99_latency_ms":100,"min_throughput_rps":45,"max_error_ratio":0,"min_availability_ratio":0.99},
 "policy_defaults":{"confidence_level":0.95,"latency_margin_ratio":0.1,"headroom_ratio":0.1,"min_replicas":1,"max_replicas":3},
 "response":[{"conditions":{"mix":"balanced","postgres_capacity":"medium","redis_capacity":"medium","node_capacity_millicores":4000},"cpu_limit_millicores":200,"cpu_request_millicores":100,"replicas":1,"request_rate_per_second":50.0,"contention":"none","p50_latency_ms":20.0,"p99_latency_ms":80.0,"p99_upper_ms":90.0,"throughput_rps":50.0,"error_ratio":0.0,"availability_ratio":1.0,"cpu_usage_millicores":180.0,"throttle_ratio":0.01,"throttled_ms_per_second":2.0,"samples":3,"valid":true,"dependency_bound":"no"}],
 "exclusions":[{"reason":"dependency bound","trials":1}]
}`

func TestBuildValidateAndTamper(t *testing.T) {
	raw, err := Build([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(
		string(raw),
		`"model_hash":"sha256:0cadc60f9f80e6053717ffe5b12e17373ce0e52ef17db2de7edd330314bf951f"`,
	) {
		t.Fatal("legacy canonical hash differs")
	}

	if err := Validate(raw); err != nil {
		t.Fatal(err)
	}

	if err := Validate([]byte(strings.Replace(string(raw), "mixed-http-v1", "other", 1))); err == nil {
		t.Fatal("tampering accepted")
	}

	doc, err := Decode(raw)
	if err != nil {
		t.Fatal(err)
	}

	doc["response"].([]any)[0].(map[string]any)["samples"] = json.Number("0")

	doc["model_hash"], err = modelHash(doc)
	if err != nil {
		t.Fatal(err)
	}

	bad, err := CanonicalJSON(doc)
	if err != nil {
		t.Fatal(err)
	}

	if err := Validate(bad); err == nil || !strings.Contains(err.Error(), "samples") {
		t.Fatalf("invalid samples: %v", err)
	}

	doc["unexpected"] = true
	doc["model_hash"], _ = modelHash(doc)

	bad, _ = CanonicalJSON(doc)
	if err := Validate(bad); err == nil {
		t.Fatal("unknown field accepted")
	}
}

func TestCanonicalLegacyEncodingAndInvalidJSON(t *testing.T) {
	doc, err := Decode([]byte(`{"z":"é😃","a":[1.00,1e-7,1e6,-0.0]}`))
	if err != nil {
		t.Fatal(err)
	}

	got, err := CanonicalJSON(doc)
	if err != nil {
		t.Fatal(err)
	}

	want := `{"a":[1.0,1e-07,1000000.0,-0.0],"z":"\u00e9\ud83d\ude03"}`
	if string(got) != want {
		t.Fatalf("got %s want %s", got, want)
	}

	for _, raw := range []string{`{"x":1,"x":2}`, `{} {}`, `[]`, `{"x":1e999}`, `{"x":"\ud800"}`, `{"x":"\udc00"}`} {
		doc, err := Decode([]byte(raw))
		if err == nil {
			if _, err = CanonicalJSON(doc); err == nil {
				t.Fatalf("accepted %s", raw)
			}
		}
	}
}

func TestBundleRejectsInvalidMetadataAndMeasurements(t *testing.T) {
	raw, err := Build([]byte(body))
	if err != nil {
		t.Fatal(err)
	}

	cases := map[string]func(map[string]any){
		"missing workload":        func(m map[string]any) { delete(m, "workload") },
		"inconsistent provenance": func(m map[string]any) { m["provenance"].(map[string]any)["trials_usable"] = json.Number("2") },
		"invalid ratio":           func(m map[string]any) { m["slo"].(map[string]any)["max_error_ratio"] = json.Number("1.5") },
		"reversed bounds": func(m map[string]any) {
			m["factors"].(map[string]any)["replicas"].(map[string]any)["min"] = json.Number("3")
		},
		"duplicate container": func(m map[string]any) {
			w := m["workload"].(map[string]any)
			w["containers"] = append(w["containers"].([]any), w["containers"].([]any)[0])
		},
		"invalid dependency": func(m map[string]any) { m["response"].([]any)[0].(map[string]any)["dependency_bound"] = "unsupported" },
		"invalid samples":    func(m map[string]any) { m["response"].([]any)[0].(map[string]any)["samples"] = json.Number("0") },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			doc, err := Decode(raw)
			if err != nil {
				t.Fatal(err)
			}

			change(doc)

			doc["model_hash"], err = modelHash(doc)
			if err != nil {
				t.Fatal(err)
			}

			data, err := CanonicalJSON(doc)
			if err != nil {
				t.Fatal(err)
			}

			if err := Validate(data); err == nil {
				t.Fatal("invalid bundle accepted")
			}
		})
	}
}
