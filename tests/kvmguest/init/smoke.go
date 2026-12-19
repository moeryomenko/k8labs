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

type smokeModeState struct {
	controlWritten bool
	parentCreated  bool
}

func makeSmokePlan() (kernel.Preview, error) {
	plan, err := kernel.Modes(1, 17)
	if err != nil {
		return kernel.Preview{}, err
	}

	if len(plan.Blocks) != 1 || len(plan.Blocks[0].Cells) != 20 {
		return kernel.Preview{}, fmt.Errorf("invalid modes plan")
	}

	return plan, nil
}

func prepareSmokeControl(control string, state *smokeModeState) error {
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

	if enabled {
		return nil
	}

	if err := os.WriteFile(control, []byte("+cpu"), 0); err != nil {
		return err
	}

	state.controlWritten = true

	return nil
}

func createSmokeParent(parent string, state *smokeModeState) error {
	if err := os.Mkdir(parent, 0o755); err != nil {
		return err
	}

	state.parentCreated = true

	if err := os.WriteFile(filepath.Join(parent, "cgroup.subtree_control"), []byte("+cpu"), 0); err != nil {
		return err
	}

	return nil
}

func smokeWorkloadDigests() (map[string][32]byte, error) {
	digests := map[string][32]byte{}

	for _, binary := range []string{"/cpu_burn", "/wakeup_latency"} {
		b, e := os.ReadFile(binary)
		if e != nil {
			return nil, e
		}

		digests[binary] = sha256.Sum256(b)
		fmt.Printf("KVM-SMOKE-WORKLOAD %s sha256=%x\n", filepath.Base(binary), digests[binary])
	}

	return digests, nil
}

