package cpuincidents

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPlansPreserveScenarios(t *testing.T) {
	p, err := BuildPlan([]string{spikeLabel, rampLabel, evictionLabel, commandDrain}, true)
	if err != nil {
		t.Fatal(err)
	}

	if len(p.Scenarios) != 4 || p.Scenarios[0].Windows[1].Rate != 3000 || len(p.Scenarios[1].Windows) != 7 ||
		p.Scenarios[1].HPA.TargetPercent != 60 ||
		*p.Scenarios[3].PDBMinimum != 2 {
		t.Fatalf("%+v", p)
	}

	if _, err = BuildPlan([]string{commandDrain, commandDrain}, false); err == nil {
		t.Fatal("accepted duplicate")
	}

	if _, err = BuildPlan([]string{"unknown"}, false); err == nil {
		t.Fatal("accepted unknown")
	}
}

func TestSyntheticSimulationAndPDB(t *testing.T) {
	a := Assumptions{
		UnlimitedCapacityRPS: 4000,
		LimitedCapacityRPS:   1200,
		ReplicaCapacityRPS:   400,
		RecoverySeconds:      10,
		HPAReplicas:          []int{1, 1, 1, 2, 2, 3, 3},
	}
	p, _ := BuildPlan([]string{spikeLabel, rampLabel, evictionLabel, commandDrain}, false)

	result, err := Simulate(p, a)
	if err != nil || !result.Synthetic {
		t.Fatal(result, err)
	}

	spike := result.Scenarios[0].Arms[1].Windows[1]
	if spike.ServedRequests != 18000 || spike.UnservedRequests != 27000 {
		t.Fatalf("%+v", spike)
	}

	drain := result.Scenarios[3].Arms[0].Windows[1]
	if drain.ServedRequests != 15000 {
		t.Fatalf("drain: %+v", drain)
	}

	p, _ = BuildPlan([]string{commandDrain}, true)

	withPDB, err := Simulate(p, a)
	if err != nil {
		t.Fatal(err)
	}

	if withPDB.Scenarios[0].Arms[0].Windows[1].ServedRequests != 23000 {
		t.Fatalf("%+v", withPDB)
	}

	p, _ = BuildPlan([]string{rampLabel}, false)

	a.HPAReplicas = nil
	if _, err = Simulate(p, a); err == nil {
		t.Fatal("accepted missing HPA assumptions")
	}

	p.Scenarios[0].Windows[0].Rate = 1
	if _, err = Simulate(p, a); err == nil {
		t.Fatal("accepted changed plan")
	}
}

func TestReplayPreservesMissingAndRejectsContradictions(t *testing.T) {
	load := map[string]any{
		fieldOfferedRps: 1000,
		"achieved_rps":  900,
		"p99_ms":        10,
		"dispatched":    100,
		"completed":     95,
		"errors":        5,
	}
	windows := []any{
		map[string]any{fieldPhase: baselineLabel, loadLabel: load, valueReadyEndpoints: 3},
		map[string]any{fieldPhase: valueOutage, loadLabel: load, valueReadyEndpoints: 2},
		map[string]any{fieldPhase: "recovery", loadLabel: load, valueReadyEndpoints: 3},
	}
	scenario := map[string]any{
		"scenario":             evictionLabel,
		commandStatus:          "ok",
		"recovered_to_3_ready": true,
		"windows":              windows,
	}

	data, err := json.Marshal(
		map[string]any{valueTest: valueIncidents, valueTopic: version77, valueScenarios: []any{scenario}},
	)
	if err != nil {
		t.Fatal(err)
	}

	r, err := Replay(data)
	if err != nil || !r.Scenarios[0].Complete || *r.Scenarios[0].Arms[0].Windows[0].ErrorRate != .05 {
		t.Fatalf("%+v %v", r, err)
	}

	windows[1] = map[string]any{fieldPhase: valueOutage, loadLabel: nil, "error": "lost observer"}
	data, _ = json.Marshal(
		map[string]any{valueTest: valueIncidents, valueTopic: version77, valueScenarios: []any{scenario}},
	)

	r, err = Replay(data)
	if err != nil || r.Scenarios[0].Complete || r.Scenarios[0].Arms[0].Windows[1].MissingReason != "lost observer" {
		t.Fatalf("%+v %v", r, err)
	}

	if _, err = Replay([]byte(`{"test":"incidents","test":"incidents","topic":"7.7","scenarios":[]}`)); err == nil {
		t.Fatal("accepted duplicate key")
	}

	if _, err = Replay([]byte(strings.Replace(string(data), `"dispatched":100`, `"dispatched":1`, 1))); err == nil {
		t.Fatal("accepted impossible request counts")
	}

	windows[1] = map[string]any{fieldPhase: valueOutage, loadLabel: load, valueReadyEndpoints: 2}
	load["completed"] = 90
	data, _ = json.Marshal(
		map[string]any{valueTest: valueIncidents, valueTopic: version77, valueScenarios: []any{scenario}},
	)

	r, err = Replay(data)
	if err != nil || r.Scenarios[0].Complete {
		t.Fatalf("accepted unaccounted requests: %+v %v", r, err)
	}

	load["completed"] = 0
	load["dispatched"] = 0
	load["errors"] = 0
	data, _ = json.Marshal(
		map[string]any{valueTest: valueIncidents, valueTopic: version77, valueScenarios: []any{scenario}},
	)

	r, err = Replay(data)
	if err != nil || r.Scenarios[0].Complete {
		t.Fatalf("accepted zero dispatched: %+v %v", r, err)
	}

	load["dispatched"] = 100
	load["completed"] = 101
	delete(load, "p99_ms")

	data, _ = json.Marshal(
		map[string]any{valueTest: valueIncidents, valueTopic: version77, valueScenarios: []any{scenario}},
	)
	if _, err = Replay(data); err == nil {
		t.Fatal("ignored impossible counts when latency missing")
	}
}

