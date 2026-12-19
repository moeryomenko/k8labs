//go:build linux

package main

import (
	"errors"
	"os"
	"strings"
)

func guardGuest() error {
	child := len(os.Args) == 3 && (os.Args[1] == "--s04" || os.Args[1] == "--g04" || os.Args[1] == s05Flag)
	if os.Getpid() != 1 && (!child || os.Getppid() != 1) {
		return errors.New("not guest PID 1 or its test child")
	}

	return requireGuestInit()
}

func requireGuestInit() error {
	if len(os.Args) == 0 || os.Args[0] != initPath {
		return errors.New("unexpected executable")
	}

	marker, err := os.ReadFile("/k8labs-kvm-disposable-v1")
	if err != nil || string(marker) != "k8labs-guest-test-v1\n" {
		return errors.New("missing disposable initramfs marker")
	}

	return nil
}

func guardCmdline() error {
	exe, err := os.Readlink("/proc/self/exe")
	if err != nil || exe != initPath {
		return errors.New("unexpected executable")
	}

	b, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}

	for _, f := range strings.Fields(string(b)) {
		if f == "k8labs.disposable=guest-v1" {
			return nil
		}
	}

	return errors.New("missing disposable kernel marker")
}

func guardChild() error {
	if os.Getppid() != 1 {
		return errors.New("parent is not PID 1")
	}

	exe, err := os.Readlink("/proc/1/exe")
	if err != nil || exe != initPath {
		return errors.New("unexpected PID 1")
	}

	return guardCmdline()
}
