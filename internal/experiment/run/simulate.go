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
	plan, design, err := readSimulationPlan(planPath)
	if err != nil {
		return err
	}

	fixture, err := readSimulationFixture(fixturePath)
	if err != nil {
		return err
	}

	prep, err := prepareSimulation(ctx, suitePath, outputDir, fixture)
	defer prep.close()

	if err != nil {
		return err
	}

	artifacts, err := createSimulationArtifacts(prep.dir, prep.root, plan, fixture, design, prep.sim)
	if err != nil {
		return err
	}

	lease, err := acquireAttemptLease(prep.root)
	if err != nil {
		return err
	}
	defer releaseAttemptLease(lease)

	current := artifacts.initial
	defer func() { resultErr = persistDirtyAttempt(resultErr, prep.dir, current) }()

	descriptorHash, err := readDescriptorHash(prep.root)
	if err != nil {
		return err
	}

	phaseCtx, cancel := context.WithTimeout(ctx, 150*time.Second)
	defer cancel()

	if err := runSyntheticAttempt(phaseCtx, prep, artifacts, lease, fixture, descriptorHash); err != nil {
		return err
	}

	if err := finalizeSimulatedAttempt(prep.dir, &current); err != nil {
		return err
	}

	return nil
}

type simulationPrep struct {
	suitePath     string
	sim           placement.Simulation
	rootLock      *os.File
	resourceLease *ownership.Lease
	dir           string
	root          *os.Root
}

type simulationArtifacts struct {
	descriptor     evidence.Descriptor
	bound          []byte
	initialAttempt []byte
	initial        attempt.Attempt
	plan           []byte
	descPath       string
}

func readSimulationPlan(planPath string) (plan []byte, design evidence.Design, err error) {
	plan, err = os.ReadFile(planPath) // #nosec G703 -- The caller selects the input plan path.
	if err != nil {
		return nil, evidence.Design{}, err
	}

	if err := json.Unmarshal(plan, &design); err != nil {
		return nil, evidence.Design{}, err
	}

	if invalidSimulationDesign(&design) {
		return nil, evidence.Design{}, fmt.Errorf("unsupported simulation design")
	}

	return plan, design, nil
}

func readSimulationFixture(fixturePath string) ([]byte, error) {
	fixture, err := os.ReadFile(fixturePath) // #nosec G703 -- The caller selects the input fixture path.
	if err != nil {
		return nil, err
	}

	return fixture, nil
}

func prepareSimulation(
	ctx context.Context,
	suitePath, outputDir string,
	fixture []byte,
) (prep simulationPrep, err error) {
	if err := prepareSimulationSuite(ctx, suitePath, fixture, &prep); err != nil {
		return prep, err
	}

	if err := prepareSimulationRoot(ctx, outputDir, &prep); err != nil {
		return prep, err
	}

	return prep, nil
}

func prepareSimulationSuite(ctx context.Context, suitePath string, fixture []byte, prep *simulationPrep) error {
	abs, err := filepath.Abs(suitePath)
	if err != nil {
		return err
	}

	if err := CheckSuiteRelease(ctx, abs); err != nil {
		return err
	}

	sim, err := placement.PrepareSimulation(fixture)
	if err != nil {
		return err
	}

	prep.suitePath = abs
	prep.sim = sim

	return nil
}

func prepareSimulationRoot(ctx context.Context, outputDir string, prep *simulationPrep) error {
	if err := os.MkdirAll(outputDir, 0o700); err != nil { // #nosec G703 -- The caller selects the output directory.
		return err
	}

	outputDir, err := filepath.Abs(outputDir)
	if err != nil {
		return err
	}

	rootLock, err := lockRoot(outputDir)
	if err != nil {
		return err
	}

	prep.rootLock = rootLock

	resourceLease, err := acquireSyntheticLease(ctx, outputDir)
	if err != nil {
		return err
	}

	prep.resourceLease = resourceLease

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

	prep.dir = dir
	prep.root = root

	return nil
}

func (p simulationPrep) close() {
	if p.root != nil {
		_ = p.root.Close()
	}

	if p.resourceLease != nil {
		p.resourceLease.Release()
	}

	if p.rootLock != nil {
		unlockRoot(p.rootLock)
	}
}

