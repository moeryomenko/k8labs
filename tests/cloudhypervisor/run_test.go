package cloudhypervisor

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRefusesWithoutOptIn(t *testing.T) {
	cmd := exec.Command("bash", "run.sh")

	cmd.Env = append(os.Environ(), "K8LABS_CH_TEST=0")

	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "Set K8LABS_CH_TEST=1") {
		t.Fatalf("expected opt-in refusal: %v: %s", err, out)
	}
}

func TestRefusesUnpinnedInputs(t *testing.T) {
	root := t.TempDir()
	kernel := filepath.Join(root, "kernel")

	hypervisor := filepath.Join(root, "hypervisor")
	for _, path := range []string{kernel, hypervisor} {
		if err := os.WriteFile(path, []byte("not a pinned input"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	cmd := exec.Command("bash", "run.sh")

	cmd.Env = append(os.Environ(), "K8LABS_CH_TEST=1", "K8LABS_CH_KERNEL="+kernel, "K8LABS_CH_BINARY="+hypervisor)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("accepted unpinned inputs: %s", out)
	}
}

func TestHistoricalLaunchersRequireLegacyOptIn(t *testing.T) {
	for _, launcher := range []string{"kvmguest", "kvmdisk", "kvmssh", "kvmsingle"} {
		t.Run(launcher, func(t *testing.T) {
			cmd := exec.Command("bash", filepath.Join("..", launcher, "run.sh"))

			cmd.Env = append(os.Environ(), "K8LABS_LEGACY_QEMU=0")

			out, err := cmd.CombinedOutput()
			if err == nil || !strings.Contains(string(out), "Historical QEMU launcher") {
				t.Fatalf("expected legacy refusal: %v: %s", err, out)
			}
		})
	}
}

func TestDiskRefusesWithoutOptIn(t *testing.T) {
	cmd := exec.Command("bash", "disk.sh")

	cmd.Env = append(os.Environ(), "K8LABS_CH_DISK_TEST=0")

	out, err := cmd.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "K8LABS_CH_DISK_TEST=1") {
		t.Fatalf("expected opt-in refusal: %v: %s", err, out)
	}
}
