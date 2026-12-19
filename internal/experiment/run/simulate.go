// Package run supervises simulated experiment blocks.
package run

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/attempt"
	"github.com/moeryomenko/k8labs/internal/experiment/binding"
	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/placement"
	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/release"
)

// Simulate runs the compiled suite in an isolated, fresh attempt directory.
func Simulate(ctx context.Context, suitePath, planPath, fixturePath, outputDir string) (resultErr error) {
	plan, err := os.ReadFile(planPath) // #nosec G703 -- The caller selects the input plan path.
	if err != nil {
		return err
	}
	var design evidence.Design
	if err := json.Unmarshal(plan, &design); err != nil {
		return err
	}
	if invalidSimulationDesign(&design) {
		return fmt.Errorf("unsupported simulation design")
	}
	fixture, err := os.ReadFile(fixturePath) // #nosec G703 -- The caller selects the input fixture path.
	if err != nil {
		return err
	}
	suitePath, err = filepath.Abs(suitePath)
	if err != nil {
		return err
	}
	if err := CheckSuiteRelease(ctx, suitePath); err != nil {
		return err
	}
	sim, err := placement.PrepareSimulation(fixture)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(outputDir, 0o700); err != nil { // #nosec G703 -- The caller selects the output directory.
		return err
	}
	outputDir, err = filepath.Abs(outputDir)
	if err != nil {
		return err
	}
	rootLock, err := lockRoot(outputDir)
	if err != nil {
		return err
	}
	defer unlockRoot(rootLock)
	resourceLease, err := acquireSyntheticLease(ctx, outputDir)
	if err != nil {
		return err
	}
	defer resourceLease.Release()
	if err := checkRootRecovery(outputDir); err != nil {
		return err
	}
	dir, err := os.MkdirTemp(outputDir, "attempt-")
	if err != nil {
		return err
	}
	dir, err = filepath.Abs(dir)
	if err != nil {
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	fixtureCopy := filepath.Join(dir, "fixture.json")
	if err := evidence.WriteBytes(fixtureCopy, fixture); err != nil {
		return err
	}
	d := evidence.Descriptor{
		Release:     release.Current(),
		Version:     "k8labs.simulation/v1",
		Run:         filepath.Base(dir),
		Block:       firstBlockID,
		Attempt:     1,
		DesignHash:  evidence.Hash(plan),
		FixtureHash: evidence.Hash(fixture),
		Fixture:     fixtureCopy,
		Directory:   dir,
		Cells:       design.Blocks[0].Cells,
	}
	if err := evidence.WriteBytes(filepath.Join(dir, "design.json"), plan); err != nil {
		return err
	}
	frozen := binding.Simulated(d.DesignHash, d.FixtureHash, sim.Workers)
	bound, bindingHash, err := binding.Freeze(frozen)
	if err != nil {
		return err
	}
	if err := evidence.WriteBytes(filepath.Join(dir, "binding.json"), bound); err != nil {
		return err
	}
	current := attempt.Attempt{
		Format:        "k8labs.attempt/v1",
		RunID:         d.Run,
		BlockID:       d.Block,
		AttemptID:     fmt.Sprint(d.Attempt),
		DesignDigest:  d.DesignHash,
		BindingDigest: bindingHash,
		State:         "started",
		Cells:         []attempt.Cell{},
	}
	if err := attempt.Validate(current, []string{firstProfileID, secondProfileID}); err != nil {
		return err
	}
	initialAttempt, err := json.Marshal(current)
	if err != nil {
		return err
	}
	initialAttempt = append(initialAttempt, 10)
	if err := evidence.WriteBytes(filepath.Join(dir, "attempt.json"), initialAttempt); err != nil {
		return err
	}
	desc := filepath.Join(dir, "descriptor.json")
	if err := evidence.WriteJSON(desc, d); err != nil {
		return err
	}
	lease, err := root.OpenFile("lease.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer func() { _ = lease.Close() }()
	if err := syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(lease.Fd()), syscall.LOCK_UN) }()
	defer func() {
		if resultErr == nil {
			return
		}
		store := ownership.Store{Path: filepath.Join(dir, "fixture-journal.json")}
		_, dirty, readErr := store.Read()
		if readErr != nil || !dirty {
			return
		}
		current.State = statusDirty
		current.CleanupVerified = false
		if writeErr := evidence.WriteJSON(filepath.Join(dir, "attempt.json"), current); writeErr != nil {
			resultErr = errors.Join(resultErr, fmt.Errorf("persist dirty attempt: %w", writeErr))
		}
	}()
	descriptorBytes, err := root.ReadFile("descriptor.json")
	if err != nil {
		return err
	}
	descriptorHash := evidence.Hash(descriptorBytes)
	ctx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()
	report := filepath.Join(dir, "report.json")
	cmd := exec.CommandContext(
		ctx,
		suitePath,
		"-test.run=^TestExperiments$",
		"-test.timeout=145s",
		"-ginkgo.fail-on-empty",
		"-ginkgo.label-filter=block-b001",
		"-ginkgo.json-report="+report,
		"-ginkgo.junit-report="+filepath.Join(dir, "junit.xml"),
		"-ginkgo.timeout=140s",
	) // #nosec G204 G702 -- The caller selects the suite executable and arguments are passed without a shell.
	cmd.ExtraFiles = append([]*os.File{lease}, resourceLease.Files()...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second
	cmd.Env = append(os.Environ(), "K8LABS_SIM_DESCRIPTOR="+desc)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("suite failed: %w: %s", err, out)
	}
	b, err := root.ReadFile("report.json")
	if err != nil {
		return err
	}
	if err := validateReport(b, descriptorHash); err != nil {
		return err
	}
	for _, cell := range d.Cells {
		marker, markerErr := root.ReadFile(cell.ID + ".started")
		expected, expectedErr := evidence.StartDescriptor(d, cell)
		if markerErr != nil || expectedErr != nil || !bytes.Equal(marker, expected) {
			return fmt.Errorf("missing start marker %s", cell.ID)
		}
		var m evidence.Manifest
		b, err = root.ReadFile(cell.ID + ".json")
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &m); err != nil {
			return err
		}
		if err := validateManifest(m, d, cell); err != nil {
			return err
		}
		if err := evidence.ValidatePlacementForFixture(m.Result, fixture); err != nil {
			return err
		}
	}
	actual, err := root.ReadFile("design.json")
	if err != nil || !bytes.Equal(actual, plan) {
		return fmt.Errorf("design artifact changed")
	}
	actual, err = root.ReadFile("binding.json")
	if err != nil || !bytes.Equal(actual, bound) {
		return fmt.Errorf("binding artifact changed")
	}
	actual, err = root.ReadFile("attempt.json")
	if err != nil || !bytes.Equal(actual, initialAttempt) {
		return fmt.Errorf("attempt artifact changed")
	}
	journal := ownership.Store{Path: filepath.Join(dir, "fixture-journal.json")}
	if err := verifyCleanupJournal(&d, journal); err != nil {
		return err
	}
	current.State = statusComplete
	current.CleanupVerified = true
	current.Cells = []attempt.Cell{
		{ID: firstProfileID, AttemptID: current.AttemptID, State: statusComplete},
		{ID: secondProfileID, AttemptID: current.AttemptID, State: statusComplete},
	}
	if err := attempt.Validate(current, []string{firstProfileID, secondProfileID}); err != nil {
		return err
	}
	if err := evidence.WriteJSON(filepath.Join(dir, "attempt.json"), current); err != nil {
		return err
	}
	return nil
}