func createSimulationArtifacts(
	dir string,
	root *os.Root,
	plan, fixture []byte,
	design evidence.Design,
	sim placement.Simulation,
) (artifacts simulationArtifacts, err error) {
	fixtureCopy := filepath.Join(dir, "fixture.json")
	if err := evidence.WriteBytes(fixtureCopy, fixture); err != nil {
		return artifacts, err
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
		return artifacts, err
	}

	frozen := binding.Simulated(d.DesignHash, d.FixtureHash, sim.Workers)

	bound, bindingHash, err := binding.Freeze(frozen)
	if err != nil {
		return artifacts, err
	}

	if err := evidence.WriteBytes(filepath.Join(dir, "binding.json"), bound); err != nil {
		return artifacts, err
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
		return artifacts, err
	}

	initialAttempt, err := json.Marshal(current)
	if err != nil {
		return artifacts, err
	}

	initialAttempt = append(initialAttempt, 10)
	if err := evidence.WriteBytes(filepath.Join(dir, "attempt.json"), initialAttempt); err != nil {
		return artifacts, err
	}

	descPath := filepath.Join(dir, "descriptor.json")
	if err := evidence.WriteJSON(descPath, d); err != nil {
		return artifacts, err
	}

	return simulationArtifacts{
		descriptor:     d,
		bound:          bound,
		initialAttempt: initialAttempt,
		initial:        current,
		plan:           plan,
		descPath:       descPath,
	}, nil
}

func acquireAttemptLease(root *os.Root) (*os.File, error) {
	lease, err := root.OpenFile("lease.lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}

	if err := syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = lease.Close()
		return nil, err
	}

	return lease, nil
}

func releaseAttemptLease(lease *os.File) {
	_ = syscall.Flock(int(lease.Fd()), syscall.LOCK_UN)
	_ = lease.Close()
}

func persistDirtyAttempt(resultErr error, dir string, current attempt.Attempt) error {
	if resultErr == nil {
		return nil
	}

	store := ownership.Store{Path: filepath.Join(dir, "fixture-journal.json")}

	_, dirty, readErr := store.Read()
	if readErr != nil || !dirty {
		return resultErr
	}

	current.State = statusDirty

	current.CleanupVerified = false
	if writeErr := evidence.WriteJSON(filepath.Join(dir, "attempt.json"), current); writeErr != nil {
		return errors.Join(resultErr, fmt.Errorf("persist dirty attempt: %w", writeErr))
	}

	return resultErr
}

func readDescriptorHash(root *os.Root) (string, error) {
	descriptorBytes, err := root.ReadFile("descriptor.json")
	if err != nil {
		return "", err
	}

	return evidence.Hash(descriptorBytes), nil
}

func runSyntheticAttempt(
	ctx context.Context,
	prep simulationPrep,
	artifacts simulationArtifacts,
	lease *os.File,
	fixture []byte,
	descriptorHash string,
) error {
	if err := runSimulatedSuite(ctx, prep.suitePath, prep.dir, artifacts.descPath, lease, prep.resourceLease); err != nil {
		return err
	}

	if err := verifySimulatedAttempt(prep.root, descriptorHash, artifacts, fixture); err != nil {
		return err
	}

	journal := ownership.Store{Path: filepath.Join(prep.dir, "fixture-journal.json")}

	return verifyCleanupJournal(&artifacts.descriptor, journal)
}

func runSimulatedSuite(
	ctx context.Context,
	suitePath, dir, descPath string,
	lease *os.File,
	resourceLease *ownership.Lease,
) error {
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

	cmd.Env = append(os.Environ(), "K8LABS_SIM_DESCRIPTOR="+descPath)

	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("suite failed: %w: %s", err, out)
	}

	return nil
}

func verifySimulatedAttempt(
	root *os.Root,
	descriptorHash string,
	artifacts simulationArtifacts,
	fixture []byte,
) error {
	b, err := root.ReadFile("report.json")
	if err != nil {
		return err
	}

	if err := validateReport(b, descriptorHash); err != nil {
		return err
	}

	if err := verifyCellManifests(root, artifacts.descriptor, fixture); err != nil {
		return err
	}

	return verifyAttemptArtifacts(root, artifacts)
}

