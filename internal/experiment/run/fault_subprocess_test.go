package run

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	_ "github.com/onsi/ginkgo/v2"

	"github.com/moeryomenko/k8labs/internal/experiment/analysis"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/release"
)

func TestMain(m *testing.M) {
	helperVersion := flag.Bool("version", false, "release manifest")

	flag.Parse()

	if *helperVersion {
		b, e := release.JSON()
		if e != nil {
			os.Exit(1)
		}

		_, e = os.Stdout.Write(b)
		if e != nil {
			os.Exit(1)
		}

		os.Exit(0)
	}

	os.Exit(m.Run())
}

type fakeRecovery struct{ owner ownership.Identity }

func (f fakeRecovery) Fence(context.Context) error { return nil }

func (f fakeRecovery) Inspect(
	context.Context,
	ownership.Record,
) (resultOwner ownership.Identity, resultFound bool, resultData json.RawMessage, resultErr error) {
	return f.owner, true, json.RawMessage(`{"restored":true}`), nil
}
func (f fakeRecovery) Restore(context.Context, ownership.Record, string) error { return nil }

// TestExperiments is an isolated subprocess fixture invoked only by fault tests.
func TestExperiments(t *testing.T) {
	mode := os.Getenv("K8LABS_TEST_FAULT")
	if mode == "L05_HOLD" {
		for _, fd := range []int{3, 4, 5} {
			var st syscall.Stat_t
			if err := syscall.Fstat(fd, &st); err != nil {
				t.Fatalf("missing inherited lease fd %d: %v", fd, err)
			}
		}

		if err := os.WriteFile(os.Getenv("K8LABS_TEST_LEASE_READY"), []byte(fmt.Sprint(os.Getpid())), 0o600); err != nil {
			t.Fatal(err)
		}

		for {
			time.Sleep(time.Second)
		}
	}

	if mode == "NO_REPORT" {
		return
	}

	if mode == "" {
		t.Skip("subprocess fixture only")
	}

	path := os.Getenv("K8LABS_SIM_DESCRIPTOR")

	d, err := evidence.ReadDescriptor(path)
	if err != nil {
		t.Fatal(err)
	}

	descriptor, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	digest := evidence.Hash(descriptor)
	if mode == gateG06 {
		digest = "stale"
	}

	digestJSON, _ := json.Marshal(digest)

	state := "passed"
	if mode == gateG01 {
		state = "skipped"
	}

	attempts := 1
	if mode == gateG05 {
		attempts = 2
	}

	report := []any{
		map[string]any{
			"SuiteSucceeded": true,
			"SuiteConfig":    map[string]any{"DryRun": false},
			"SpecReports": []any{
				map[string]any{
					"State":          state,
					"NumAttempts":    attempts,
					"LeafNodeText":   "simulated block b001",
					"LeafNodeLabels": []string{"block-b001"},
					"ReportEntries": []any{
						map[string]any{"Name": "descriptor", "Value": map[string]any{"AsJSON": string(digestJSON)}},
					},
				},
			},
		},
	}
	if mode == eXTRALabel {
		suite := report[0].(map[string]any)
		suite["SpecReports"] = append(
			suite["SpecReports"].([]any),
			map[string]any{"State": "passed", "LeafNodeText": "unexpected"},
		)
	}

	reportFlag := flag.Lookup("ginkgo.json-report")
	if reportFlag == nil {
		t.Fatal("missing report flag")
	}

	if err = evidence.WriteJSON(reportFlag.Value.String(), report); err != nil {
		t.Fatal(err)
	}

	if mode != gateG02 && mode != valueG03 {
		return
	}

	raw, err := os.ReadFile(d.Fixture)
	if err != nil {
		t.Fatal(err)
	}

	result, err := placement.Replay(context.Background(), raw)
	if err != nil {
		t.Fatal(err)
	}

	for i := range result.Latencies {
		result.Latencies[i].Milliseconds = 5000
		result.Latencies[i].Scheduled = result.Latencies[i].Created.Add(5 * time.Second)
		result.Latencies[i].Censored = false
	}

	payload, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}

	store := ownership.Store{Path: filepath.Join(d.Directory, "fixture-journal.json")}
	owner := ownership.Identity{
		Installation: modeSimulated,
		Network:      modeSimulated,
		ClusterUID:   "simulated-cluster",
		OwnerUID:     "simulated-owner",
		Generation:   1,
	}

	for _, cell := range d.Cells {
		start, err := evidence.StartDescriptor(d, cell)
		if err != nil {
			t.Fatal(err)
		}

		if err = ownership.StartMeasurement(filepath.Join(d.Directory, cell.ID+".started"), start); err != nil {
			t.Fatal(err)
		}

		m := evidence.Manifest{
			Version:         simulatedCellSchemaV1,
			Run:             d.Run,
			Block:           d.Block,
			Attempt:         d.Attempt,
			Cell:            cell,
			DesignHash:      d.DesignHash,
			FixtureHash:     d.FixtureHash,
			ResultHash:      evidence.Hash(payload),
			Simulated:       true,
			CleanupVerified: mode != gateG02,
			Result:          payload,
		}
		if err = evidence.WriteJSON(filepath.Join(d.Directory, cell.ID+".json"), m); err != nil {
			t.Fatal(err)
		}

		record := ownership.Record{
			Key:           cell.ID,
			Action:        simulatedProfileLabel,
			Owner:         owner,
			Before:        json.RawMessage(`{"profile":"baseline"}`),
			Preconditions: json.RawMessage(`{"simulated":true}`),
		}
		if err = store.Begin(record); err != nil {
			t.Fatal(err)
		}

		if err = store.Advance(cell.ID, ownership.Acknowledged, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}

		if err = store.Advance(cell.ID, ownership.Verified, json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}

	if mode == gateG02 {
		if err = store.SetDirty(true); err != nil {
			t.Fatal(err)
		}

		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err = store.Recover(ctx, fakeRecovery{owner}); err != nil {
		t.Fatal(err)
	}
}

func TestCompiledSubprocessFaults(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	plan := filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json")
	fixture := filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json")

	for _, mode := range []string{gateG01, gateG02, valueG03, gateG05, gateG06, eXTRALabel} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("K8LABS_TEST_FAULT", mode)
			output := t.TempDir()

			err := Simulate(context.Background(), exe, plan, fixture, output)
			if mode == valueG03 {
				if err != nil {
					t.Fatalf("valid slower measurement rejected: %v", err)
				}
				// Independently exercise the paired analyzer on the injected corpus;
				// a statistical regression is a result, not a workflow failure.
				corpus, readErr := os.ReadFile(
					filepath.Join(root, "testdata", "migration", "reference", "synthetic", "linux-injected.json"),
				)
				if readErr != nil {
					t.Fatal(readErr)
				}

				var input struct {
					Rows []analysis.FactorialRow `json:"rows"`
				}
				if readErr = json.Unmarshal(corpus, &input); readErr != nil {
					t.Fatal(readErr)
				}

				result, readErr := analysis.AnalyzeFactorial(input.Rows)
				if readErr != nil {
					t.Fatal(readErr)
				}

				regressions := 0

				for _, verdict := range result.Verdicts {
					if verdict.Decision == "regression" {
						regressions++
					}
				}

				if regressions == 0 {
					t.Fatal("injected paired analysis found no regression")
				}
			} else {
				if err == nil {
					t.Fatalf("%s unexpectedly accepted", mode)
				}

				expected := map[string]string{gateG01: "invalid block report", gateG02: "invalid cell manifest", gateG05: "invalid block report", gateG06: "report descriptor mismatch", eXTRALabel: "invalid suite report"}[mode]
				if !strings.Contains(err.Error(), expected) {
					t.Fatalf("%s wrong rejection: %v", mode, err)
				}

				dirs, readErr := readAttempts(output)
				if readErr != nil || len(dirs) != 1 {
					t.Fatalf("attempt missing: %v", readErr)
				}

				status, inspectErr := Inspect(filepath.Join(output, dirs[0].Name()))
				if inspectErr != nil || status.CompleteVerified || status.State == expectedAttemptComplete {
					t.Fatalf("fault published complete: %+v %v", status, inspectErr)
				}

				if mode == gateG02 && (status.State != expectedAttemptDirty || !status.RecoveryRequired || status.ResumeEligible) {
					t.Fatalf("cleanup failure not fenced: %+v", status)
				}
			}
		})
	}
}

