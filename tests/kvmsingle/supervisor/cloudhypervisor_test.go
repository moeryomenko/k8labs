package main

import (
	"context"
	"reflect"
	"syscall"
	"testing"
)

func TestCloudHypervisorArgs(t *testing.T) {
	got := cloudHypervisorArgs("/private")

	want := []string{
		"--cpus", "boot=6", "--memory", "size=8192M",
		"--firmware", "/private/CLOUDHV.fd",
		"--platform", "system_serial_number=K8LABS-SINGLE-DISPOSABLE-v1",
		"--serial", "file=/private/serial.log", "--console", "file=/private/evidence.log",
		chDiskFlag, "path=/private/root.raw,image_type=raw,readonly=off",
		chDiskFlag, "path=/private/seed.iso,image_type=raw,readonly=on",
		chDiskFlag, "path=/private/bundle.iso,image_type=raw,readonly=on",
		"--guest-reset-action", "exit-vmm",
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("unexpected hypervisor arguments: %q", got)
	}
}

func TestBackendCommandSelection(t *testing.T) {
	ctx := context.Background()

	cmd, err := backendCommand(ctx, "/tmp/k8labs-kvm-single.test", "cloud-hypervisor")
	if err != nil {
		t.Fatal(err)
	}

	if cmd.Path != "/tmp/k8labs-kvm-single.test/cloud-hypervisor" {
		t.Fatal(cmd.Path)
	}

	if !reflect.DeepEqual(cmd.Args[1:], cloudHypervisorArgs("/tmp/k8labs-kvm-single.test")) {
		t.Fatal(cmd.Args)
	}

	if cmd.SysProcAttr == nil || !cmd.SysProcAttr.Setsid || cmd.SysProcAttr.Pdeathsig != syscall.SIGKILL || cmd.Cancel == nil || len(cmd.ExtraFiles) != 1 {
		t.Fatal("containment missing")
	}

	if _, err := backendCommand(ctx, "/tmp/k8labs-kvm-single.test", "unknown"); err == nil {
		t.Fatal("unknown backend accepted")
	}
}
