//go:build linux

// Command rawprep is the disposable guest init for copying the pinned Fedora
// virtual disk into a larger standalone raw disk.
package main

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

const (
	sourceSize  = 5 << 30
	targetSize  = 24 << 30
	guestMarker = "k8labs-raw-prep-v1"
)

func main() {
	if os.Getpid() != 1 || len(os.Args) != 1 || os.Args[0] != "/init" {
		fmt.Fprintln(os.Stderr, "raw preparation requires disposable guest PID 1")
		os.Exit(2)
	}

	if err := mountGuestDevices(); err != nil {
		fmt.Fprintln(os.Stderr, "refusing raw preparation:", err)
		os.Exit(2)
	}

	if err := attachConsole(); err != nil {
		fmt.Fprintln(os.Stderr, "cannot attach guest console:", err)
		os.Exit(2)
	}

	if err := prepare(); err != nil {
		fmt.Println("RAW-PREP-FAIL", err)
	} else {
		fmt.Println("RAW-PREP-PASS")
	}

	if err := unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF); err != nil {
		fmt.Fprintln(os.Stderr, "poweroff failed:", err)
	}

	for {
		time.Sleep(time.Second)
	}
}

func prepare() error {
	src, err := openDisk("/dev/vda", false, sourceSize)
	if err != nil {
		return fmt.Errorf("source disk: %w", err)
	}
	defer func() { _ = src.Close() }()

	dst, err := openDisk("/dev/vdb", true, targetSize)
	if err != nil {
		return fmt.Errorf("target disk: %w", err)
	}
	defer func() { _ = dst.Close() }()

	return copyAndVerify(src, dst, sourceSize)
}

func attachConsole() error {
	con, err := os.OpenFile("/dev/console", os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer func() { _ = con.Close() }()

	for _, out := range []int{1, 2} {
		if err := unix.Dup2(int(con.Fd()), out); err != nil {
			return err
		}
	}

	return nil
}

func mountGuestDevices() error {
	marker, err := os.ReadFile("/k8labs-raw-prep-v1")
	if err != nil || string(marker) != guestMarker+"\n" {
		return errors.New("missing disposable initramfs marker")
	}

	if err := unix.Mount("proc", "/proc", "proc", 0, ""); err != nil {
		return err
	}

	cmdline, err := os.ReadFile("/proc/cmdline")
	if err != nil || !hasGuestArgument(string(cmdline)) {
		return errors.New("missing disposable kernel marker")
	}

	return unix.Mount("devtmpfs", "/dev", "devtmpfs", 0, "")
}

func hasGuestArgument(cmdline string) bool {
	for _, arg := range strings.Fields(cmdline) {
		if arg == "k8labs.disposable="+guestMarker {
			return true
		}
	}

	return false
}

func openDisk(path string, writable bool, size int) (*os.File, error) {
	flags := unix.O_NOFOLLOW | unix.O_CLOEXEC
	if writable {
		flags |= unix.O_RDWR
	}

	fd, err := unix.Open(path, flags, 0)
	if err != nil {
		return nil, err
	}

	disk := os.NewFile(uintptr(fd), path)

	if err := verifyDisk(fd, writable, size); err != nil {
		_ = disk.Close()
		return nil, err
	}

	return disk, nil
}

func verifyDisk(fd int, writable bool, size int) error {
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return err
	}

	if st.Mode&unix.S_IFMT != unix.S_IFBLK {
		return errors.New("expected virtual block device")
	}

	readOnly, err := unix.IoctlGetInt(fd, unix.BLKROGET)
	if err != nil || (readOnly == 0) != writable {
		return errors.New("unexpected virtual disk write policy")
	}

	capacity, err := unix.IoctlGetInt(fd, unix.BLKGETSIZE64)
	if err != nil || capacity != size {
		return fmt.Errorf("unexpected virtual disk size %d, want %d", capacity, size)
	}

	return nil
}

type syncDisk interface {
	io.ReaderAt
	io.Writer
	Sync() error
}

func copyAndVerify(src io.Reader, dst syncDisk, size int64) error {
	sourceHash := sha256.New()
	if _, err := io.CopyN(io.MultiWriter(dst, sourceHash), src, size); err != nil {
		return fmt.Errorf("copy source: %w", err)
	}

	if err := dst.Sync(); err != nil {
		return fmt.Errorf("sync target: %w", err)
	}

	targetHash := sha256.New()
	if _, err := io.Copy(targetHash, io.NewSectionReader(dst, 0, size)); err != nil {
		return fmt.Errorf("read target: %w", err)
	}

	if !bytes.Equal(sourceHash.Sum(nil), targetHash.Sum(nil)) {
		return errors.New("target differs from source after sync")
	}

	return nil
}
