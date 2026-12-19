package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/experiment/evidence"
	"github.com/moeryomenko/k8labs/internal/experiment/synthetic"
	"github.com/moeryomenko/k8labs/internal/release"
)

// AnalyzeSyntheticFactorial runs one compiled Ginkgo leaf and publishes only
// after its report and analysis match the independently computed result.
func AnalyzeSyntheticFactorial(ctx context.Context, suitePath, fixturePath, outputDir string) (string, error) {
	fixture, err := os.ReadFile(fixturePath)
	if err != nil {
		return "", err
	}

	want, err := synthetic.Analyze(fixture, evidence.Hash(fixture))
	if err != nil {
		return "", err
	}

	suitePath, err = filepath.Abs(suitePath)
	if err != nil {
		return "", err
	}

	if err := CheckSuiteRelease(ctx, suitePath); err != nil {
		return "", err
	}

	outputDir, err = prepareAnalysisOutput(outputDir)
	if err != nil {
		return "", err
	}

	lock, err := lockRoot(outputDir)
	if err != nil {
		return "", err
	}
	defer unlockRoot(lock)

	if err := checkRootRecovery(outputDir); err != nil {
		return "", err
	}

	return runSyntheticAnalysis(ctx, suitePath, outputDir, fixture, want)
}

func prepareAnalysisOutput(dir string) (string, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}

	return filepath.Abs(dir)
}

func runSyntheticAnalysis(ctx context.Context, suitePath, outputDir string, fixture []byte, want any) (string, error) {
	dir, err := os.MkdirTemp(outputDir, "analysis-")
	if err != nil {
		return "", err
	}

	descPath, desc, err := writeAnalysisSetup(dir, fixture)
	if err != nil {
		return "", err
	}

	lease, err := os.OpenFile(filepath.Join(dir, "lease.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return "", err
	}

	defer func() { _ = lease.Close() }()

	if err := syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return "", err
	}

	defer func() { _ = syscall.Flock(int(lease.Fd()), syscall.LOCK_UN) }()

	return runAnalysisSuite(ctx, suitePath, dir, descPath, desc, lease, want)
}

func writeAnalysisSetup(dir string, fixture []byte) (descPath string, desc []byte, err error) {
	fixtureCopy := filepath.Join(dir, "fixture.json")
	if err := evidence.WriteNewBytes(fixtureCopy, fixture); err != nil {
		return "", nil, err
	}

	d := synthetic.Descriptor{
		Format:      "k8labs.synthetic-factorial-descriptor/v1",
		Release:     release.Current(),
		Directory:   dir,
		Fixture:     fixtureCopy,
		FixtureHash: evidence.Hash(fixture),
	}

	desc, err = json.Marshal(d)
	if err != nil {
		return "", nil, err
	}

	desc = append(desc, 10)

	descPath = filepath.Join(dir, "descriptor.json")
	if err := evidence.WriteNewBytes(descPath, desc); err != nil {
		return "", nil, err
	}

	return descPath, desc, nil
}

func runAnalysisSuite(
	ctx context.Context,
	suitePath, dir, descPath string,
	desc []byte,
	lease *os.File,
	want any,
) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 40*time.Second)
	defer cancel()

	reportPath := filepath.Join(dir, "report.json")
	if err := runSyntheticSuite(ctx, suitePath, reportPath, descPath, lease); err != nil {
		return "", err
	}

	report, err := os.ReadFile(reportPath)
	if err != nil {
		return "", err
	}

	if err := validateLabeledReport(report, evidence.Hash(desc), "synthetic factorial analysis", "synthetic-factorial"); err != nil {
		return "", err
	}

	return verifyAndPublishAnalysis(dir, desc, want)
}

func runSyntheticSuite(ctx context.Context, suitePath, reportPath, descPath string, lease *os.File) error {
	cmd := exec.CommandContext(
		ctx,
		suitePath,
		"-test.run=^TestExperiments$",
		"-test.timeout=35s",
		"-ginkgo.fail-on-empty",
		"-ginkgo.label-filter=synthetic-factorial",
		"-ginkgo.json-report="+reportPath,
		"-ginkgo.timeout=30s",
	) // #nosec G204 G702 -- The caller selects the suite executable and arguments are passed without a shell.
	cmd.ExtraFiles = []*os.File{lease}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 5 * time.Second

	cmd.Env = append(os.Environ(), "K8LABS_SIM_DESCRIPTOR="+descPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("suite failed: %w: %s", err, out)
	}

	return nil
}

func verifyAndPublishAnalysis(dir string, desc []byte, want any) (string, error) {
	started, err := os.ReadFile(filepath.Join(dir, "analysis.started"))
	if err != nil || !bytes.Equal(started, desc) {
		return "", fmt.Errorf("analysis start marker mismatch")
	}

	actual, err := os.ReadFile(filepath.Join(dir, "analysis.json"))
	if err != nil {
		return "", err
	}

	expected, err := json.Marshal(want)
	if err != nil {
		return "", err
	}

	expected = append(expected, 10)
	if !bytes.Equal(actual, expected) {
		return "", fmt.Errorf("synthetic analysis mismatch")
	}

	resultPath := filepath.Join(dir, "published.json")
	if err := evidence.WriteNewBytes(resultPath, actual); err != nil {
		return "", err
	}

	return resultPath, nil
}
