package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOfflinePlanAndReplay(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "design.json")

	var out, errs bytes.Buffer

	c := New(&out, &errs)
	c.SetArgs(
		[]string{commandExperiment, planCommand, capacityCaseID, phaseFlag, modeSmoke, seedFlag, "20261015", outFlag, p},
	)

	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}

	first, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}

	p2 := filepath.Join(dir, "second.json")
	c = New(&out, &errs)
	c.SetArgs(
		[]string{commandExperiment, planCommand, capacityCaseID, phaseFlag, modeSmoke, seedFlag, "20261015", outFlag, p2},
	)

	if err = c.Execute(); err != nil {
		t.Fatal(err)
	}

	second, err := os.ReadFile(p2)
	if err != nil || !bytes.Equal(first, second) {
		t.Fatal("non-deterministic design", err)
	}

	c = New(&out, &errs)
	c.SetArgs([]string{commandExperiment, "replay", planFlag, p, fixtureFlag, placementFixture})

	if err = c.Execute(); err != nil {
		t.Fatal(err)
	}

	var result struct {
		Bound     int  `json:"bound"`
		Rejected  int  `json:"rejected"`
		Simulated bool `json:"simulated"`
	}
	if err = json.Unmarshal(out.Bytes(), &result); err != nil || result.Bound != 12 || result.Rejected != 3 ||
		!result.Simulated {
		t.Fatalf("%+v %v", result, err)
	}
}

