package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/attempt"
	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/experiment/synthetic"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/release"
)

func readAttempts(root string) ([]os.DirEntry, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}

	var attempts []os.DirEntry

	for _, entry := range entries {
		if entry.Name() == ".simulation-locks" && entry.IsDir() {
			continue
		}

		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), "attempt-") {
			return nil, fmt.Errorf("unexpected simulation root entry %s", entry.Name())
		}

		attempts = append(attempts, entry)
	}

	return attempts, nil
}

func validPlacementResult(t *testing.T) json.RawMessage {
	t.Helper()

	fixture, err := os.ReadFile("../../../testdata/migration/reference/findings/placement.json")
	if err != nil {
		t.Fatal(err)
	}

	result, err := placement.Replay(context.Background(), fixture)
	if err != nil {
		t.Fatal(err)
	}

	for i := range result.Latencies {
		result.Latencies[i].Scheduled = result.Latencies[i].Created.Add(5 * time.Second)
		result.Latencies[i].Milliseconds = 5000
		result.Latencies[i].Censored = false
	}

	data, err := json.Marshal(result)
	if err != nil {
		t.Fatal(err)
	}

	return data
}

func TestG02CompiledSuiteCleanupBlocksRootUntilRecovery(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(t.TempDir(), "suite.test")
	build := exec.Command("go", "test", "-c", "-o", binary, "./experiments/suite")

	build.Dir = root
	if output, e := build.CombinedOutput(); e != nil {
		t.Fatalf("build suite: %v: %s", e, output)
	}

	output := t.TempDir()
	plan := filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json")
	fixture := filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json")

	t.Setenv("K8LABS_SIM_TEST_FAIL_CLEANUP", "1")

	if err = Simulate(context.Background(), binary, plan, fixture, output); err == nil {
		t.Fatal("injected cleanup failure passed")
	}

	entries, err := readAttempts(output)
	if err != nil || len(entries) != 1 {
		t.Fatalf("attempts: %v %v", entries, err)
	}

	dir := filepath.Join(output, entries[0].Name())

	t.Run("reject escaping design symlink", func(t *testing.T) {
		path := filepath.Join(dir, "design.json")

		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}

		outside := filepath.Join(t.TempDir(), "design.json")
		if err := os.WriteFile(outside, data, 0o600); err != nil {
			t.Fatal(err)
		}

		backup := path + ".backup"
		if err := os.Rename(path, backup); err != nil {
			t.Fatal(err)
		}

		defer func() {
			_ = os.Remove(path)
			if err := os.Rename(backup, path); err != nil {
				t.Error(err)
			}
		}()

		if err := os.Symlink(outside, path); err != nil {
			t.Fatal(err)
		}

		if _, err := Inspect(dir); err == nil {
			t.Fatal("accepted design symlink outside attempt")
		}
	})

	status, err := Inspect(dir)
	if err != nil || status.State != expectedAttemptDirty || !status.RecoveryRequired || status.CompleteVerified {
		t.Fatalf("dirty attempt: %+v %v", status, err)
	}

	if err = Simulate(context.Background(), binary, plan, fixture, output); err == nil ||
		!strings.Contains(err.Error(), "requires recovery") {
		t.Fatalf("dirty root accepted: %v", err)
	}

	entries, err = readAttempts(output)
	if err != nil || len(entries) != 1 {
		t.Fatal("blocked dispatch created a new attempt")
	}

	if _, err = RecoverSimulation(context.Background(), dir); err != nil {
		t.Fatal(err)
	}

	t.Setenv("K8LABS_SIM_TEST_FAIL_CLEANUP", "")

	if err = Simulate(context.Background(), binary, plan, fixture, output); err != nil {
		t.Fatalf("after recovery: %v", err)
	}
}

func TestG03CompiledSyntheticRegressionPublishedOnce(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(t.TempDir(), "suite.test")
	build := exec.Command("go", "test", "-c", "-o", binary, "./experiments/suite")

	build.Dir = root
	if output, e := build.CombinedOutput(); e != nil {
		t.Fatalf("build suite: %v: %s", e, output)
	}

	path, err := AnalyzeSyntheticFactorial(
		context.Background(),
		binary,
		filepath.Join(root, "testdata", "migration", "reference", "synthetic", "linux-injected.json"),
		t.TempDir(),
	)
	if err != nil {
		t.Fatal(err)
	}

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var result synthetic.Result
	if err = json.Unmarshal(raw, &result); err != nil {
		t.Fatal(err)
	}

	regressions := 0

	for _, verdict := range result.Analysis.Verdicts {
		if verdict.Decision == "regression" {
			regressions++
		}
	}

	if !result.Synthetic || regressions != 10 {
		t.Fatalf("expected 10 synthetic regressions, got %d", regressions)
	}

	analysis, err := os.ReadFile(filepath.Join(filepath.Dir(path), "analysis.json"))
	if err != nil || !bytes.Equal(raw, analysis) {
		t.Fatal("published result differs from analysis")
	}
}

