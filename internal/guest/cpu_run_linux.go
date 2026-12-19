//go:build linux

package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// RunCPUBlock runs the frozen cpu_burn binary in the calling supervisor. The
// caller owns the durable one-shot marker and an independently surviving
// watchdog. The directory must be exclusively owned by this attempt.
func RunCPUBlock(ctx context.Context, binary, approvedDigest, dir string, m CPUManifest) (result error) {
	if !filepath.IsAbs(dir) {
		return errors.New("absolute attempt directory required")
	}

	lease, err := acquireWorkers(dir)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, lease.Close()) }()

	return runCPUBlockHeld(ctx, binary, approvedDigest, dir, m, lease)
}

type cpuChild struct {
	cmd   *exec.Cmd
	pidfd int
}

func runCPUBlockHeld(
	ctx context.Context,
	binary, approvedDigest, dir string,
	m CPUManifest,
	lease *os.File,
) (cleanupResult error) {
	if err := validateCPUWorkloadInput(ctx, binary, approvedDigest, dir, m); err != nil {
		return err
	}

	ctx, cancel := context.WithDeadline(ctx, m.Expires)
	defer cancel()

	f, err := os.Open(binary)
	if err != nil {
		return err
	}

	defer func() { cleanupResult = errors.Join(cleanupResult, f.Close()) }()

	info, err := f.Stat()
	if err != nil {
		return err
	}

	barrier, barrierErr := verifyWorkloadBinary(dir, m, f, info)
	if barrierErr != nil {
		return barrierErr
	}

	children, startErr := startCPUChildren(ctx, f, lease, dir, m, barrier)
	defer func() {
		for _, c := range children {
			cleanupResult = errors.Join(cleanupResult, unix.Close(c.pidfd))
		}
	}()

	startErr = releaseCPUBarrier(ctx, barrier, startErr)
	if startErr != nil {
		return abortCPUChildren(children, startErr)
	}

	return finalizeCPUBlock(ctx, barrier, waitCPUChildren(ctx, children))
}

func startCPUChildren(
	ctx context.Context,
	f, lease *os.File,
	dir string,
	m CPUManifest,
	barrier string,
) ([]cpuChild, error) {
	children := make([]cpuChild, 0, len(m.Workers))
	for i, w := range m.Workers {
		if e := ctx.Err(); e != nil {
			return children, e
		}

		child, e := startCPUWorker(f, lease, dir, m, barrier, i, w)
		if e != nil {
			return children, e
		}

		children = append(children, child)
	}

	return children, nil
}

func startCPUWorker(
	f, lease *os.File,
	dir string,
	m CPUManifest,
	barrier string,
	index int,
	w CPUWorker,
) (cpuChild, error) {
	args := []string{
		"--threads",
		strconv.Itoa(w.Threads),
		"--duration",
		strconv.FormatFloat(float64(w.DurationMillis)/1000, byte(102), 3, 64),
		"--wait-file",
		barrier,
		"--output",
		filepath.Join(dir, fmt.Sprintf("worker-%03d.json", index)),
	}
	cmd := exec.Command("/proc/self/fd/3", args...)
	cmd.ExtraFiles = []*os.File{f, lease}

	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	if e := cmd.Start(); e != nil {
		return cpuChild{}, e
	}

	fd, e := unix.PidfdOpen(cmd.Process.Pid, 0)
	if e != nil {
		killErr := cmd.Process.Kill()
		// Waiting reaps the process; a non-zero status is expected after a kill.
		_ = cmd.Wait()

		return cpuChild{}, errors.Join(e, killErr)
	}

	return cpuChild{cmd, fd}, nil
}

func signalCPUChildren(children []cpuChild) error {
	var result error

	for _, c := range children {
		if err := unix.PidfdSendSignal(c.pidfd, unix.SIGKILL, nil, 0); err != nil && !errors.Is(err, unix.ESRCH) {
			result = errors.Join(result, err)
		}
	}

	return result
}

func abortCPUChildren(children []cpuChild, startErr error) error {
	startErr = errors.Join(startErr, signalCPUChildren(children))
	for _, c := range children {
		// Reap each killed worker; its killed exit status is expected.
		_ = c.cmd.Wait()
	}

	return startErr
}

