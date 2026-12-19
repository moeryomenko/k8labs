package main

import (
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func campaign(t *testing.T, profile string) string {
	t.Helper()
	root := t.TempDir()

	for _, block := range []string{"01", "02", "03"} {
		for _, arm := range []string{stockLabel, modeCustom} {
			dir := filepath.Join(root, "block-"+block, arm)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}

			meta := map[string]any{"run_id": "synthetic", fieldArm: arm, blockLabel: block, "profile": profile}

			raw, err := json.Marshal(meta)
			if err != nil {
				t.Fatal(err)
			}

			if err = os.WriteFile(filepath.Join(dir, "run.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}

			value := 1000.0
			if arm == modeCustom {
				value = 800
			}

			row := map[string]any{
				blockLabel:            block,
				fieldArm:              arm,
				scenarioLabel:         wakeupLabel,
				fieldGroup:            "probe",
				"kind":                fieldGroup,
				"rep":                 1,
				"node":                arm + "-node",
				p999MicrosecondsField: value,
			}

			raw, err = json.Marshal(row)
			if err != nil {
				t.Fatal(err)
			}

			if err = os.WriteFile(filepath.Join(dir, "matrix.jsonl"), append(raw, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err := os.WriteFile(filepath.Join(root, "campaign.json"), []byte(`{"run_id":"synthetic","blocks":3}`), 0o600); err != nil {
		t.Fatal(err)
	}

	return root
}

func TestHistoricalCampaignGolden(t *testing.T) {
	raw, err := os.ReadFile("testdata/legacy-campaign.json")
	if err != nil {
		t.Fatal(err)
	}

	var f struct {
		Files    map[string]string `json:"files"`
		Expected struct {
			Results []map[string]any `json:"results"`
		} `json:"expected"`
	}
	if err = json.Unmarshal(raw, &f); err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	for name, body := range f.Files {
		path := filepath.Join(dir, name)
		if err = os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	out := filepath.Join(dir, "out")
	if err = run(dir, out, 500, 20261024); err != nil {
		t.Fatal(err)
	}

	raw, err = os.ReadFile(filepath.Join(out, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	var actual struct {
		Results []map[string]any `json:"results"`
	}
	if err = json.Unmarshal(raw, &actual); err != nil {
		t.Fatal(err)
	}

	if len(actual.Results) != len(f.Expected.Results) {
		t.Fatalf("result count %d vs %d", len(actual.Results), len(f.Expected.Results))
	}

	fields := []string{
		scenarioLabel,
		fieldGroup,
		"metric",
		"feature",
		"expected",
		"direction",
		"control",
		"treatment",
		"blocks",
		"control_median",
		"treatment_median",
		"ratio",
		"oriented_ratio",
		"ci_low",
		"ci_high",
		"decision",
		"status",
		"rationale",
	}
	for i, want := range f.Expected.Results {
		for _, k := range fields {
			a, v := actual.Results[i][k], want[k]
			if n, ok := v.(float64); ok {
				x, ok := a.(float64)
				if !ok || math.Abs(x-n) > 1e-10 {
					t.Fatalf("row %d %s: %v != %v", i, k, a, v)
				}
			} else if a != v {
				t.Fatalf("row %d %s: %v != %v", i, k, a, v)
			}
		}
	}
}

func TestHistoricalCampaignAndPilot(t *testing.T) {
	for _, profile := range []string{modeFull, "pilot"} {
		t.Run(profile, func(t *testing.T) {
			dir := campaign(t, profile)

			out := filepath.Join(dir, "analysis")
			if err := run(dir, out, 500, 20261024); err != nil {
				t.Fatal(err)
			}

			raw, err := os.ReadFile(filepath.Join(out, "summary.json"))
			if err != nil {
				t.Fatal(err)
			}

			var s summary
			if err = json.Unmarshal(raw, &s); err != nil {
				t.Fatal(err)
			}

			if s.CampaignEligible || s.Scope != "historical-unverified" || len(s.Blocks) != 3 {
				t.Fatalf("invalid scope %+v", s)
			}

			var found bool

			for _, r := range s.Results {
				if r.Scenario == wakeupLabel && r.Metric == p999MicrosecondsField {
					found = true

					if profile == modeFull && (r.Decision != "improved" || r.Status != "PASS") {
						t.Fatalf("result %+v", r)
					}

					if profile == "pilot" && (r.Decision != "inconclusive" || r.Status != "INCONCLUSIVE") {
						t.Fatalf("pilot %+v", r)
					}
				}
			}

			if !found {
				t.Fatal("missing result")
			}

			joined := strings.Join(s.Warnings, " ")
			if !strings.Contains(joined, "Cross-node campaign") {
				t.Fatalf("missing cross-node warning: %v", s.Warnings)
			}

			for _, name := range []string{"summary.csv", "summary.md"} {
				if _, err = os.Stat(filepath.Join(out, name)); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestInvalidInputRejected(t *testing.T) {
	root := campaign(t, modeFull)
	if err := os.WriteFile(filepath.Join(root, "block-01", stockLabel, "matrix.jsonl"), []byte("{bad\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := run(root, filepath.Join(root, "out"), 500, 1); err == nil {
		t.Fatal("malformed row accepted")
	}

	if err := run(t.TempDir(), t.TempDir(), 500, 1); err == nil {
		t.Fatal("empty campaign accepted")
	}
}

func TestSystemTableOmitsUnsupportedPreferredMask(t *testing.T) {
	rows := []map[string]any{
		{
			fieldArm:          stockLabel,
			scenarioLabel:     wakeupLabel,
			blockLabel:        "01",
			"preferred_first": "",
			"preferred_min":   float64(0),
			"ctxt_per_s":      float64(3000),
		},
		{
			fieldArm:          modeCustom,
			scenarioLabel:     wakeupLabel,
			blockLabel:        "01",
			"preferred_first": "0-1",
			"preferred_min":   float64(2),
			"ctxt_per_s":      float64(3100),
		},
	}

	table := systemTable(rows, map[string]bool{"01": true})
	if len(table) != 2 {
		t.Fatalf("rows %+v", table)
	}

	for _, row := range table {
		if row[fieldArm] == stockLabel && row["preferred_min"] != nil {
			t.Fatal("unsupported preferred mask reported")
		}

		if row[fieldArm] == modeCustom && row["preferred_min"] != float64(2) {
			t.Fatal("preferred mask missing")
		}
	}
}

func TestGovernorContrastUsesCustomVariants(t *testing.T) {
	root := t.TempDir()

	for _, b := range []string{"01", "02", "03"} {
		for _, arm := range []string{"custom-nogov", modeCustomGov} {
			dir := filepath.Join(root, "block-"+b, arm)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}

			meta, _ := json.Marshal(map[string]string{blockLabel: b, fieldArm: arm, "profile": modeFull})
			if err := os.WriteFile(filepath.Join(dir, "run.json"), meta, 0o600); err != nil {
				t.Fatal(err)
			}

			value := 1000.0
			if arm == modeCustomGov {
				value = 800
			}

			row, _ := json.Marshal(
				map[string]any{
					blockLabel:    b,
					fieldArm:      arm,
					scenarioLabel: "steal",
					fieldGroup:    "pair",
					"kind":        fieldGroup,
					"rep":         1,
					"p99_us":      value,
				},
			)
			if err := os.WriteFile(filepath.Join(dir, "matrix.jsonl"), append(row, '\n'), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	out := filepath.Join(root, "out")
	if err := run(root, out, 200, 7); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(out, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	var s summary
	if err = json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}

	found := false

	for _, r := range s.Results {
		if r.Metric == "p99_us" && r.Group == "pair" {
			found = true

			if r.Control != "custom-nogov" || r.Treatment != modeCustomGov || r.Decision != "improved" || r.Status != "PASS" {
				t.Fatalf("result %+v", r)
			}
		}
	}

	if !found {
		t.Fatal("governor result absent")
	}
}

func TestMissingContrastIsInconclusive(t *testing.T) {
	root := campaign(t, modeFull)
	for _, b := range []string{"01", "02", "03"} {
		if err := os.RemoveAll(filepath.Join(root, "block-"+b, modeCustom)); err != nil {
			t.Fatal(err)
		}
	}

	out := filepath.Join(root, "out")
	if err := run(root, out, 200, 7); err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(filepath.Join(out, "summary.json"))
	if err != nil {
		t.Fatal(err)
	}

	var s summary
	if err = json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}

	for _, r := range s.Results {
		if r.Metric == p999MicrosecondsField && r.Group == "probe" {
			if r.Decision != "missing" || r.Status != "INCONCLUSIVE" {
				t.Fatalf("result %+v", r)
			}

			return
		}
	}

	t.Fatal("result absent")
}

func TestCheckedSeedBounds(t *testing.T) {
	got, err := checkedSeed(uint(math.MaxUint32))
	if err != nil || got != math.MaxUint32 {
		t.Fatalf("maximum seed: %d %v", got, err)
	}

	if ^uint(0) > uint(math.MaxUint32) {
		overflow := uint64(math.MaxUint32) + 1
		if _, err := checkedSeed(uint(overflow)); err == nil {
			t.Fatal("accepted overflowing seed")
		}
	}
}
