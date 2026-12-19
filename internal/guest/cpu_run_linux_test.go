//go:build linux

package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestCPUBlockSharedBarrierAndDeadline(t *testing.T) {
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("C compiler unavailable")
	}

	dir := t.TempDir()
	binary := filepath.Join(dir, "cpu_burn")

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	compiler := exec.CommandContext(
		ctx,
		cc,
		"-O2",
		"-pthread",
		"../../research/sched-core-modes/experiments/cpu_burn.c",
		"-o",
		binary,
	)
	if out, err := compiler.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v %s", err, out)
	}

	b, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(b)
	m := CPUManifest{
		BinarySHA256: hex.EncodeToString(sum[:]),
		Workers:      []CPUWorker{{Threads: 1, DurationMillis: 20}, {Threads: 1, DurationMillis: 20}},
		Expires:      time.Now().Add(5 * time.Second),
	}

	attempt := filepath.Join(dir, "attempt")
	if err = os.Mkdir(attempt, 0o700); err != nil {
		t.Fatal(err)
	}

	if err = RunCPUBlock(ctx, binary, hex.EncodeToString(sum[:]), attempt, m); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"worker-000.json", "worker-001.json"} {
		if _, err = os.Stat(filepath.Join(attempt, name)); err != nil {
			t.Fatal(err)
		}
	}

	if _, err = os.Stat(filepath.Join(attempt, "start")); !os.IsNotExist(err) {
		t.Fatal("barrier not removed")
	}

	if err = RunCPUBlock(ctx, binary, hex.EncodeToString(sum[:]), attempt, m); err == nil {
		t.Fatal("existing output allowed replay")
	}

	timeoutDir := filepath.Join(dir, "timeout")
	if err = os.Mkdir(timeoutDir, 0o700); err != nil {
		t.Fatal(err)
	}

	m.Workers = []CPUWorker{{Threads: 1, DurationMillis: 5000}}

	m.Expires = time.Now().Add(50 * time.Millisecond)
	if err = RunCPUBlock(ctx, binary, hex.EncodeToString(sum[:]), timeoutDir, m); err == nil {
		t.Fatal("deadline ignored")
	}

	if _, err = os.Stat(filepath.Join(timeoutDir, "start")); !os.IsNotExist(err) {
		t.Fatal("barrier remains after deadline")
	}

	m.Expires = time.Now().Add(5 * time.Second)
	m.BinarySHA256 = hex.EncodeToString(make([]byte, 32))

	other := filepath.Join(dir, "other")
	if err = os.Mkdir(other, 0o700); err != nil {
		t.Fatal(err)
	}

	if err = RunCPUBlock(ctx, binary, hex.EncodeToString(sum[:]), other, m); err == nil {
		t.Fatal("wrong digest accepted")
	}
}

func TestWorkerLeaseSurvivesParentClose(t *testing.T) {
	dir := t.TempDir()

	lease, err := acquireWorkers(dir)
	if err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("/bin/sleep", "0.1")

	cmd.ExtraFiles = []*os.File{lease}
	if err = cmd.Start(); err != nil {
		t.Fatal(errors.Join(err, lease.Close()))
	}

	if err = lease.Close(); err != nil {
		t.Fatal(err)
	}

	gone, err := WorkersGone(dir)
	if err != nil || gone {
		if e := cmd.Process.Kill(); e != nil {
			t.Error(e)
		}
		// A killed child normally exits unsuccessfully; Wait reaps it.
		_ = cmd.Wait()

		t.Fatalf("lease released while child alive: gone=%v err=%v", gone, err)
	}

	if err = cmd.Wait(); err != nil {
		t.Fatal(err)
	}

	gone, err = WorkersGone(dir)
	if err != nil || !gone {
		t.Fatalf("lease still held: gone=%v err=%v", gone, err)
	}
}
