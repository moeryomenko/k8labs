//go:build linux

// Test-only PID 1 for an ephemeral virtual disk with no filesystem.
package main

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func end(ok bool, detail string) {
	if ok {
		fmt.Println("DISK-PASS " + detail)
	} else {
		fmt.Println("DISK-FAIL " + detail)
	}

	if err := unix.Reboot(unix.LINUX_REBOOT_CMD_POWER_OFF); err != nil {
		fmt.Fprintln(os.Stderr, "poweroff failed:", err)
	}

	for {
		time.Sleep(time.Second)
	}
}

func main() {
	if err := guardGuest(); err != nil {
		fmt.Fprintln(os.Stderr, "refusing non-disposable guest:", err)
		os.Exit(2)
	}

	setupGuestMounts()

	write := diskMode()
	f := openVirtualDisk(write)

	const offset = 4096

	sentinel := []byte("k8labs-disposable-kvm-disk-sentinel-v1\n")

	got := make([]byte, len(sentinel))
	if _, e := f.ReadAt(got, offset); e != nil {
		end(false, e.Error())
	}

	if write {
		writeDisk(f, got, sentinel, offset)
	}

	if !bytes.Equal(got, sentinel) {
		end(false, "sentinel missing")
	}

	if e := f.Close(); e != nil {
		end(false, e.Error())
	}

	end(true, "sentinel-restored")
}

func setupGuestMounts() {
	for _, p := range []string{"/proc", "/dev"} {
		if e := os.MkdirAll(p, 0o755); e != nil {
			end(false, e.Error())
		}
	}

	if e := unix.Mount("proc", "/proc", "proc", 0, ""); e != nil {
		end(false, e.Error())
	}

	if err := guardCmdline(); err != nil {
		fmt.Fprintln(os.Stderr, "refusing guest command line:", err)
		os.Exit(2)
	}

	if e := unix.Mount("devtmpfs", "/dev", "devtmpfs", 0, ""); e != nil {
		end(false, e.Error())
	}

	con, e := os.OpenFile("/dev/console", os.O_RDWR, 0)
	if e == nil {
		for i := 0; i < 3; i++ {
			if err := unix.Dup2(int(con.Fd()), i); err != nil {
				end(false, err.Error())
			}
		}
	}
}

func diskMode() (write bool) {
	cmdline, e := os.ReadFile("/proc/cmdline")
	if e != nil {
		end(false, e.Error())
	}

	read := false

	for _, field := range strings.Fields(string(cmdline)) {
		if field == "k8labs.disk=write" {
			write = true
		}

		if field == "k8labs.disk=read" {
			read = true
		}
	}

	if write == read {
		end(false, "invalid mode")
	}

	return write
}

func openVirtualDisk(write bool) *os.File {
	var (
		f *os.File
		e error
	)

	for i := 0; i < 100; i++ {
		flags := os.O_RDONLY
		if write {
			flags = os.O_RDWR
		}

		f, e = os.OpenFile("/dev/vda", flags, 0)
		if e == nil {
			break
		}

		time.Sleep(20 * time.Millisecond)
	}

	if e != nil {
		end(false, "virtual disk missing")
	}

	return f
}

func writeDisk(f *os.File, got, sentinel []byte, offset int64) {
	if !bytes.Equal(got, make([]byte, len(got))) {
		end(false, "disk was not empty")
	}

	if _, e := f.WriteAt(sentinel, offset); e != nil {
		end(false, e.Error())
	}

	if e := f.Sync(); e != nil {
		end(false, e.Error())
	}

	for i := range got {
		got[i] = 0
	}

	if _, e := f.ReadAt(got, offset); e != nil || !bytes.Equal(got, sentinel) {
		end(false, "sentinel readback")
	}

	if e := f.Close(); e != nil {
		end(false, e.Error())
	}

	end(true, "sentinel-written")
}