func verifyCellManifests(root *os.Root, d evidence.Descriptor, fixture []byte) error {
	for _, cell := range d.Cells {
		marker, markerErr := root.ReadFile(cell.ID + ".started")

		expected, expectedErr := evidence.StartDescriptor(d, cell)
		if markerErr != nil || expectedErr != nil || !bytes.Equal(marker, expected) {
			return fmt.Errorf("missing start marker %s", cell.ID)
		}

		var m evidence.Manifest

		b, err := root.ReadFile(cell.ID + ".json")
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

	return nil
}

func verifyAttemptArtifacts(root *os.Root, artifacts simulationArtifacts) error {
	actual, err := root.ReadFile("design.json")
	if err != nil || !bytes.Equal(actual, artifacts.plan) {
		return fmt.Errorf("design artifact changed")
	}

	actual, err = root.ReadFile("binding.json")
	if err != nil || !bytes.Equal(actual, artifacts.bound) {
		return fmt.Errorf("binding artifact changed")
	}

	actual, err = root.ReadFile("attempt.json")
	if err != nil || !bytes.Equal(actual, artifacts.initialAttempt) {
		return fmt.Errorf("attempt artifact changed")
	}

	return nil
}

func finalizeSimulatedAttempt(dir string, current *attempt.Attempt) error {
	current.State = statusComplete
	current.CleanupVerified = true

	current.Cells = []attempt.Cell{
		{ID: firstProfileID, AttemptID: current.AttemptID, State: statusComplete},
		{ID: secondProfileID, AttemptID: current.AttemptID, State: statusComplete},
	}
	if err := attempt.Validate(*current, []string{firstProfileID, secondProfileID}); err != nil {
		return err
	}

	return evidence.WriteJSON(filepath.Join(dir, "attempt.json"), *current)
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

type labeledReport struct {
	SuiteSucceeded bool
	SuiteConfig    struct{ DryRun bool }
	SpecReports    []labeledSpecReport
}

type labeledSpecReport struct {
	State          string
	NumAttempts    int
	LeafNodeText   string
	LeafNodeLabels []string
	ReportEntries  []labeledReportEntry
}

type labeledReportEntry struct {
	Name  string
	Value struct{ AsJSON string }
}

func validateLabeledReport(b []byte, digest, leaf, label string) error {
	var reports []labeledReport
	if err := json.Unmarshal(b, &reports); err != nil {
		return err
	}

	if len(reports) != 1 || !reports[0].SuiteSucceeded || reports[0].SuiteConfig.DryRun {
		return fmt.Errorf("invalid suite report")
	}

	selected, err := selectLabeledSpec(reports[0].SpecReports, leaf)
	if err != nil {
		return err
	}

	selectedSpec := reports[0].SpecReports[selected]
	if err := validateSelectedSpec(selectedSpec, leaf, label); err != nil {
		return err
	}

	return validateDescriptorEntry(selectedSpec.ReportEntries, digest)
}

func selectLabeledSpec(specs []labeledSpecReport, leaf string) (int, error) {
	var selected, matches int

	for i, candidate := range specs {
		if candidate.LeafNodeText == leaf {
			selected = i
			matches++

			continue
		}

		other := isOtherLabeledLeaf(leaf, candidate.LeafNodeText)
		if !other || candidate.State != "skipped" || candidate.NumAttempts != 0 {
			return 0, fmt.Errorf("invalid suite report")
		}
	}

	if matches != 1 || len(specs) > 2 {
		return 0, fmt.Errorf("invalid suite report")
	}

	return selected, nil
}

func isOtherLabeledLeaf(leaf, candidate string) bool {
	return (leaf == "simulated block b001" && candidate == "synthetic factorial analysis") ||
		(leaf == "synthetic factorial analysis" && candidate == "simulated block b001")
}

func validateSelectedSpec(s labeledSpecReport, leaf, label string) error {
	if s.State != "passed" || s.NumAttempts != 1 || s.LeafNodeText != leaf {
		return fmt.Errorf("invalid block report")
	}

	if !hasLabeledLeaf(s.LeafNodeLabels, label) {
		return fmt.Errorf("missing block label")
	}

	return nil
}

func hasLabeledLeaf(labels []string, label string) bool {
	for _, gotLabel := range labels {
		if gotLabel == label {
			return true
		}
	}

	return false
}

func validateDescriptorEntry(entries []labeledReportEntry, digest string) error {
	count := 0

	for _, entry := range entries {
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