func TestCompiledSimulation(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	binary := filepath.Join(t.TempDir(), "suite.test")
	cmd := exec.Command("go", "test", "-c", "-o", binary, "./experiments/suite")

	cmd.Dir = root
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build suite: %v: %s", err, b)
	}

	version, err := exec.Command(binary, "--version").Output()
	if err != nil {
		t.Fatal(err)
	}

	expectedVersion, err := release.JSON()
	if err != nil || !bytes.Equal(version, expectedVersion) {
		t.Fatalf("suite version mismatch: %s %v", version, err)
	}

	badDir := t.TempDir()
	badManifest := release.Current()
	badManifest.Release = "mismatch"
	badDescriptor := evidence.Descriptor{
		Release:   badManifest,
		Version:   "k8labs.simulation/v1",
		Run:       "r",
		Block:     firstBlockID,
		Attempt:   1,
		Directory: badDir,
		Cells: []evidence.Cell{
			{ID: firstProfileID, Profile: "least-allocated"},
			{ID: secondProfileID, Profile: "most-allocated"},
		},
	}

	badPath := filepath.Join(badDir, "descriptor.json")
	if err = evidence.WriteJSON(badPath, badDescriptor); err != nil {
		t.Fatal(err)
	}

	lease, err := os.OpenFile(filepath.Join(badDir, "lease.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = lease.Close() }()

	if err = syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}

	defer func() { _ = syscall.Flock(int(lease.Fd()), syscall.LOCK_UN) }()

	mismatch := exec.Command(
		binary,
		"-test.run=^TestExperiments$",
		"-ginkgo.label-filter=block-b001",
		"-ginkgo.fail-on-empty",
	)
	mismatch.ExtraFiles = []*os.File{lease}

	mismatch.Env = append(os.Environ(), "K8LABS_SIM_DESCRIPTOR="+badPath)

	outputBytes, err := mismatch.CombinedOutput()
	if err == nil || !bytes.Contains(outputBytes, []byte("release or schema mismatch")) {
		t.Fatalf("mismatch not rejected: %v %s", err, outputBytes)
	}

	for _, name := range []string{"p01.started", "p02.started", "fixture-journal.json"} {
		if _, err = os.Stat(filepath.Join(badDir, name)); !os.IsNotExist(err) {
			t.Fatalf("mismatch caused effects: %s", name)
		}
	}

	output := t.TempDir()
	if err = Simulate(context.Background(), binary, filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json"), filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json"), output); err != nil {
		t.Fatal(err)
	}

	dirs, err := readAttempts(output)
	if err != nil || len(dirs) != 1 {
		t.Fatalf("attempt directories: %v %v", dirs, err)
	}

	dir := filepath.Join(output, dirs[0].Name())

	design, err := os.ReadFile(filepath.Join(dir, "design.json"))
	if err != nil {
		t.Fatal(err)
	}

	bound, err := os.ReadFile(filepath.Join(dir, "binding.json"))
	if err != nil {
		t.Fatal(err)
	}

	var saved binding.Binding
	if err = json.Unmarshal(bound, &saved); err != nil {
		t.Fatal(err)
	}

	_, digest, err := binding.Freeze(saved)
	if err != nil {
		t.Fatal(err)
	}

	rawAttempt, err := os.ReadFile(filepath.Join(dir, "attempt.json"))
	if err != nil {
		t.Fatal(err)
	}

	var a attempt.Attempt
	if err = json.Unmarshal(rawAttempt, &a); err != nil {
		t.Fatal(err)
	}

	if err = attempt.Validate(a, []string{firstProfileID, secondProfileID}); err != nil ||
		a.State != expectedAttemptComplete ||
		a.DesignDigest != evidence.Hash(design) ||
		a.BindingDigest != digest {
		t.Fatalf("invalid attempt: %+v %v", a, err)
	}

	records, dirty, err := (ownership.Store{Path: filepath.Join(dir, "fixture-journal.json")}).Read()
	if err != nil || dirty || len(records) != 2 {
		t.Fatalf("invalid cleanup journal: %+v %v", records, err)
	}

	inspection, err := Inspect(dir)
	if err != nil || !inspection.CompleteVerified || !inspection.Synthetic || inspection.ResumeEligible ||
		inspection.VerdictAllowed {
		t.Fatalf("invalid inspection: %+v %v", inspection, err)
	}

	for _, id := range []string{firstProfileID, secondProfileID} {
		b, err := os.ReadFile(filepath.Join(output, dirs[0].Name(), id+".json"))
		if err != nil {
			t.Fatal(err)
		}

		var m evidence.Manifest
		if err = json.Unmarshal(b, &m); err != nil {
			t.Fatal(err)
		}

		var r struct {
			Bound     int               `json:"bound"`
			Rejected  int               `json:"rejected"`
			Latencies []json.RawMessage `json:"latencies"`
		}
		if err = json.Unmarshal(m.Result, &r); err != nil || r.Bound != 12 || r.Rejected != 3 || len(r.Latencies) != 12 {
			t.Fatalf("unexpected placement result: %s (%v)", m.Result, err)
		}
	}
}