func verifyCleanupJournal(d *evidence.Descriptor, journal ownership.Store) error {
	records, dirty, err := journal.Read()
	if err != nil || dirty || len(records) != 2 {
		return fmt.Errorf("cleanup journal invalid")
	}
	for i := range records {
		r := &records[i]
		if r.Key != d.Cells[i].ID || r.Action != simulatedProfileLabel || r.Cleanup != "verified" ||
			r.Owner.Installation != modeSimulated {
			return fmt.Errorf("fixture cleanup not verified")
		}
	}
	return nil
}

func invalidSimulationDesign(design *evidence.Design) bool {
	return design.Format != "k8labs.design/v1" || design.Case != "kube-sched/capacity" || design.Revision != 2 ||
		design.Phase != "smoke" ||
		design.Analysis.AllowVerdict ||
		len(design.Blocks) != 1 ||
		design.Blocks[0].ID != firstBlockID ||
		len(design.Blocks[0].Cells) != 2 ||
		design.Blocks[0].Cells[0] != (evidence.Cell{ID: firstProfileID, Profile: "least-allocated"}) ||
		design.Blocks[0].Cells[1] != (evidence.Cell{ID: secondProfileID, Profile: "most-allocated"})
}

func validateManifest(m evidence.Manifest, d evidence.Descriptor, cell evidence.Cell) error {
	if mismatchedManifest(m, d, cell) || m.ResultHash != evidence.Hash(m.Result) || !json.Valid(m.Result) {
		return fmt.Errorf("invalid cell manifest %s", cell.ID)
	}
	return evidence.ValidatePlacement(m.Result)
}