func TestReportFromEarlierAttemptRejected(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("K8LABS_TEST_FAULT", valueG03)
	output := t.TempDir()
	plan := filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json")

	fixture := filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json")
	for range 2 {
		if err = Simulate(context.Background(), exe, plan, fixture, output); err != nil {
			t.Fatal(err)
		}
	}

	dirs, err := readAttempts(output)
	if err != nil || len(dirs) != 2 {
		t.Fatalf("attempts: %v", err)
	}

	report, err := os.ReadFile(filepath.Join(output, dirs[0].Name(), "report.json"))
	if err != nil {
		t.Fatal(err)
	}

	descriptor, err := os.ReadFile(filepath.Join(output, dirs[1].Name(), "descriptor.json"))
	if err != nil {
		t.Fatal(err)
	}

	if err = validateReport(report, evidence.Hash(descriptor)); err == nil {
		t.Fatal("earlier report accepted")
	}
}

func TestSyntheticRecoveryPreservesStartedMarkers(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("K8LABS_TEST_FAULT", gateG02)
	output := t.TempDir()

	err = Simulate(
		context.Background(),
		exe,
		filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json"),
		filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json"),
		output,
	)
	if err == nil {
		t.Fatal("fault accepted")
	}

	dirs, err := readAttempts(output)
	if err != nil || len(dirs) != 1 {
		t.Fatal("missing attempt", err)
	}

	dir := filepath.Join(output, dirs[0].Name())

	before, err := os.ReadFile(filepath.Join(dir, "p01.started"))
	if err != nil {
		t.Fatal(err)
	}

	lease, err := os.OpenFile(filepath.Join(dir, "lease.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}

	if err = syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	if _, err = RecoverSimulation(context.Background(), dir); err == nil {
		t.Fatal("recovery while suite lease held")
	}

	_ = syscall.Flock(int(lease.Fd()), syscall.LOCK_UN)
	_ = lease.Close()

	status, err := RecoverSimulation(context.Background(), dir)
	if err != nil || status.State != "invalid" || status.RecoveryRequired || status.ResumeEligible {
		t.Fatalf("unexpected recovery: %+v %v", status, err)
	}

	after, err := os.ReadFile(filepath.Join(dir, "p01.started"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatal("start marker changed")
	}

	again, err := RecoverSimulation(context.Background(), dir)
	if err != nil || again.State != "invalid" {
		t.Fatal("recovery not idempotent", err)
	}
}

func TestUnqualifiedSuiteRejectedBeforeAttemptCreation(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "old-suite")
	marker := filepath.Join(dir, "unexpected-dispatch")

	content := `#!/bin/sh
if [ -n "${K8LABS_SIM_DESCRIPTOR:-}" ]; then touch "$VERSION_MARKER"; fi
printf 'PASS\n'
`
	if err = os.WriteFile(script, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("K8LABS_SIM_DESCRIPTOR", "must-not-propagate")
	t.Setenv("VERSION_MARKER", marker)

	out := filepath.Join(dir, "not-created")

	err = Simulate(
		context.Background(),
		script,
		filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json"),
		filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json"),
		out,
	)
	if err == nil || !strings.Contains(err.Error(), "suite release") {
		t.Fatalf("old suite accepted: %v", err)
	}

	if _, err = os.Stat(out); !os.IsNotExist(err) {
		t.Fatalf("attempt directory created: %v", err)
	}

	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("descriptor reached version process: %v", err)
	}
}
