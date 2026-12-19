package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

type gateCheck struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
}
type gateResult struct {
	Status  string      `json:"status"`
	Focused bool        `json:"focused"`
	Root    string      `json:"root"`
	Checks  []gateCheck `json:"checks"`
}

func inspectGate(rootPath string, focused bool) gateResult {
	result := gateResult{Status: statusFAIL, Focused: focused, Root: rootPath, Checks: []gateCheck{}}

	fd, err := unix.Open(rootPath, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		result.Checks = append(result.Checks, gateCheck{"root", statusFAIL, err.Error()})
		return result
	}

	root := os.NewFile(uintptr(fd), rootPath)
	defer func() { _ = root.Close() }()

	check := func(name, path string, read bool, mode os.FileMode) string {
		f, e := openPilot(root, path)
		if e != nil {
			result.Checks = append(result.Checks, gateCheck{name, statusFAIL, e.Error()})
			return ""
		}
		defer func() { _ = f.Close() }()

		info, e := f.Stat()
		if e != nil || info.Mode().Perm()&mode == 0 {
			result.Checks = append(result.Checks, gateCheck{name, statusFAIL, "required permission unavailable"})
			return ""
		}

		return verifyControlAccess(&result, name, path, read, mode, f)
	}
	inspectCgroupControls(&result, check)
	check("cgroup_mode_readable", "sys/kernel/debug/sched/cgroup_mode", true, 0o444)
	check("base_slice_ns_readable", "sys/kernel/debug/sched/base_slice_ns", true, 0o444)
	inspectRequiredTools(&result, root)
	check("fixture_input_mp4", "fixtures/input.mp4", false, 0o444)
	check("cpu_max_readable", "sys/fs/cgroup/kubepods.slice/cpu.max", true, 0o444)
	check("cpu_weight_readable", "sys/fs/cgroup/kubepods.slice/cpu.weight", true, 0o444)

	if focused {
		check("cgroup_mode_writable", "sys/kernel/debug/sched/cgroup_mode", false, 0o222)
		check("base_slice_ns_writable", "sys/kernel/debug/sched/base_slice_ns", false, 0o222)
	}

	result.Status = statusPASS
	for _, c := range result.Checks {
		if c.Status != statusPASS {
			result.Status = statusFAIL
			break
		}
	}

	return result
}

func verifyControlAccess(result *gateResult, name, path string, read bool, mode os.FileMode, f *os.File) string {
	if mode == 0o222 && unix.Faccessat(int(f.Fd()), "", unix.W_OK, unix.AT_EMPTY_PATH|unix.AT_EACCESS) != nil {
		result.Checks = append(result.Checks, gateCheck{name, statusFAIL, "effective write access unavailable"})
		return ""
	}

	value := ""

	if read {
		raw, e := io.ReadAll(io.LimitReader(f, (1<<20)+1))
		if e != nil || len(raw) > 1<<20 || !utf8.Valid(raw) {
			result.Checks = append(result.Checks, gateCheck{name, statusFAIL, "read failed or input too large"})
			return ""
		}

		value = string(raw)
	}

	detail := "/" + path
	if mode == 0o222 {
		detail += " (effective access only; no write attempted)"
	}

	result.Checks = append(result.Checks, gateCheck{name, statusPASS, detail})

	return value
}

func inspectCgroupControls(
	result *gateResult,
	check func(name string, path string, read bool, mode os.FileMode) string,
) {
	controllers := check("cgroup_v2", controllersPath, true, 0o444)
	controllerOK := false

	for _, v := range strings.Fields(controllers) {
		if v == "cpu" {
			controllerOK = true
		}
	}

	if controllerOK {
		result.Checks = append(result.Checks, gateCheck{"cpu_controller", statusPASS, "cpu controller enabled"})
	} else {
		result.Checks = append(result.Checks, gateCheck{"cpu_controller", statusFAIL, "cpu controller unavailable"})
	}

	release := check("kernel_release", kernelReleasePath, true, 0o444)
	if len(result.Checks) > 0 && result.Checks[len(result.Checks)-1].Status == statusPASS &&
		strings.TrimSpace(release) == "" {
		result.Checks[len(result.Checks)-1].Status = statusFAIL
		result.Checks[len(result.Checks)-1].Detail = "kernel release empty"
	} else if result.Checks[len(result.Checks)-1].Status == statusPASS {
		result.Checks[len(result.Checks)-1].Detail = strings.TrimSpace(release)
	}
}

func inspectRequiredTools(result *gateResult, root *os.File) {
	for _, name := range []string{"bpftrace", "perf", "wrk2"} {
		found := ""

		for _, dir := range []string{"usr/bin", "usr/local/bin", binDir} {
			f, e := openPilot(root, dir+"/"+name)
			if e != nil {
				continue
			}

			info, e := f.Stat()
			accessible := e == nil && info.Mode().Perm()&0o111 != 0 &&
				unix.Faccessat(int(f.Fd()), "", unix.X_OK, unix.AT_EMPTY_PATH|unix.AT_EACCESS) == nil
			_ = f.Close()

			if accessible {
				found = "/" + dir + "/" + name
				break
			}
		}

		status := statusFAIL
		detail := name + " unavailable"

		if found != "" {
			status = statusPASS
			detail = found
		}

		result.Checks = append(result.Checks, gateCheck{"command_" + name, status, detail})
	}
}

func gateCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("gate", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	root := f.String("root", "/", "")
	focused := f.Bool("focused", false, "")

	path := f.String("json", "runtime-gate.json", "")
	if err := f.Parse(args); err != nil {
		return err
	}

	if f.NArg() != 0 || *path == "" {
		return errors.New("invalid gate arguments")
	}

	result := inspectGate(*root, *focused)
	for _, c := range result.Checks {
		if _, err := fmt.Fprintf(out, "%s %s: %s\n", c.Status, c.Name, c.Detail); err != nil {
			return err
		}
	}

	return writeGateResult(*path, result)
}

func checkGateOutput(path string) error {
	info, err := os.Lstat(path)
	if err == nil && !info.Mode().IsRegular() {
		return errors.New("gate output is not a regular file")
	}

	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return nil
}

func writeGateOutput(path, parent string, data []byte) error {
	file, err := os.CreateTemp(parent, ".runtime-gate-*")
	if err != nil {
		return err
	}
	defer func() { _ = os.Remove(file.Name()) }()

	n, err := file.Write(data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}

	closeErr := file.Close()

	if err != nil {
		return err
	}

	if closeErr != nil {
		return closeErr
	}

	return os.Rename(file.Name(), path)
}

func writeGateResult(path string, result gateResult) error {
	data, err := json.MarshalIndent(result, "", "  ")
	if err != nil {
		return err
	}

	data = append(data, '\n')

	parent := filepath.Dir(path)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return err
	}

	if err := checkGateOutput(path); err != nil {
		return err
	}

	if err := writeGateOutput(path, parent, data); err != nil {
		return err
	}

	if result.Status != statusPASS {
		return errors.New("runtime gate failed")
	}

	return nil
}
