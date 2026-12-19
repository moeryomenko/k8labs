//go:build linux

package guest

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"

	"golang.org/x/sys/unix"
)

// ProcessIdentity identifies one process within one Linux boot. The start tick
// comes from /proc/<pid>/stat; a PID alone is never sufficient for signaling.
type ProcessIdentity struct {
	PID        int
	StartTicks uint64
	BootID     string
}

func processStart(pid int) (uint64, error) {
	if pid <= 0 {
		return 0, errors.New("invalid pid")
	}

	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}

	i := bytes.LastIndexByte(b, byte(41))
	if i < 0 {
		return 0, errors.New("invalid process stat")
	}

	fields := strings.Fields(string(b[i+1:]))
	if len(fields) < 20 {
		return 0, errors.New("incomplete process stat")
	}

	return strconv.ParseUint(fields[19], 10, 64)
}

// ObserveProcess captures a process identity to persist before later fencing.
func ObserveProcess(pid int) (ProcessIdentity, error) {
	ticks, err := processStart(pid)
	if err != nil {
		return ProcessIdentity{}, err
	}

	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ProcessIdentity{}, err
	}

	id := strings.TrimSpace(string(boot))
	if id == "" {
		return ProcessIdentity{}, errors.New("missing boot identity")
	}

	return ProcessIdentity{PID: pid, StartTicks: ticks, BootID: id}, nil
}

// Fence sends SIGTERM through a pidfd after comparing both boot and start time.
// A caller must separately wait for exit and verify cleanup before new writes.
func Fence(id ProcessIdentity) (result error) {
	if id.PID <= 0 || id.StartTicks == 0 || id.BootID == "" {
		return errors.New("incomplete process identity")
	}

	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return err
	}

	if strings.TrimSpace(string(boot)) != id.BootID {
		return errors.New("boot identity changed")
	}

	fd, err := unix.PidfdOpen(id.PID, 0)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, unix.Close(fd)) }()

	ticks, err := processStart(id.PID)
	if err != nil {
		return err
	}

	if ticks != id.StartTicks {
		return errors.New("process identity changed")
	}

	return unix.PidfdSendSignal(fd, unix.SIGTERM, nil, 0)
}
