//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/plan/kernel"
	"github.com/moeryomenko/k8labs/internal/guest/tuning"
)

type smokeGroup struct {
	spec   *kernel.Group
	path   string
	before tuning.CPUStat
	cmd    *exec.Cmd
	fd     int
	output string
}

func readSmokeStat(path string) (tuning.CPUStat, error) {
	b, e := os.ReadFile(filepath.Join(path, "cpu.stat"))
	if e != nil {
		return nil, e
	}
	return tuning.ReadCPUStat(strings.NewReader(string(b)))
}

// modesSmoke consumes only the frozen preview's topology. It is an isolated
// 1-second smoke, never a confirmatory campaign or a live executor.
func modesSmoke(boot string) (result error) {
	plan, err := kernel.Modes(1, 17)
	if err != nil {
		return err
	}
	if len(plan.Blocks) != 1 || len(plan.Blocks[0].Cells) != 20 {
		return fmt.Errorf("invalid modes plan")
	}
	path := cgroupModePath
	original, err := os.ReadFile(path)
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
		// #nosec G703 -- path is the fixed guest scheduler debugfs control.
		e := os.WriteFile(path, []byte(baseline+"\n"), 0)
		value, readErr := os.ReadFile(path)
		if e != nil || readErr != nil || !strings.Contains(string(value), "("+baseline+")") {
			result = fmt.Errorf("smoke mode restore failed")
		}
	}()
	root := cgroupRootPath
	control := filepath.Join(root, "cgroup.subtree_control")
	value, err := os.ReadFile(control)
	if err != nil {
		return err
	}
	enabled := false
	for _, v := range strings.Fields(string(value)) {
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
	parent := filepath.Join(root, "k8labs-smoke")
	if err := os.Mkdir(parent, 0o755); err != nil {
		return err
	}
	defer func() {
		if e := os.Remove(parent); e != nil {
			result = e
		}
	}()
	if err := os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+cpu"), 0); err != nil {
		return err
	}
	digests := map[string][32]byte{}
	for _, binary := range []string{"/cpu_burn", "/wakeup_latency"} {
		b, e := os.ReadFile(binary)
		if e != nil {
			return e
		}
		digests[binary] = sha256.Sum256(b)
		fmt.Printf("KVM-SMOKE-WORKLOAD %s sha256=%x\n", filepath.Base(binary), digests[binary])
	}
	release, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return err
	}
	kernelRelease := strings.TrimSpace(string(release))
	if kernelRelease == "" {
		return fmt.Errorf("missing guest kernel release")
	}
	meta := map[string]any{
		"run_id":                "disposable-modes-smoke",
		"boot_id":               boot,
		"node":                  "disposable-" + boot,
		"kernel":                kernelRelease,
		"scope":                 "disposable-kvm-guest",
		"smoke":                 true,
		"synthetic":             false,
		"confirmatory":          false,
		"cpus":                  2,
		"reps":                  1,
		"rows":                  55,
		"cells":                 20,
		"duration_s":            1,
		"warmup_s":              0,
		"seed":                  17,
		"plan_format":           plan.Format,
		"modes":                 []string{"up", smpLabel, modeConcur, maxLabel, tasksLabel},
		"scenarios":             []string{"weighted_threads", "qos_nested", "quota", "latency"},
		"cpu_burn_sha256":       fmt.Sprintf("%x", digests["/cpu_burn"]),
		"wakeup_latency_sha256": fmt.Sprintf("%x", digests["/wakeup_latency"]),
	}
	metaJSON, e := json.Marshal(meta)
	if e != nil {
		return e
	}
	fmt.Printf("KVM-SMOKE-META %s\n", metaJSON)
	for _, cell := range plan.Blocks[0].Cells {
		if err = smokeCell(boot, path, parent, cell); err != nil {
			return fmt.Errorf("cell %s: %w", cell.ID, err)
		}
	}
	for path, want := range digests {
		b, e := os.ReadFile(path)
		if e != nil || sha256.Sum256(b) != want {
			return fmt.Errorf("smoke workload changed: %s", path)
		}
	}
	return nil
}

