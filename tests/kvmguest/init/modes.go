//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

func readModeBaseline(modePath string) (string, error) {
	original, err := os.ReadFile(modePath)
	if err != nil {
		return "", err
	}

	baseline := ""

	for _, p := range strings.Fields(string(original)) {
		if strings.HasPrefix(p, "(") && strings.HasSuffix(p, ")") {
			baseline = strings.Trim(p, "()")
		}
	}

	if baseline == "" {
		return "", fmt.Errorf("unknown original mode")
	}

	return baseline, nil
}

type fiveModesState struct {
	dirCreated     bool
	otherCreated   bool
	controlWritten bool
	fd             int
}

// fiveModes is a guest-only capability and readback check, not a campaign.
func fiveModes() (result error) {
	modePath := cgroupModePath

	baseline, err := readModeBaseline(modePath)
	if err != nil {
		return err
	}

	root := cgroupRootPath
	control := filepath.Join(root, "cgroup.subtree_control")
	dir := filepath.Join(root, "k8labs-modes-owned")
	other := filepath.Join(root, "k8labs-modes-unrelated")

	state := &fiveModesState{fd: -1}
	defer func() {
		if e := cleanupFiveModes(modePath, baseline, control, dir, other, state); e != nil {
			result = e
		}
	}()

	enabled, err := prepareFiveModesControl(control)
	if err != nil {
		return err
	}

	state.controlWritten = !enabled

	digest, otherMax, otherWeight, err := setupFiveModes(dir, other, state)
	if err != nil {
		return err
	}

	for _, mode := range []string{"up", smpLabel, modeConcur, maxLabel, tasksLabel} {
		if err := runFiveMode(mode, modePath, dir, state.fd, digest); err != nil {
			return err
		}
	}

	return verifyUnrelatedCgroup(other, otherMax, otherWeight)
}

func prepareFiveModesControl(control string) (enabled bool, err error) {
	raw, err := os.ReadFile(control)
	if err != nil {
		return false, err
	}

	for _, v := range strings.Fields(string(raw)) {
		if v == fieldCpu {
			enabled = true
		}
	}

	if enabled {
		return true, nil
	}

	if err := os.WriteFile(control, []byte("+cpu"), 0); err != nil {
		return false, err
	}

	return false, nil
}

func setupFiveModes(
	dir, other string,
	state *fiveModesState,
) (digest [32]byte, otherMax, otherWeight []byte, err error) {
	if err := os.Mkdir(dir, 0o755); err != nil {
		return digest, nil, nil, err
	}

	state.dirCreated = true

	if err := os.Mkdir(other, 0o755); err != nil {
		return digest, nil, nil, err
	}

	state.otherCreated = true

	otherMax, err = os.ReadFile(filepath.Join(other, "cpu.max"))
	if err != nil {
		return digest, nil, nil, err
	}

	otherWeight, err = os.ReadFile(filepath.Join(other, "cpu.weight"))
	if err != nil {
		return digest, nil, nil, err
	}

	if err := os.WriteFile(filepath.Join(dir, "cpu.max"), []byte("100000 100000"), 0); err != nil {
		return digest, nil, nil, err
	}

	if err := os.WriteFile(filepath.Join(dir, "cpu.weight"), []byte("200"), 0); err != nil {
		return digest, nil, nil, err
	}

	workload, err := os.ReadFile("/cpu_burn")
	if err != nil {
		return digest, nil, nil, err
	}

	digest = sha256.Sum256(workload)

	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return digest, nil, nil, err
	}

	state.fd = fd

	return digest, otherMax, otherWeight, nil
}

func runFiveMode(mode, modePath, dir string, fd int, digest [32]byte) error {
	if err := setAndVerifyMode(modePath, mode); err != nil {
		return err
	}

	if err := verifyModeCgroupLimits(dir); err != nil {
		return err
	}

	before, err := readDirCPUStat(dir)
	if err != nil {
		return err
	}

	barrier := "/state/mode-" + mode

	output := barrier + ".json"
	if err := runModeWorkload(fd, barrier, output); err != nil {
		return err
	}

	after, err := readDirCPUStat(dir)
	if err != nil {
		return err
	}

	delta, err := tuning.CPUStatDelta(before, after)
	if err != nil || delta["usage_usec"] == 0 {
		return fmt.Errorf("missing CPU usage for %s: %w", mode, err)
	}

	if err := verifyModeOutput(output, digest); err != nil {
		return err
	}

	fmt.Printf("KVM-MODE %s cpu.max=100000/100000 cpu.weight=200\n", mode)

	return nil
}

