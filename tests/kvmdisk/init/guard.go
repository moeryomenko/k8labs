//go:build linux

package main

import (
	"errors"
	"os"
	"strings"
)

func guardGuest() error {
	if os.Getpid() != 1 {
		return errors.New("not guest PID 1")
	}

	if len(os.Args) == 0 || os.Args[0] != "/init" {
		return errors.New("unexpected executable")
	}

	marker, err := os.ReadFile("/k8labs-kvm-disposable-v1")
	if err != nil || string(marker) != "k8labs-disk-test-v1\n" {
		return errors.New("missing disposable initramfs marker")
	}

	return nil
}

func guardCmdline() error {
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil || exe != "/init" {
		return errors.New("unexpected executable")
	}

	b, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}

	for _, f := range strings.Fields(string(b)) {
		if f == "k8labs.disposable=disk-v1" {
			return nil
		}
	}

	return errors.New("missing disposable kernel marker")
}