func mismatchedManifest(m evidence.Manifest, d evidence.Descriptor, cell evidence.Cell) bool {
	return m.Version != simulatedCellSchemaV1 || m.Run != d.Run || m.Block != d.Block || m.Attempt != d.Attempt ||
		m.Cell != cell ||
		m.DesignHash != d.DesignHash ||
		m.FixtureHash != d.FixtureHash ||
		!m.Simulated ||
		!m.CleanupVerified ||
		len(m.Result) == 0
}

// validateReport accepts exactly one executed leaf and binds it to this handoff.
func validateReport(b []byte, digest string) error {
	return validateLabeledReport(b, digest, "simulated block b001", "block-b001")
}

func validateLabeledReport(b []byte, digest, leaf, label string) error {
	var reports []struct {
		SuiteSucceeded bool
		SuiteConfig    struct{ DryRun bool }
		SpecReports    []struct {
			State          string
			NumAttempts    int
			LeafNodeText   string
			LeafNodeLabels []string
			ReportEntries  []struct {
				Name  string
				Value struct{ AsJSON string }
			}
		}
	}
	if err := json.Unmarshal(b, &reports); err != nil {
		return err
	}
	if len(reports) != 1 || !reports[0].SuiteSucceeded || reports[0].SuiteConfig.DryRun {
		return fmt.Errorf("invalid suite report")
	}
	var selected, matches int
	for i, candidate := range reports[0].SpecReports {
		if candidate.LeafNodeText == leaf {
			selected = i
			matches++
			continue
		}
		other := (leaf == "simulated block b001" && candidate.LeafNodeText == "synthetic factorial analysis") ||
			(leaf == "synthetic factorial analysis" && candidate.LeafNodeText == "simulated block b001")
		if !other || candidate.State != "skipped" || candidate.NumAttempts != 0 {
			return fmt.Errorf("invalid suite report")
		}
	}
	if matches != 1 || len(reports[0].SpecReports) > 2 {
		return fmt.Errorf("invalid suite report")
	}
	s := reports[0].SpecReports[selected]
	if s.State != "passed" || s.NumAttempts != 1 || s.LeafNodeText != leaf {
		return fmt.Errorf("invalid block report")
	}
	found := false
	for _, gotLabel := range s.LeafNodeLabels {
		if gotLabel == label {
			found = true
		}
	}
	if !found {
		return fmt.Errorf("missing block label")
	}
	count := 0
	for _, entry := range s.ReportEntries {
		if entry.Name == "descriptor" {
			var value string
			if err := json.Unmarshal([]byte(entry.Value.AsJSON), &value); err != nil || value != digest {
				return fmt.Errorf("report descriptor mismatch")
			}
			count++
		}
	}
	if count != 1 {
		return fmt.Errorf("missing or duplicate descriptor entry")
	}
	return nil
}
