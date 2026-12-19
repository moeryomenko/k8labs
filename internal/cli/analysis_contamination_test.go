package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
)

// TestS07AnalysisRejectsContaminatedInput checks the real CLI and verifies
// that invalid rows cannot produce even a partial synthetic result.
func TestS07AnalysisRejectsContaminatedInput(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	binary := filepath.Join(tmp, "k8labs")
	build := exec.Command("go", "build", "-o", binary, "./cmd/k8labs")

	build.Dir = root
	if out, e := build.CombinedOutput(); e != nil {
		t.Fatalf("build: %v: %s", e, out)
	}

	base := filepath.Join(root, "testdata", "migration", "reference", modeSynthetic, "cpu-limits", modeConfirmatory)
	originals := []string{
		filepath.Join(base, "blocks.csv"),
		filepath.Join(base, "metrics.csv"),
		filepath.Join(base, "cgroups.csv"),
	}
	invoke := func(args ...string) (string, string, error) {
		t.Helper()

		cmd := exec.Command(binary, args...)
		cmd.Dir = tmp

		var out, stderr bytes.Buffer

		cmd.Stdout = &out
		cmd.Stderr = &stderr
		err := cmd.Run()

		return out.String(), stderr.String(), err
	}

	argsFor := func(paths []string) []string {
		return []string{
			commandExperiment,
			"analyze",
			"--blocks",
			paths[0],
			"--metrics",
			paths[1],
			"--cgroups",
			paths[2],
			phaseFlag,
			modeConfirmatory,
		}
	}
	if out, stderr, e := invoke(argsFor(originals)...); e != nil || !strings.Contains(out, `"synthetic":true`) {
		t.Fatalf("synthetic baseline: %v %s %s", e, out, stderr)
	}

	for _, tc := range []struct {
		name          string
		file          int
		column, value string
		add           bool
	}{
		{"pilot block", 0, fieldPhase, modePilot, false},
		{"non-synthetic metric", 1, modeSynthetic, "false", false},
		{"non-synthetic cgroup", 2, modeSynthetic, "false", false},
		{"pilot metric", 1, fieldPhase, modePilot, true},
		{"pilot cgroup", 2, fieldPhase, modePilot, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, e := os.Open(originals[tc.file])
			if e != nil {
				t.Fatal(e)
			}

			rows, e := csv.NewReader(f).ReadAll()
			_ = f.Close()

			if e != nil {
				t.Fatal(e)
			}

			col := -1

			for i, name := range rows[0] {
				if name == tc.column {
					col = i
					break
				}
			}

			if tc.add {
				if col >= 0 {
					t.Fatal("fixture unexpectedly has phase column")
				}

				for i := range rows {
					value := modeConfirmatory
					if i == 0 {
						value = fieldPhase
					}

					rows[i] = append(rows[i], value)
				}

				col = len(rows[0]) - 1
			}

			if col < 0 || len(rows) < 3 {
				t.Fatal("fixture missing column or rows")
			}

			rows[1][col] = tc.value
			path := filepath.Join(t.TempDir(), "changed.csv")

			file, e := os.Create(path)
			if e != nil {
				t.Fatal(e)
			}

			writer := csv.NewWriter(file)
			if e = writer.WriteAll(rows); e != nil {
				_ = file.Close()

				t.Fatal(e)
			}

			if e = file.Close(); e != nil {
				t.Fatal(e)
			}

			paths := append([]string(nil), originals...)
			paths[tc.file] = path

			out, _, e := invoke(argsFor(paths)...)
			if e == nil || out != "" {
				t.Fatalf("contamination produced result: %v %q", e, out)
			}
		})
	}

	fixture := filepath.Join(root, "testdata", "migration", "reference", modeSynthetic, "linux-injected.json")

	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, key string
		value     any
	}{{"pilot factorial row", fieldPhase, modePilot}, {"non-synthetic factorial row", modeSynthetic, false}, {"null phase", fieldPhase, nil}, {"null provenance", modeSynthetic, nil}} {
		t.Run(tc.name, func(t *testing.T) {
			var doc map[string]any
			if err := json.Unmarshal(raw, &doc); err != nil {
				t.Fatal(err)
			}

			rows := doc["rows"].([]any)
			rows[0].(map[string]any)[tc.key] = tc.value

			encoded, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}

			p := filepath.Join(t.TempDir(), "fixture.json")
			if err = os.WriteFile(p, encoded, 0o600); err != nil {
				t.Fatal(err)
			}

			out, _, e := invoke(commandExperiment, "analyze", fixtureFlag, p)
			if e == nil || out != "" {
				t.Fatalf("contamination produced result: %v %q", e, out)
			}
		})
	}

	if out, _, e := invoke(commandExperiment, "analyze", fixtureFlag, fixture, phaseFlag, modePilot); e == nil ||
		out != "" {
		t.Fatalf("ignored pilot phase: %v %q", e, out)
	}
}