func TestReportRejectsInvalidExecutions(t *testing.T) {
	good := `[{"SuiteSucceeded":true,"SuiteConfig":{"DryRun":false},"SpecReports":[{"State":"passed","NumAttempts":1,"LeafNodeText":"simulated block b001","LeafNodeLabels":["block-b001"],"ReportEntries":[{"Name":"descriptor","Value":{"AsJSON":"\"digest\""}}]}]}]`
	if err := validateReport([]byte(good), "digest"); err != nil {
		t.Fatal(err)
	}

	tests := map[string]string{
		"dry run":          strings.Replace(good, `"DryRun":false`, `"DryRun":true`, 1),
		"skipped":          strings.Replace(good, `"passed"`, `"skipped"`, 1),
		"retried":          strings.Replace(good, `"NumAttempts":1`, `"NumAttempts":2`, 1),
		"wrong block":      strings.Replace(good, `"block-b001"`, `"block-other"`, 1),
		"stale descriptor": strings.Replace(good, `digest`, `stale`, 1),
		"empty suite":      `[]`,
		"malformed":        `[`,
		"extra leaf":       strings.Replace(good, `"SpecReports":[`, `"SpecReports":[{},`, 1),
	}
	for name, report := range tests {
		t.Run(name, func(t *testing.T) {
			if err := validateReport([]byte(report), "digest"); err == nil {
				t.Fatal("accepted invalid report")
			}
		})
	}
}

func TestManifestChecks(t *testing.T) {
	cell := evidence.Cell{ID: firstProfileID, Profile: "least-allocated"}
	d := evidence.Descriptor{Run: "r", Block: firstBlockID, Attempt: 1, DesignHash: "design", FixtureHash: "fixture"}
	result := validPlacementResult(t)

	m := evidence.Manifest{
		Version:         simulatedCellSchemaV1,
		Run:             d.Run,
		Block:           d.Block,
		Attempt:         1,
		Cell:            cell,
		DesignHash:      d.DesignHash,
		FixtureHash:     d.FixtureHash,
		ResultHash:      evidence.Hash(result),
		Simulated:       true,
		CleanupVerified: true,
		Result:          result,
	}
	if err := validateManifest(m, d, cell); err != nil {
		t.Fatalf("valid slower result must pass: %v", err)
	}

	for _, mutate := range []func(*evidence.Manifest){func(m *evidence.Manifest) { m.CleanupVerified = false }, func(m *evidence.Manifest) { m.ResultHash = "bad" }, func(m *evidence.Manifest) { m.Attempt++ }, func(m *evidence.Manifest) { m.Result = json.RawMessage(`{}`); m.ResultHash = evidence.Hash(m.Result) }} {
		bad := m
		mutate(&bad)

		if err := validateManifest(bad, d, cell); err == nil {
			t.Fatal("accepted invalid evidence")
		}
	}
}