func waitCPUChildren(ctx context.Context, children []cpuChild) error {
	done := make(chan error, len(children))
	for _, c := range children {
		go func(c cpuChild) { done <- c.cmd.Wait() }(c)
	}

	var result error

	for range children {
		select {
		case e := <-done:
			if e != nil && result == nil {
				result = errors.Join(e, signalCPUChildren(children))
			}
		case <-ctx.Done():
			result = cancelCPUChildren(ctx, result, children, done)
		}
	}

	return result
}

func cancelCPUChildren(
	ctx context.Context,
	result error,
	children []cpuChild,
	done <-chan error,
) error {
	if result == nil {
		result = ctx.Err()
	}

	result = errors.Join(result, signalCPUChildren(children))
	// The worker's exit status after cancellation is expected.
	waitErr := <-done

	var exitErr *exec.ExitError
	if waitErr != nil && !errors.As(waitErr, &exitErr) {
		result = errors.Join(result, waitErr)
	}

	return result
}

func finalizeCPUBlock(ctx context.Context, barrier string, result error) error {
	if e := ctx.Err(); e != nil && result == nil {
		result = e
	}

	if err := os.Remove(barrier); err != nil && result == nil {
		result = err
	}

	return result
}

func verifyWorkloadBinary(dir string, m CPUManifest, f *os.File, info os.FileInfo) (string, error) {
	var err error

	if !info.Mode().IsRegular() {
		return "", errors.New("invalid workload binary")
	}

	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}

	if hex.EncodeToString(h.Sum(nil)) != m.BinarySHA256 {
		return "", errors.New("workload digest mismatch")
	}

	barrier := filepath.Join(dir, "start")
	if _, err = os.Lstat(barrier); !errors.Is(err, os.ErrNotExist) {
		return "", errors.New("start barrier exists or is inaccessible")
	}

	for i := range m.Workers {
		if _, err = os.Lstat(filepath.Join(dir, fmt.Sprintf("worker-%03d.json", i))); !errors.Is(err, os.ErrNotExist) {
			return "", errors.New("output exists or is inaccessible")
		}
	}

	return barrier, nil
}

func releaseCPUBarrier(ctx context.Context, barrier string, startErr error) error {
	if startErr == nil {
		// Legacy matrix gives all processes 500 ms to reach the shared barrier.
		timer := time.NewTimer(500 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()

			startErr = ctx.Err()
		case <-timer.C:
		}
	}

	if startErr == nil {
		if e := ctx.Err(); e != nil {
			startErr = e
		} else {
			marker, e := os.OpenFile(barrier, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
			if e != nil {
				startErr = e
			} else {
				startErr = marker.Sync()
				if e = marker.Close(); startErr == nil {
					startErr = e
				}
			}
		}
	}

	return startErr
}

func validateCPUWorkloadInput(ctx context.Context, binary, approvedDigest, dir string, m CPUManifest) error {
	if approvedDigest == "" || approvedDigest != m.BinarySHA256 {
		return errors.New("workload digest not approved")
	}

	if err := m.Validate(time.Now()); err != nil {
		return err
	}

	if _, ok := ctx.Deadline(); !ok {
		return errors.New("missing supervisor deadline")
	}

	if !filepath.IsAbs(binary) || !filepath.IsAbs(dir) {
		return errors.New("absolute paths required")
	}

	return nil
}

// The shared inode is never unlinked or explicitly unlocked; child processes
// inherit the open-file description, so a crash cannot release it early.
func acquireWorkers(dir string) (*os.File, error) {
	fd, err := unix.Open(
		filepath.Join(dir, ".workers.lock"),
		unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW,
		0o600,
	)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), "worker lease")
	if err = unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		return nil, errors.Join(err, f.Close())
	}

	return f, nil
}

// WorkersGone returns true only after a separate open can acquire the stable
// lease. It does not remove the inode. The attempt directory must be trusted.
func WorkersGone(dir string) (bool, error) {
	f, err := acquireWorkers(dir)
	if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
		return false, nil
	}

	if err != nil {
		return false, err
	}

	return true, f.Close()
}
