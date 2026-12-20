//go:build linux

// supervisor is a bounded, isolated owner for the single-cluster test.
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

type watchFailure struct {
	reason string
	err    error
}

func validRunArgs(dir, mode string) bool {
	return validFixtureDir(dir) && (mode == "probe" || mode == "cluster")
}

func parseSupervisorRun() (dir, mode string, err error) {
	if err := validateNamespace(); err != nil {
		return "", "", err
	}

	if len(os.Args) != 3 {
		return "", "", errors.New("expected temporary directory and mode")
	}

	dir, mode = os.Args[1], os.Args[2]
	if !validRunArgs(dir, mode) {
		return "", "", errors.New("invalid fixture scope")
	}

	if _, err := unix.FcntlInt(9, unix.F_GETFD, 0); err != nil {
		return "", "", errors.New("missing exclusive cluster lock")
	}

	parent := os.Getppid()

	if err := unix.Prctl(unix.PR_SET_PDEATHSIG, uintptr(unix.SIGKILL), 0, 0, 0); err != nil {
		return "", "", err
	}

	if os.Getppid() != parent {
		return "", "", errors.New("supervisor parent exited")
	}

	return dir, mode, nil
}

func supervisorDuration(mode string) time.Duration {
	duration := 4 * time.Minute
	if mode == "cluster" {
		duration = 22 * time.Minute
	}

	return duration
}

func qemuArgs(dir string) []string {
	return []string{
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
}

// cloudHypervisorArgs describes the proposed firmware boot contract. It is not
// selected only with the explicit Cloud Hypervisor backend.
const chDiskFlag = "--disk"

func cloudHypervisorArgs(dir string) []string {
	return []string{
		"--cpus", "boot=6", "--memory", "size=8192M",
		"--firmware", filepath.Join(dir, "CLOUDHV.fd"),
		"--platform", "system_serial_number=K8LABS-SINGLE-DISPOSABLE-v1",
		"--serial", "file=" + filepath.Join(dir, "serial.log"),
		"--console", "file=" + filepath.Join(dir, "evidence.log"),
		chDiskFlag, "path=" + filepath.Join(dir, "root.raw") + ",image_type=raw,readonly=off",
		chDiskFlag, "path=" + filepath.Join(dir, "seed.iso") + ",image_type=raw,readonly=on",
		chDiskFlag, "path=" + filepath.Join(dir, "bundle.iso") + ",image_type=raw,readonly=on",
		"--guest-reset-action", "exit-vmm",
	}
}

func backendCommand(ctx context.Context, dir, backend string) (*exec.Cmd, error) {
	var (
		executable string
		args       []string
	)

	switch backend {
	case "", "qemu":
		executable, args = "/usr/bin/qemu-system-x86_64", qemuArgs(dir)
	case "cloud-hypervisor":
		executable, args = filepath.Join(dir, "cloud-hypervisor"), cloudHypervisorArgs(dir)
	default:
		return nil, errors.New("invalid hypervisor backend")
	}
	// #nosec G702 -- backend and private directory are validated before execution.
	cmd := exec.CommandContext(ctx, executable, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Pdeathsig: syscall.SIGKILL}
	cmd.ExtraFiles = []*os.File{os.NewFile(9, "cluster-lock")}
	cmd.WaitDelay = time.Second
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}

		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}

	return cmd, nil
}

func watchConsole(
	ctx context.Context,
	root *os.Root,
	cancel context.CancelFunc,
	watchErr chan<- watchFailure,
	watchDone chan<- struct{},
) {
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
}

func supervisorOutcome(root *os.Root, watchErr <-chan watchFailure, runErr error) error {
	select {
	case w := <-watchErr:
		_ = root.WriteFile("supervisor.status", []byte("SINGLE-ERROR "+w.reason+"\n"), 0o600)
		return fmt.Errorf("guest monitor: %w", w.err)
	default:
	}

	if runErr != nil {
		return fmt.Errorf("hypervisor stopped: %w", runErr)
	}

	return nil
}

func run() (result error) {
	dir, mode, err := parseSupervisorRun()
	if err != nil {
		return err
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

	duration := supervisorDuration(mode)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()

	ctx, cancel := context.WithTimeout(ctx, duration)
	defer cancel()

	cmd, err := backendCommand(ctx, dir, os.Getenv("K8LABS_SINGLE_BACKEND"))
	if err != nil {
		return err
	}

	log, err := root.OpenFile("hypervisor.log", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, log.Close()) }()

	cmd.Stdout = log
	cmd.Stderr = log
	watchErr := make(chan watchFailure, 1)

	watchDone := make(chan struct{})

	go watchConsole(ctx, root, cancel, watchErr, watchDone)
	defer func() { cancel(); <-watchDone }()

	return supervisorOutcome(root, watchErr, cmd.Run())
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