func smokeMeta(boot string, plan kernel.Preview, digests map[string][32]byte) ([]byte, error) {
	release, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err != nil {
		return nil, err
	}

	kernelRelease := strings.TrimSpace(string(release))
	if kernelRelease == "" {
		return nil, fmt.Errorf("missing guest kernel release")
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

	return json.Marshal(meta)
}

func verifySmokeDigests(digests map[string][32]byte) error {
	for path, want := range digests {
		b, e := os.ReadFile(path)
		if e != nil || sha256.Sum256(b) != want {
			return fmt.Errorf("smoke workload changed: %s", path)
		}
	}

	return nil
}

func cleanupSmokeModes(
	path, baseline, control, parent string,
	state *smokeModeState,
) error {
	var result error

	if state.parentCreated {
		if e := os.Remove(parent); e != nil {
			result = e
		}
	}

	if state.controlWritten {
		if e := os.WriteFile(control, []byte("-cpu"), 0); e != nil {
			result = e
		}
	}

	if e := restoreSmokeBaseline(path, baseline); e != nil {
		result = e
	}

	return result
}

func restoreSmokeBaseline(path, baseline string) error {
	// #nosec G703 -- path is the fixed guest scheduler debugfs control.
	e := os.WriteFile(path, []byte(baseline+"\n"), 0)

	value, readErr := os.ReadFile(path)
	if e != nil || readErr != nil || !strings.Contains(string(value), "("+baseline+")") {
		return fmt.Errorf("smoke mode restore failed")
	}

	return nil
}

// modesSmoke consumes only the frozen preview's topology. It is an isolated
// 1-second smoke, never a confirmatory campaign or a live executor.
func modesSmoke(boot string) (result error) {
	plan, err := makeSmokePlan()
	if err != nil {
		return err
	}

	path := cgroupModePath

	baseline, err := readModeBaseline(path)
	if err != nil {
		return err
	}

	root := cgroupRootPath
	control := filepath.Join(root, "cgroup.subtree_control")
	parent := filepath.Join(root, "k8labs-smoke")

	state := &smokeModeState{}
	defer func() {
		if e := cleanupSmokeModes(path, baseline, control, parent, state); e != nil {
			result = e
		}
	}()

	if err := prepareSmokeControl(control, state); err != nil {
		return err
	}

	if err := createSmokeParent(parent, state); err != nil {
		return err
	}

	digests, err := smokeWorkloadDigests()
	if err != nil {
		return err
	}

	metaJSON, err := smokeMeta(boot, plan, digests)
	if err != nil {
		return err
	}

	fmt.Printf("KVM-SMOKE-META %s\n", metaJSON)

	for _, cell := range plan.Blocks[0].Cells {
		if err = smokeCell(boot, path, parent, cell); err != nil {
			return fmt.Errorf("cell %s: %w", cell.ID, err)
		}
	}

	return verifySmokeDigests(digests)
}

func checkSmokeCellMode(modePath, arm string) error {
	if err := os.WriteFile(modePath, []byte(arm+"\n"), 0); err != nil {
		return err
	}

	mode, err := os.ReadFile(modePath)
	if err != nil || !strings.Contains(string(mode), "("+arm+")") {
		return fmt.Errorf("mode readback failed")
	}

	return nil
}

func cleanupSmokeGroups(groups *[]*smokeGroup) error {
	for _, g := range *groups {
		if g.cmd != nil && g.cmd.Process != nil && g.cmd.ProcessState == nil {
			_ = g.cmd.Process.Kill()
			_ = g.cmd.Wait()
		}

		if g.fd >= 0 {
			_ = unix.Close(g.fd)
		}
	}

	var result error

	for i := len(*groups) - 1; i >= 0; i-- {
		if e := os.Remove((*groups)[i].path); e != nil {
			result = fmt.Errorf("remove owned cgroup: %w", e)
		}
	}

	return result
}

func smokeGroupPath(parent string, spec *kernel.Group, paths map[string]string) (string, error) {
	groupPath := filepath.Join(parent, spec.Name)
	if spec.Parent != "" {
		p, ok := paths[spec.Parent]
		if !ok {
			return "", fmt.Errorf("missing parent")
		}

		groupPath = filepath.Join(p, spec.Name)
	}

	return groupPath, nil
}

func buildSmokeGroups(parent string, cell kernel.Cell, groups *[]*smokeGroup) error {
	paths := map[string]string{}

	for i := range cell.Groups {
		spec := &cell.Groups[i]

		groupPath, err := smokeGroupPath(parent, spec, paths)
		if err != nil {
			return err
		}

		if err := os.Mkdir(groupPath, 0o755); err != nil {
			return err
		}

		g := &smokeGroup{spec: spec, path: groupPath, fd: -1}
		*groups = append(*groups, g)
		paths[spec.Name] = groupPath

		if err := configureSmokeGroup(g); err != nil {
			return err
		}
	}

	return nil
}

func configureSmokeGroup(g *smokeGroup) error {
	if err := writeSmokeGroupConfig(g); err != nil {
		return err
	}

	if err := verifySmokeGroupConfig(g); err != nil {
		return err
	}

	var err error

	g.before, err = readSmokeStat(g.path)

	return err
}

func writeSmokeGroupConfig(g *smokeGroup) error {
	if err := os.WriteFile(filepath.Join(g.path, "cpu.weight"), []byte(fmt.Sprint(g.spec.Weight)), 0); err != nil {
		return err
	}

	if g.spec.CPUMax != "" {
		if err := os.WriteFile(filepath.Join(g.path, "cpu.max"), []byte(g.spec.CPUMax), 0); err != nil {
			return err
		}
	}

	if g.spec.Subtree {
		if err := os.WriteFile(filepath.Join(g.path, "cgroup.subtree_control"), []byte("+cpu"), 0); err != nil {
			return err
		}
	}

	return nil
}

func verifySmokeGroupConfig(g *smokeGroup) error {
	weight, e := os.ReadFile(filepath.Join(g.path, "cpu.weight"))
	if e != nil || strings.TrimSpace(string(weight)) != fmt.Sprint(g.spec.Weight) {
		return fmt.Errorf("weight readback")
	}

	maxValue, e := os.ReadFile(filepath.Join(g.path, "cpu.max"))
	if e != nil {
		return e
	}

	if g.spec.CPUMax != "" && strings.TrimSpace(string(maxValue)) != g.spec.CPUMax {
		return fmt.Errorf("quota readback")
	}

	return nil
}

func smokeCommand(ctx context.Context, barrier string, g *smokeGroup) (*exec.Cmd, error) {
	g.output = barrier + "-" + g.spec.Name + ".json"
	switch g.spec.Workload {
	case fieldCpu:
		// #nosec G204 -- The executable is fixed and its arguments come from the frozen guest plan.
		return exec.CommandContext(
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
		), nil
	case "latency":
		// #nosec G204 -- The executable is fixed and its arguments come from the frozen guest plan.
		return exec.CommandContext(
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
		), nil
	default:
		return nil, fmt.Errorf("unsupported workload")
	}
}

func startSmokeGroup(ctx context.Context, barrier string, g *smokeGroup) error {
	cmd, err := smokeCommand(ctx, barrier, g)
	if err != nil {
		return err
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

	return nil
}

func startSmokeWorkloads(ctx context.Context, barrier string, groups []*smokeGroup) error {
	for _, g := range groups {
		if g.spec.Workload == noneLabel {
			continue
		}

		if err := startSmokeGroup(ctx, barrier, g); err != nil {
			return err
		}
	}

	return nil
}

func waitSmokeGroups(groups []*smokeGroup) error {
	for _, g := range groups {
		if g.cmd != nil {
			if err := g.cmd.Wait(); err != nil {
				return err
			}
		}
	}

	return nil
}

func collectSmokeMetrics(g *smokeGroup) (delta tuning.CPUStat, cpuMax, weight []byte, err error) {
	after, e := readSmokeStat(g.path)
	if e != nil {
		return nil, nil, nil, e
	}

	delta, e = tuning.CPUStatDelta(g.before, after)
	if e != nil {
		return nil, nil, nil, e
	}

	cpuMax, e = os.ReadFile(filepath.Join(g.path, "cpu.max"))
	if e != nil {
		return nil, nil, nil, e
	}

	weight, e = os.ReadFile(filepath.Join(g.path, "cpu.weight"))
	if e != nil {
		return nil, nil, nil, e
	}

	return delta, cpuMax, weight, nil
}

func buildSmokeRow(
	boot string,
	cell kernel.Cell,
	g *smokeGroup,
	delta tuning.CPUStat,
	cpuMax, weight []byte,
) map[string]any {
	return map[string]any{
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
}

func mergeSmokeOutput(row map[string]any, output string) error {
	if output == "" {
		return nil
	}

	b, e := os.ReadFile(output)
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

	return nil
}

func emitSmokeRow(boot string, cell kernel.Cell, g *smokeGroup) error {
	delta, cpuMax, weight, err := collectSmokeMetrics(g)
	if err != nil {
		return err
	}

	row := buildSmokeRow(boot, cell, g, delta, cpuMax, weight)
	if err := mergeSmokeOutput(row, g.output); err != nil {
		return err
	}

	encoded, err := json.Marshal(row)
	if err != nil {
		return err
	}

	fmt.Printf("KVM-SMOKE-ROW %s\n", encoded)

	return nil
}

func smokeCell(boot, modePath, parent string, cell kernel.Cell) (result error) {
	if err := checkSmokeCellMode(modePath, cell.Arm); err != nil {
		return err
	}

	groups := []*smokeGroup{}
	defer func() {
		if e := cleanupSmokeGroups(&groups); e != nil {
			result = e
		}
	}()

	if err := buildSmokeGroups(parent, cell, &groups); err != nil {
		return err
	}

	barrier := "/state/smoke-" + cell.ID

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	if err := startSmokeWorkloads(ctx, barrier, groups); err != nil {
		return err
	}

	time.Sleep(500 * time.Millisecond)

	if err := os.WriteFile(barrier, []byte("start"), 0o600); err != nil {
		return err
	}

	if err := waitSmokeGroups(groups); err != nil {
		return err
	}

	for _, g := range groups {
		if err := emitSmokeRow(boot, cell, g); err != nil {
			return err
		}
	}

	return nil
}
