package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStageServiceWithoutInstallation(t *testing.T) {
	raw, err := os.ReadFile("/usr/bin/echo")
	if err != nil {
		t.Skip("echo unavailable")
	}

	sum := sha256.Sum256(raw)
	hash := hex.EncodeToString(sum[:])
	d := t.TempDir()

	binary := filepath.Join(d, "echo")
	if err = os.WriteFile(binary, raw, 0o700); err != nil {
		t.Fatal(err)
	}

	script, err := filepath.Abs("../../research/cpu-limits/phase3/systemd/install.sh")
	if err != nil {
		t.Fatal(err)
	}

	stage := filepath.Join(d, "stage")

	args := []string{
		script,
		"--stage",
		stage,
		"--binary",
		binary,
		"--binary-sha256",
		hash,
		"--bpftrace",
		binary,
		"--bpftrace-sha256",
		hash,
		"--duration",
		"7",
	}
	if out, err := exec.Command("bash", args...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v", out, err)
	}

	for _, rel := range []string{"usr/local/bin/cpu-phase3-trace", "etc/k8labs/cpu-phase3-trace.env", "etc/systemd/system/bpf-tracer.service"} {
		if _, err = os.Stat(filepath.Join(stage, rel)); err != nil {
			t.Fatal(err)
		}
	}

	if out, err := exec.Command("bash", args...).CombinedOutput(); err == nil || !strings.Contains(string(out), "exists") {
		t.Fatal("existing stage accepted", string(out))
	}

	bad := append([]string(nil), args...)
	bad[2] = filepath.Join(d, "bad")

	bad[6] = strings.Repeat("0", 64)
	if _, err := exec.Command("bash", bad...).CombinedOutput(); err == nil {
		t.Fatal("digest mismatch accepted")
	}

	if _, err = os.Stat(bad[2]); !os.IsNotExist(err) {
		t.Fatal("invalid inputs created stage")
	}

	for _, duration := range []string{"008", "010"} {
		bad = append([]string(nil), args...)
		bad[2] = filepath.Join(d, "bad-duration-"+duration)

		bad[len(bad)-1] = duration
		if _, err := exec.Command("bash", bad...).CombinedOutput(); err == nil {
			t.Fatalf("accepted duration %s", duration)
		}

		if _, err := os.Stat(bad[2]); !os.IsNotExist(err) {
			t.Fatal("invalid duration created stage")
		}
	}

	bad = append([]string(nil), args...)
	bad[2] = filepath.Join(d, "bad-path")

	bad[8] = strings.Replace(binary, "/", "//", 1)
	if _, err := exec.Command("bash", bad...).CombinedOutput(); err == nil {
		t.Fatal("accepted noncanonical bpftrace")
	}

	if _, err := os.Stat(bad[2]); !os.IsNotExist(err) {
		t.Fatal("invalid path created stage")
	}
}