func TestS07ConfirmatoryEligibilityCLIRejectsWholeBlock(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()
	binary := filepath.Join(tmp, "k8labs")
	build := exec.Command("go", "build", "-o", binary, "./cmd/k8labs")

	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build: %v: %s", err, out)
	}

	design := json.RawMessage(
		`{"format":"k8labs.confirmatory-design/v1","phase":"confirmatory","block_id":"b001","cells":[{"id":"p01","sources":["workload","observer"]},{"id":"p02","sources":["workload","observer"]}]}`,
	)
	payload := json.RawMessage(`{"value":1}`)
	designSum, payloadSum := sha256.Sum256(design), sha256.Sum256(payload)
	no := false
	input := analysis.ConfirmatoryEvidence{
		Format:        "k8labs.confirmatory-evidence/v1",
		Design:        design,
		DesignSHA256:  fmt.Sprintf("%x", designSum),
		BindingSHA256: strings.Repeat("a", 64),
		RunID:         "r1",
		BlockID:       "b001",
		AttemptID:     "a1",
	}

	for _, cell := range []string{"p01", "p02"} {
		for _, source := range []string{"workload", "observer"} {
			input.Records = append(
				input.Records,
				analysis.ConfirmatoryRecord{
					RunID:     "r1",
					BlockID:   "b001",
					AttemptID: "a1",
					CellID:    cell,
					Phase:     modeConfirmatory,
					Source:    source,
					Synthetic: &no,
					Status:    "complete",
					Payload:   payload,
					SHA256:    fmt.Sprintf("%x", payloadSum),
				},
			)
		}
	}

	invoke := func(v analysis.ConfirmatoryEvidence) (string, error) {
		t.Helper()

		data, e := json.Marshal(v)
		if e != nil {
			t.Fatal(e)
		}

		file := filepath.Join(t.TempDir(), "evidence.json")
		if e = os.WriteFile(file, data, 0o600); e != nil {
			t.Fatal(e)
		}

		cmd := exec.Command(binary, commandExperiment, "validate-analysis-eligibility", "--evidence", file)
		cmd.Dir = tmp

		var stdout bytes.Buffer

		cmd.Stdout = &stdout
		cmd.Stderr = &bytes.Buffer{}
		e = cmd.Run()

		return stdout.String(), e
	}
	if out, err := invoke(input); err != nil || !strings.Contains(out, `"promotion_performed":false`) ||
		!strings.Contains(out, `"live_admission_qualified":false`) {
		t.Fatalf("valid guard: %q %v", out, err)
	}

	yes := true

	withPayload := func(raw string) func(*analysis.ConfirmatoryEvidence) {
		return func(v *analysis.ConfirmatoryEvidence) {
			v.Records[1].Payload = json.RawMessage(raw)
			h := sha256.Sum256([]byte(raw))
			v.Records[1].SHA256 = fmt.Sprintf("%x", h)
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*analysis.ConfirmatoryEvidence)
	}{
		{"pilot row", func(v *analysis.ConfirmatoryEvidence) { v.Records[1].Phase = modePilot }},
		{"missing phase", func(v *analysis.ConfirmatoryEvidence) { v.Records[1].Phase = "" }},
		{"synthetic row", func(v *analysis.ConfirmatoryEvidence) { v.Records[1].Synthetic = &yes }},
		{"missing synthetic", func(v *analysis.ConfirmatoryEvidence) { v.Records[1].Synthetic = nil }},
		{"unknown source", func(v *analysis.ConfirmatoryEvidence) { v.Records[1].Source = "unknown" }},
		{"missing source", func(v *analysis.ConfirmatoryEvidence) { v.Records[1].Source = "" }},
		{"missing record", func(v *analysis.ConfirmatoryEvidence) { v.Records = v.Records[:3] }},
		{"mixed attempt", func(v *analysis.ConfirmatoryEvidence) { v.Records[1].AttemptID = "other" }},
		{"bad payload hash", func(v *analysis.ConfirmatoryEvidence) { v.Records[1].SHA256 = strings.Repeat("0", 64) }},
		{"null payload", withPayload(`null`)},
		{"empty payload", withPayload(`{}`)},
		{"nested null", withPayload(`{"value":null}`)},
		{"embedded synthetic", withPayload(`{"metadata":{"synthetic":true},"value":1}`)},
		{"embedded pilot", withPayload(`{"metadata":{"phase":"pilot"},"value":1}`)},
		{"duplicate provenance", withPayload(`{"synthetic":true,"synthetic":false}`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := input
			v.Records = append([]analysis.ConfirmatoryRecord(nil), input.Records...)
			tc.mutate(&v)

			if out, err := invoke(v); err == nil || out != "" {
				t.Fatalf("contamination produced output %q: %v", out, err)
			}
		})
	}
}
