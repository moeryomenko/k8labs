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

// fiveModes is a guest-only capability and readback check, not a campaign.
func fiveModes() (result error) {
	modePath := cgroupModePath
	original, err := os.ReadFile(modePath)
	if err != nil {
		return err
	}
	baseline := ""
	for _, p := range strings.Fields(string(original)) {
		if strings.HasPrefix(p, "(") && strings.HasSuffix(p, ")") {
			baseline = strings.Trim(p, "()")
		}
	}
	if baseline == "" {
		return fmt.Errorf("unknown original mode")
	}
	defer func() {
		// #nosec G703 -- modePath is the fixed guest scheduler debugfs control.
		err := os.WriteFile(modePath, []byte(baseline+"\n"), 0)
		value, e := os.ReadFile(modePath)
		if err != nil || e != nil || !strings.Contains(string(value), "("+baseline+")") {
			result = fmt.Errorf("mode baseline restoration failed")
		}
	}()
	root := cgroupRootPath
	control := filepath.Join(root, "cgroup.subtree_control")
	raw, err := os.ReadFile(control)
	if err != nil {
		return err
	}
	enabled := false
	for _, v := range strings.Fields(string(raw)) {
		if v == fieldCpu {
			enabled = true
		}
	}
	if !enabled {
		if err := os.WriteFile(control, []byte("+cpu"), 0); err != nil {
			return err
		}
		defer func() {
			if e := os.WriteFile(control, []byte("-cpu"), 0); e != nil {
				result = e
			}
		}()
	}
	dir := filepath.Join(root, "k8labs-modes-owned")
	other := filepath.Join(root, "k8labs-modes-unrelated")
	if err := os.Mkdir(dir, 0o755); err != nil {
		return err
	}
	defer func() {
		if e := os.Remove(dir); e != nil {
			result = e
		}
	}()
	if err := os.Mkdir(other, 0o755); err != nil {
		return err
	}
	defer func() {
		if e := os.Remove(other); e != nil {
			result = e
		}
	}()
	otherMax, err := os.ReadFile(filepath.Join(other, "cpu.max"))
	if err != nil {
		return err
	}
	otherWeight, err := os.ReadFile(filepath.Join(other, "cpu.weight"))
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "cpu.max"), []byte("100000 100000"), 0); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "cpu.weight"), []byte("200"), 0); err != nil {
		return err
	}
	workload, err := os.ReadFile("/cpu_burn")
	if err != nil {
		return err
	}
	digest := sha256.Sum256(workload)
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer func() { _ = unix.Close(fd) }()
	for _, mode := range []string{"up", smpLabel, modeConcur, maxLabel, tasksLabel} {
		if err := os.WriteFile(modePath, []byte(mode+"\n"), 0); err != nil {
			return err
		}
		active, e := os.ReadFile(modePath)
		if e != nil || !strings.Contains(string(active), "("+mode+")") {
			return fmt.Errorf("mode %s readback failed", mode)
		}
		maxValue, e := os.ReadFile(filepath.Join(dir, "cpu.max"))
		if e != nil || strings.TrimSpace(string(maxValue)) != "100000 100000" {
			return fmt.Errorf("quota readback failed")
		}
		weight, e := os.ReadFile(filepath.Join(dir, "cpu.weight"))
		if e != nil || strings.TrimSpace(string(weight)) != "200" {
			return fmt.Errorf("weight readback failed")
		}
		statBefore, e := os.ReadFile(filepath.Join(dir, "cpu.stat"))
		if e != nil {
			return e
		}
		before, e := tuning.ReadCPUStat(strings.NewReader(string(statBefore)))
		if e != nil {
			return e
		}
		barrier := "/state/mode-" + mode
		output := barrier + ".json"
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
		if e = cmd.Start(); e != nil {
			cancel()
			return e
		}
		if e = os.WriteFile(barrier, []byte("start"), 0o600); e != nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
			cancel()
			return e
		}
		e = cmd.Wait()
		cancel()
		if e != nil {
			return e
		}
		statAfter, e := os.ReadFile(filepath.Join(dir, "cpu.stat"))
		if e != nil {
			return e
		}
		after, e := tuning.ReadCPUStat(strings.NewReader(string(statAfter)))
		if e != nil {
			return e
		}
		delta, e := tuning.CPUStatDelta(before, after)
		if e != nil || delta["usage_usec"] == 0 {
			return fmt.Errorf("missing CPU usage for %s: %w", mode, e)
		}
		if _, e = os.ReadFile(output); e != nil {
			return e
		}
		current, e := os.ReadFile("/cpu_burn")
		if e != nil || sha256.Sum256(current) != digest {
			return fmt.Errorf("workload changed")
		}
		fmt.Printf("KVM-MODE %s cpu.max=100000/100000 cpu.weight=200\n", mode)
	}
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