func TestRampReplayFindsKneeAndPreservesHPASkip(t *testing.T) {
	rates := []int{300, 600, 900, 1200, 1600, 2200, 3000}

	steps := make([]any, 0, len(rates))
	for i, rate := range rates {
		achieved := float64(rate)
		if i >= 3 {
			achieved = float64(rate) * .8
		}

		steps = append(
			steps,
			map[string]any{
				fieldOfferedRps: rate,
				"duration_s":    6,
				loadLabel: map[string]any{
					fieldOfferedRps: rate,
					"achieved_rps":  achieved,
					"p99_ms":        10,
					"dispatched":    100,
					"completed":     100,
					"errors":        0,
				},
			},
		)
	}

	scenario := map[string]any{
		"scenario":    rampLabel,
		commandStatus: "ok",
		"arms": []any{
			map[string]any{"arm": modeLimited, commandStatus: "ok", "steps": steps},
			map[string]any{"arm": modeUnlimited, commandStatus: "ok", "steps": steps},
		},
		hpaLabel: map[string]any{commandStatus: valueSkipped, "reason": "metrics unavailable"},
	}

	data, err := json.Marshal(
		map[string]any{valueTest: valueIncidents, valueTopic: version77, valueScenarios: []any{scenario}},
	)
	if err != nil {
		t.Fatal(err)
	}

	report, err := Replay(data)
	if err != nil {
		t.Fatal(err)
	}

	got := report.Scenarios[0]

	const expectedHPAStatus = "skipped"
	if got.Complete || got.HPAStatus == nil || *got.HPAStatus != expectedHPAStatus || got.Arms[0].KneeRPS == nil ||
		*got.Arms[0].KneeRPS != 1200 {
		t.Fatalf("%+v", got)
	}
}

func TestReplayPreservesFailureReasons(t *testing.T) {
	raw := []byte(
		`{"test":"incidents","topic":"7.7","error":"run incomplete","scenarios":[{"scenario":"drain","status":"skipped","reason":"no eligible node"}]}`,
	)

	report, err := Replay(raw)
	if err != nil || report.Error == nil || *report.Error != "run incomplete" || report.Scenarios[0].Reason == nil ||
		*report.Scenarios[0].Reason != "no eligible node" ||
		report.Scenarios[0].Complete {
		t.Fatalf("%+v %v", report, err)
	}
}

func TestReplayMissingArmIsIncomplete(t *testing.T) {
	raw := []byte(
		`{"test":"incidents","topic":"7.7","scenarios":[{"scenario":"spike","status":"ok","arms":[{"arm":"limited","status":"failed","error":"pod not ready"}]}]}`,
	)

	report, err := Replay(raw)
	if err != nil || report.Scenarios[0].Complete || report.Scenarios[0].Arms[0].Error == nil ||
		*report.Scenarios[0].Arms[0].Error != "pod not ready" {
		t.Fatalf("%+v %v", report, err)
	}
}