func TestSupervisorCancellationAndEmptyOutput(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	plan := filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json")
	fixture := filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json")

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("K8LABS_TEST_FAULT", "NO_REPORT")

	err = Simulate(context.Background(), exe, plan, fixture, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "report.json") {
		t.Fatalf("missing report not rejected: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err = Simulate(ctx, exe, plan, fixture, t.TempDir()); err == nil {
		t.Fatal("accepted canceled run")
	}
}

func TestG04CancellationFencesChildProcessGroup(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}

	dir := t.TempDir()
	script := filepath.Join(dir, "child")
	started := filepath.Join(dir, "started")
	late := filepath.Join(dir, "late")

	manifest, err := release.JSON()
	if err != nil {
		t.Fatal(err)
	}

	content := "#!/bin/sh\nif [ \"$1\" = \"--version\" ]; then printf '%s' \"$TEST_RELEASE_JSON\"; exit 0; fi\ntouch \"$K8LABS_TEST_STARTED\"\n(sleep 0.5; touch \"$K8LABS_TEST_LATE\") &\nwait\n"
	if err = os.WriteFile(script, []byte(content), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("K8LABS_TEST_STARTED", started)
	t.Setenv("K8LABS_TEST_LATE", late)
	t.Setenv("TEST_RELEASE_JSON", string(manifest))

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- Simulate(ctx, script, filepath.Join(root, "testdata", "migration", "proposed", "placement-design.json"), filepath.Join(root, "testdata", "migration", "reference", "findings", "placement.json"), t.TempDir())
	}()

	deadline := time.Now().Add(5 * time.Second)

	for {
		if _, err = os.Stat(started); err == nil {
			break
		}

		if time.Now().After(deadline) {
			cancel()

			if err := <-done; err != nil {
				t.Logf("simulation stopped before process start: %v", err)
			}

			t.Fatal("measurement process never started")
		}

		time.Sleep(10 * time.Millisecond)
	}

	cancel()

	if err = <-done; err == nil {
		t.Fatal("accepted cancellation")
	}

	time.Sleep(700 * time.Millisecond)

	if _, err = os.Stat(late); !os.IsNotExist(err) {
		t.Fatalf("child escaped cancellation: %v", err)
	}
}

func TestG01RejectsSkippedSelection(t *testing.T) {
	report := `[{"SuiteSucceeded":true,"SpecReports":[{"State":"skipped","NumAttempts":1,"LeafNodeText":"simulated block b001","LeafNodeLabels":["block-b001"],"ReportEntries":[{"Name":"descriptor","Value":{"AsJSON":"\"d\""}}]}]}]`
	if validateReport([]byte(report), "d") == nil {
		t.Fatal("skip accepted")
	}
}

func TestG02RejectsFailedCleanup(t *testing.T) {
	cell := evidence.Cell{ID: firstProfileID}
	d := evidence.Descriptor{Run: "r", Block: firstBlockID, Attempt: 1}
	raw := validPlacementResult(t)

	m := evidence.Manifest{
		Version:         simulatedCellSchemaV1,
		Run:             "r",
		Block:           firstBlockID,
		Attempt:         1,
		Cell:            cell,
		Simulated:       true,
		CleanupVerified: true,
		Result:          raw,
		ResultHash:      evidence.Hash(raw),
	}
	if err := validateManifest(m, d, cell); err != nil {
		t.Fatal(err)
	}

	m.CleanupVerified = false
	if validateManifest(m, d, cell) == nil {
		t.Fatal("failed cleanup accepted")
	}
}

func TestG03AcceptsSlowMeasurement(t *testing.T) {
	cell := evidence.Cell{ID: firstProfileID}
	d := evidence.Descriptor{Run: "r", Block: firstBlockID, Attempt: 1}
	raw := validPlacementResult(t)

	m := evidence.Manifest{
		Version:         simulatedCellSchemaV1,
		Run:             "r",
		Block:           firstBlockID,
		Attempt:         1,
		Cell:            cell,
		Simulated:       true,
		CleanupVerified: true,
		Result:          raw,
		ResultHash:      evidence.Hash(raw),
	}
	if err := validateManifest(m, d, cell); err != nil {
		t.Fatal(err)
	}
}

func TestG05RejectsRetry(t *testing.T) {
	report := `[{"SuiteSucceeded":true,"SpecReports":[{"State":"passed","NumAttempts":2,"LeafNodeText":"simulated block b001","LeafNodeLabels":["block-b001"],"ReportEntries":[{"Name":"descriptor","Value":{"AsJSON":"\"d\""}}]}]}]`
	if validateReport([]byte(report), "d") == nil {
		t.Fatal("retry accepted")
	}
}

func TestG06RejectsStaleReport(t *testing.T) {
	report := `[{"SuiteSucceeded":true,"SpecReports":[{"State":"passed","NumAttempts":1,"LeafNodeText":"simulated block b001","LeafNodeLabels":["block-b001"],"ReportEntries":[{"Name":"descriptor","Value":{"AsJSON":"\"old\""}}]}]}]`
	if validateReport([]byte(report), "new") == nil {
		t.Fatal("stale report accepted")
	}
}