func smokeCell(boot, modePath, parent string, cell kernel.Cell) (result error) {
	if err := os.WriteFile(modePath, []byte(cell.Arm+"\n"), 0); err != nil {
		return err
	}
	mode, err := os.ReadFile(modePath)
	if err != nil || !strings.Contains(string(mode), "("+cell.Arm+")") {
		return fmt.Errorf("mode readback failed")
	}
	groups := []*smokeGroup{}
	defer func() {
		for _, g := range groups {
			if g.cmd != nil && g.cmd.Process != nil && g.cmd.ProcessState == nil {
				_ = g.cmd.Process.Kill()
				_ = g.cmd.Wait()
			}
			if g.fd >= 0 {
				_ = unix.Close(g.fd)
			}
		}
		for i := len(groups) - 1; i >= 0; i-- {
			if e := os.Remove(groups[i].path); e != nil {
				result = fmt.Errorf("remove owned cgroup: %w", e)
			}
		}
	}()
	paths := map[string]string{}
	for i := range cell.Groups {
		spec := &cell.Groups[i]
		groupPath := filepath.Join(parent, spec.Name)
		if spec.Parent != "" {
			p, ok := paths[spec.Parent]
			if !ok {
				return fmt.Errorf("missing parent")
			}
			groupPath = filepath.Join(p, spec.Name)
		}
		if err := os.Mkdir(groupPath, 0o755); err != nil {
			return err
		}
		g := &smokeGroup{spec: spec, path: groupPath, fd: -1}
		groups = append(groups, g)
		paths[spec.Name] = groupPath
		if err := os.WriteFile(filepath.Join(groupPath, "cpu.weight"), []byte(fmt.Sprint(spec.Weight)), 0); err != nil {
			return err
		}
		if spec.CPUMax != "" {
			if err := os.WriteFile(filepath.Join(groupPath, "cpu.max"), []byte(spec.CPUMax), 0); err != nil {
				return err
			}
		}
		if spec.Subtree {
			if err := os.WriteFile(filepath.Join(groupPath, "cgroup.subtree_control"), []byte("+cpu"), 0); err != nil {
				return err
			}
		}
		weight, e := os.ReadFile(filepath.Join(groupPath, "cpu.weight"))
		if e != nil || strings.TrimSpace(string(weight)) != fmt.Sprint(spec.Weight) {
			return fmt.Errorf("weight readback")
		}
		maxValue, e := os.ReadFile(filepath.Join(groupPath, "cpu.max"))
		if e != nil {
			return e
		}
		if spec.CPUMax != "" && strings.TrimSpace(string(maxValue)) != spec.CPUMax {
			return fmt.Errorf("quota readback")
		}
		g.before, e = readSmokeStat(groupPath)
		if e != nil {
			return e
		}
	}
	barrier := "/state/smoke-" + cell.ID
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for _, g := range groups {
		if g.spec.Workload == noneLabel {
			continue
		}
		g.output = barrier + "-" + g.spec.Name + ".json"
		var cmd *exec.Cmd
		switch g.spec.Workload {
		case fieldCpu:
			// #nosec G204 -- The executable is fixed and its arguments come from the frozen guest plan.
			cmd = exec.CommandContext(
				ctx,
				"/cpu_burn",
				"--threads",
				fmt.Sprint(g.spec.Threads),
				"--duration",
				"1",
				"--wait-file",
				barrier,
				"--output",
				g.output,
			)
		case "latency":
			// #nosec G204 -- The executable is fixed and its arguments come from the frozen guest plan.
			cmd = exec.CommandContext(
				ctx,
				"/wakeup_latency",
				"--duration",
				"1",
				"--interval-us",
				"1000",
				"--wait-file",
				barrier,
				"--output",
				g.output,
			)
		default:
			return fmt.Errorf("unsupported workload")
		}
		fd, e := unix.Open(g.path, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if e != nil {
			return e
		}
		g.fd = fd
		cmd.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
		if e := cmd.Start(); e != nil {
			return e
		}
		g.cmd = cmd
	}
	time.Sleep(500 * time.Millisecond)
	if err := os.WriteFile(barrier, []byte("start"), 0o600); err != nil {
		return err
	}
	for _, g := range groups {
		if g.cmd != nil {
			if err := g.cmd.Wait(); err != nil {
				return err
			}
		}
	}
	for _, g := range groups {
		after, e := readSmokeStat(g.path)
		if e != nil {
			return e
		}
		delta, e := tuning.CPUStatDelta(g.before, after)
		if e != nil {
			return e
		}
		cpuMax, e := os.ReadFile(filepath.Join(g.path, "cpu.max"))
		if e != nil {
			return e
		}
		weight, e := os.ReadFile(filepath.Join(g.path, "cpu.weight"))
		if e != nil {
			return e
		}
		row := map[string]any{
			"run_id":          "disposable-modes-smoke",
			"boot_id":         boot,
			"cell_id":         cell.ID,
			"smoke":           true,
			"mode":            cell.Arm,
			"scenario":        cell.Scenario,
			"rep":             1,
			"group":           g.spec.Name,
			"kind":            g.spec.Kind,
			"parent":          g.spec.Parent,
			"weight":          g.spec.Weight,
			"threads":         g.spec.Threads,
			"cpu_max":         strings.TrimSpace(string(cpuMax)),
			"cpu_weight_read": strings.TrimSpace(string(weight)),
			"cpus":            2,
			"elapsed_s":       1.0,
			"usage_usec":      delta["usage_usec"],
			"user_usec":       delta["user_usec"],
			"system_usec":     delta["system_usec"],
			"nr_periods":      delta["nr_periods"],
			"nr_throttled":    delta["nr_throttled"],
			"throttled_usec":  delta["throttled_usec"],
		}
		if g.output != "" {
			b, e := os.ReadFile(g.output)
			if e != nil {
				return e
			}
			var raw map[string]any
			decoder := json.NewDecoder(bytes.NewReader(b))
			decoder.UseNumber()
			if e = decoder.Decode(&raw); e != nil || len(raw) == 0 {
				return fmt.Errorf("invalid workload evidence")
			}
			for k, v := range raw {
				if _, exists := row[k]; !exists {
					row[k] = v
				}
			}
		}
		encoded, e := json.Marshal(row)
		if e != nil {
			return e
		}
		fmt.Printf("KVM-SMOKE-ROW %s\n", encoded)
	}
	return nil
}