func setAndVerifyMode(modePath, mode string) error {
	if err := os.WriteFile(modePath, []byte(mode+"\n"), 0); err != nil {
		return err
	}

	active, e := os.ReadFile(modePath)
	if e != nil || !strings.Contains(string(active), "("+mode+")") {
		return fmt.Errorf("mode %s readback failed", mode)
	}

	return nil
}

func verifyModeCgroupLimits(dir string) error {
	maxValue, e := os.ReadFile(filepath.Join(dir, "cpu.max"))
	if e != nil || strings.TrimSpace(string(maxValue)) != "100000 100000" {
		return fmt.Errorf("quota readback failed")
	}

	weight, e := os.ReadFile(filepath.Join(dir, "cpu.weight"))
	if e != nil || strings.TrimSpace(string(weight)) != "200" {
		return fmt.Errorf("weight readback failed")
	}

	return nil
}

func readDirCPUStat(dir string) (tuning.CPUStat, error) {
	raw, e := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if e != nil {
		return nil, e
	}

	return tuning.ReadCPUStat(strings.NewReader(string(raw)))
}

func runModeWorkload(fd int, barrier, output string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	cmd := exec.CommandContext(
		ctx,
		"/cpu_burn",
		"--threads",
		"1",
		"--duration",
		"0.150",
		"--wait-file",
		barrier,
		"--output",
		output,
	)

	cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
	if e := cmd.Start(); e != nil {
		cancel()
		return e
	}

	if e := os.WriteFile(barrier, []byte("start"), 0o600); e != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()

		cancel()

		return e
	}

	e := cmd.Wait()

	cancel()

	return e
}

func verifyModeOutput(output string, digest [32]byte) error {
	if _, e := os.ReadFile(output); e != nil {
		return e
	}

	current, e := os.ReadFile("/cpu_burn")
	if e != nil || sha256.Sum256(current) != digest {
		return fmt.Errorf("workload changed")
	}

	return nil
}

func verifyUnrelatedCgroup(other string, otherMax, otherWeight []byte) error {
	afterMax, err := os.ReadFile(filepath.Join(other, "cpu.max"))
	if err != nil {
		return err
	}

	afterWeight, err := os.ReadFile(filepath.Join(other, "cpu.weight"))
	if err != nil {
		return err
	}

	if !bytes.Equal(afterMax, otherMax) || !bytes.Equal(afterWeight, otherWeight) {
		return fmt.Errorf("unrelated cgroup changed")
	}

	return nil
}

func cleanupFiveModes(
	modePath, baseline, control, dir, other string,
	state *fiveModesState,
) error {
	if state.fd >= 0 {
		_ = unix.Close(state.fd)
	}

	var result error
	if e := removeIfCreated(other, state.otherCreated); e != nil {
		result = e
	}

	if e := removeIfCreated(dir, state.dirCreated); e != nil {
		result = e
	}

	if e := restoreFiveModesControl(control, state.controlWritten); e != nil {
		result = e
	}

	if e := restoreFiveModesBaseline(modePath, baseline); e != nil {
		result = e
	}

	return result
}

func removeIfCreated(path string, created bool) error {
	if !created {
		return nil
	}

	return os.Remove(path)
}

func restoreFiveModesControl(control string, written bool) error {
	if !written {
		return nil
	}

	return os.WriteFile(control, []byte("-cpu"), 0)
}

func restoreFiveModesBaseline(modePath, baseline string) error {
	// #nosec G703 -- modePath is the fixed guest scheduler debugfs control.
	writeErr := os.WriteFile(modePath, []byte(baseline+"\n"), 0)

	value, e := os.ReadFile(modePath)
	if writeErr != nil || e != nil || !strings.Contains(string(value), "("+baseline+")") {
		return fmt.Errorf("mode baseline restoration failed")
	}

	return nil
}
