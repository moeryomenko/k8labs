//go:build linux

package guest

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

func TestFenceUsesBootAndStartIdentity(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Error(err)
		}
		// The killed process has an expected non-zero exit status.
		_ = cmd.Wait()
	}()

	ticks, err := processStart(cmd.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}

	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}

	id := ProcessIdentity{PID: cmd.Process.Pid, StartTicks: ticks + 1, BootID: strings.TrimSpace(string(boot))}

	err = Fence(id)
	if errors.Is(err, unix.ENOSYS) || errors.Is(err, unix.EPERM) {
		t.Skipf("pidfd unavailable: %v", err)
	}

	if err == nil {
		t.Fatal("wrong start time accepted")
	}

	if err = cmd.Process.Signal(unix.Signal(0)); err != nil {
		t.Fatalf("incorrectly signaled process: %v", err)
	}

	id.StartTicks = ticks
	if err = Fence(id); err != nil {
		t.Fatal(err)
	}

	err = cmd.Wait()
	if err == nil {
		t.Fatal("expected terminated process")
	}
}
