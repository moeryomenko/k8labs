//go:build linux

// supervisor is a bounded, isolated QEMU owner for the single-cluster test.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

func scriptsUserFailed(root *os.Root) (bool, error) {
	f, err := root.Open("serial.log")
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, (8<<20)+1))
	if err != nil {
		return false, err
	}
	if len(b) > 8<<20 {
		return false, errors.New("console log too large")
	}
	return bytes.Contains(b, []byte("Failed to run module scripts_user")), nil
}

func validateNamespace() error {
	if os.Getenv("K8LABS_SINGLE_TEST") != "1" {
		return errors.New("missing opt-in")
	}
	parent := os.Getenv("K8LABS_PARENT_NETNS")
	current, e := os.Readlink("/proc/self/ns/net")
	if e != nil || parent == "" || parent == current {
		return errors.New("network namespace is not isolated")
	}
	links, e := net.Interfaces()
	if e != nil || len(links) != 1 || links[0].Name != "lo" {
		return errors.New("network namespace is not loopback-only")
	}
	return nil
}

func validFixtureDir(dir string) bool {
	return filepath.IsAbs(dir) && filepath.Clean(dir) == dir && strings.HasPrefix(dir, "/tmp/k8labs-kvm-single.") &&
		!strings.ContainsAny(dir, ",\x00")
}

func run() (result error) {
	if err := validateNamespace(); err != nil {
		return err
	}
	if len(os.Args) != 3 {
		return errors.New("expected temporary directory and mode")
	}
	dir := os.Args[1]
	mode := os.Args[2]
	if !validFixtureDir(dir) || (mode != "probe" && mode != "cluster") {
		return errors.New("invalid fixture scope")
	}
	if _, err := unix.FcntlInt(9, unix.F_GETFD, 0); err != nil {
		return errors.New("missing exclusive cluster lock")
	}
	parent := os.Getppid()
	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return err
	}
	if os.Getppid() != parent {
		return errors.New("supervisor parent exited")
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() {
		if e := root.Close(); e != nil {
			result = errors.Join(result, e)
		}
	}()
	duration := 4 * time.Minute
	if mode == "cluster" {
		duration = 22 * time.Minute
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()
	args := []string{
		"-accel",
		"kvm",
		"-cpu",
		"host",
		"-m",
		"8192M",
		"-smp",
		"6",
		"-nodefaults",
		"-no-reboot",
		"-nic",
		noneLabel,
		"-display",
		noneLabel,
		"-monitor",
		noneLabel,
		"-serial",
		"file:" + filepath.Join(dir, "serial.log"),
		"-serial",
		"file:" + filepath.Join(dir, "evidence.log"),
		"-smbios",
		"type=1,serial=K8LABS-SINGLE-DISPOSABLE-v1",
		driveFlag,
		"file=" + filepath.Join(dir, "overlay.qcow2") + ",if=none,id=osdisk,format=qcow2",
		deviceFlag,
		"virtio-blk-pci,drive=osdisk",
		driveFlag,
		"file=" + filepath.Join(dir, "seed.iso") + ",if=none,id=seed,format=raw,readonly=on",
		deviceFlag,
		"virtio-blk-pci,drive=seed",
		driveFlag,
		"file=" + filepath.Join(dir, "bundle.iso") + ",if=none,id=bundle,format=raw,readonly=on",
		deviceFlag,
		"virtio-blk-pci,drive=bundle",
	}
	// #nosec G702 -- QEMU is fixed; directory validation rejects traversal and option delimiters.
	cmd := exec.CommandContext(ctx, "/usr/bin/qemu-system-x86_64", args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
	cmd.ExtraFiles = []*os.File{os.NewFile(9, "cluster-lock")}
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	log, err := root.OpenFile("qemu.log", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, log.Close()) }()
	cmd.Stdout = log
	cmd.Stderr = log
	type watchFailure struct {
		reason string
		err    error
	}
	watchErr := make(chan watchFailure, 1)
	watchDone := make(chan struct{})
	go func() {
		defer close(watchDone)
		ticker := time.NewTicker(time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				failed, e := scriptsUserFailed(root)
				if e != nil || failed {
					reason := "console-monitor"
					if failed {
						reason = "cloud-init-scripts-user"
						e = errors.New("cloud-init scripts_user failed")
					}
					watchErr <- watchFailure{reason, e}
					cancel()
					return
				}
			}
		}
	}()
	defer func() { cancel(); <-watchDone }()
	err = cmd.Run()
	select {
	case w := <-watchErr:
		_ = root.WriteFile("supervisor.status", []byte("SINGLE-ERROR "+w.reason+"\n"), 0o600)
		return fmt.Errorf("guest monitor: %w", w.err)
	default:
	}
	if err != nil {
		return fmt.Errorf("QEMU stopped: %w", err)
	}
	return nil
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