func TestPhase8Budget(t *testing.T) {
	var out, errs bytes.Buffer

	path := filepath.Join(t.TempDir(), "factors.json")
	if err := os.WriteFile(path, []byte(`{"cpu_millis":[250,500,1000],"replicas":[1,2],"load_rps":[50,100]}`), 0o600); err != nil {
		t.Fatal(err)
	}

	c := New(&out, &errs)
	c.SetArgs(
		[]string{
			commandExperiment,
			planCommand,
			phase8CaseID,
			"--factors",
			path,
			"--repetitions",
			"2",
			seedFlag,
			"17",
			"--budget-cap",
			"8",
		},
	)

	if err := c.Execute(); err == nil || ExitCode(err) != 2 {
		t.Fatalf("expected usage budget rejection, got %v", err)
	}

	c = New(&out, &errs)
	c.SetArgs(
		[]string{
			commandExperiment,
			planCommand,
			phase8CaseID,
			"--factors",
			path,
			"--repetitions",
			"2",
			seedFlag,
			"17",
			"--budget-cap",
			"8",
			"--allow-fractional",
		},
	)

	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}

	var p struct {
		Total  int    `json:"total_trials"`
		Design string `json:"design"`
	}
	if err := json.Unmarshal(out.Bytes(), &p); err != nil || p.Total != 8 || p.Design != "fractional" {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestSyntheticFactorialAnalyze(t *testing.T) {
	var out, errs bytes.Buffer

	c := New(&out, &errs)
	c.SetArgs(
		[]string{
			commandExperiment,
			"analyze",
			fixtureFlag,
			"../../testdata/migration/reference/synthetic/linux-injected.json",
		},
	)

	if err := c.Execute(); err != nil {
		t.Fatal(err)
	}

	var result struct {
		Synthetic bool `json:"synthetic"`
		Result    struct {
			Verdicts []struct {
				Decision string `json:"decision"`
			} `json:"verdicts"`
			Skipped []json.RawMessage `json:"skipped"`
		} `json:"result"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil {
		t.Fatal(err)
	}

	regressions := 0

	for _, v := range result.Result.Verdicts {
		if v.Decision == "regression" {
			regressions++
		}
	}

	if !result.Synthetic || len(result.Result.Verdicts) != 45 || len(result.Result.Skipped) != 15 || regressions != 10 {
		t.Fatalf("unexpected result: %d %d %d", len(result.Result.Verdicts), len(result.Result.Skipped), regressions)
	}
}

func TestOfflineFreezeAndUnqualifiedLiveRun(t *testing.T) {
	dir := t.TempDir()
	design := filepath.Join(dir, "design.json")
	binding := filepath.Join(dir, "binding.json")
	fixture := placementFixture

	var out, errs bytes.Buffer

	invoke := func(args ...string) error { out.Reset(); c := New(&out, &errs); c.SetArgs(args); return c.Execute() }
	if e := invoke(commandExperiment, planCommand, capacityCaseID, seedFlag, "20261015", outFlag, design); e != nil {
		t.Fatal(e)
	}

	if e := invoke(commandExperiment, "validate", planFlag, design); e != nil {
		t.Fatal(e)
	}

	if e := invoke(commandExperiment, "freeze", planFlag, design, fixtureFlag, fixture, outFlag, binding); e != nil {
		t.Fatal(e)
	}

	var frozen struct {
		Synthetic bool   `json:"synthetic"`
		Digest    string `json:"binding_sha256"`
	}
	if e := json.Unmarshal(out.Bytes(), &frozen); e != nil || !frozen.Synthetic || len(frozen.Digest) != 64 {
		t.Fatalf("invalid freeze %+v %v", frozen, e)
	}

	if e := invoke(commandExperiment, "run"); e == nil {
		t.Fatal("unqualified live run accepted")
	}
}

func TestS06FixtureFailsBeforeRunEffects(t *testing.T) {
	b, e := os.ReadFile("../../testdata/migration/reference/findings/freeze.json")
	if e != nil {
		t.Fatal(e)
	}

	var f struct {
		Inputs struct {
			Policy string          `json:"policies_status"`
			Sample json.RawMessage `json:"sample_size"`
		} `json:"inputs"`
	}
	if e = json.Unmarshal(b, &f); e != nil {
		t.Fatal(e)
	}

	dir := t.TempDir()
	policy := filepath.Join(dir, "policy.json")
	sample := filepath.Join(dir, "sample.json")
	target := filepath.Join(dir, "uncreated")
	write := func(status string) {
		raw, _ := json.Marshal(map[string]string{commandStatus: status})
		if e := os.WriteFile(policy, raw, 0o600); e != nil {
			t.Fatal(e)
		}
	}
	write(f.Inputs.Policy)

	if e = os.WriteFile(sample, f.Inputs.Sample, 0o600); e != nil {
		t.Fatal(e)
	}

	run := func() error {
		c := New(&bytes.Buffer{}, &bytes.Buffer{})
		c.SetArgs([]string{commandExperiment, "run", "--cpu-policies", policy, "--sample-size", sample, outFlag, target})

		return c.Execute()
	}
	if e = run(); e == nil || !strings.Contains(e.Error(), "policy") {
		t.Fatalf("policy failure not blocked: %v", e)
	}

	write("PASS")

	if e = run(); e == nil || !strings.Contains(e.Error(), "sample-size") {
		t.Fatalf("empty sizing not blocked: %v", e)
	}

	if _, e = os.Stat(target); !os.IsNotExist(e) {
		t.Fatalf("unexpected output side effect: %v", e)
	}
}

func TestFreezeRefusesOverwriteAndSymlink(t *testing.T) {
	dir := t.TempDir()
	plan := filepath.Join(dir, "design.json")
	path := filepath.Join(dir, "binding.json")
	fixture := placementFixture

	invoke := func(args ...string) error {
		c := New(&bytes.Buffer{}, &bytes.Buffer{})
		c.SetArgs(args)

		return c.Execute()
	}
	if e := invoke(commandExperiment, planCommand, capacityCaseID, outFlag, plan); e != nil {
		t.Fatal(e)
	}

	if e := invoke(commandExperiment, "freeze", planFlag, plan, fixtureFlag, fixture, outFlag, path); e != nil {
		t.Fatal(e)
	}

	original, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}

	if e = invoke(commandExperiment, "freeze", planFlag, plan, fixtureFlag, fixture, outFlag, path); e == nil {
		t.Fatal("overwrote freeze")
	}

	link := filepath.Join(dir, "link")
	if e = os.Symlink(path, link); e != nil {
		t.Fatal(e)
	}

	if e = invoke(commandExperiment, "freeze", planFlag, plan, fixtureFlag, fixture, outFlag, link); e == nil {
		t.Fatal("followed symlink")
	}

	after, e := os.ReadFile(path)
	if e != nil || !bytes.Equal(original, after) {
		t.Fatal("freeze was changed")
	}
}

func TestExperimentDryRunRejectsBeforeEffects(t *testing.T) {
	dir := t.TempDir()
	output := filepath.Join(dir, "design.json")

	calls := [][]string{
		{dryRunFlag, commandExperiment, planCommand, capacityCaseID, outFlag, output},
		{dryRunFlag, commandExperiment, "freeze", planFlag, output, fixtureFlag, statusMissing, outFlag, output},
		{
			dryRunFlag,
			commandExperiment,
			"simulate",
			"--suite",
			statusMissing,
			planFlag,
			output,
			fixtureFlag,
			statusMissing,
			outFlag,
			dir,
		},
		{dryRunFlag, commandExperiment, commandPreflight, planFlag, output},
		{dryRunFlag, commandExperiment, "recover", "--dir", dir},
		{dryRunFlag, commandExperiment, "plot", fixtureFlag, statusMissing, outFlag, output},
	}
	for _, args := range calls {
		c := New(&bytes.Buffer{}, &bytes.Buffer{})
		c.SetArgs(args)

		e := c.Execute()
		if e == nil || ExitCode(e) != 2 || !strings.Contains(e.Error(), "dry-run") {
			t.Fatalf("%v: %v", args, e)
		}

		if _, e = os.Stat(output); !os.IsNotExist(e) {
			t.Fatalf("dry run created output: %v", e)
		}
	}
}

func TestPlanRefusesExistingDestination(t *testing.T) {
	path := filepath.Join(t.TempDir(), "design.json")
	if e := os.WriteFile(path, []byte("original"), 0o600); e != nil {
		t.Fatal(e)
	}

	c := New(&bytes.Buffer{}, &bytes.Buffer{})
	c.SetArgs([]string{commandExperiment, planCommand, capacityCaseID, outFlag, path})

	if e := c.Execute(); e == nil {
		t.Fatal("overwrote design")
	}

	b, e := os.ReadFile(path)
	if e != nil || string(b) != "original" {
		t.Fatal("existing design changed")
	}
}
