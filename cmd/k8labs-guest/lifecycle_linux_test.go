//go:build linux

package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/guest"
)

func TestGuestMonitorHelper(t *testing.T) {
	if os.Getenv("GUEST_MONITOR_TEST") != "yes" {
		return
	}

	s := guest.CPUService{
		Root:           os.Getenv("GUEST_ROOT"),
		Binary:         os.Getenv("GUEST_BINARY"),
		ApprovedDigest: os.Getenv("GUEST_DIGEST"),
		Now:            time.Now,
	}
	if err := s.Monitor(context.Background(), os.Getenv("GUEST_TOKEN")); err != nil {
		os.Exit(1)
	}

	os.Exit(0)
}

func TestTypedGuestLifecycleOverFakeSSH(t *testing.T) {
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("C compiler unavailable")
	}

	dir := t.TempDir()
	binary := filepath.Join(dir, "cpu")

	compile := exec.Command(cc, "-O2", "-pthread", "../../research/sched-core-modes/experiments/cpu_burn.c", "-o", binary)
	if out, err := compile.CombinedOutput(); err != nil {
		t.Fatalf("compile: %v %s", err, out)
	}

	b, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(b)
	digest := hex.EncodeToString(sum[:])

	bootData, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}

	boot := strings.TrimSpace(string(bootData))

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	svc := guest.CPUService{Root: dir, Binary: binary, ApprovedDigest: digest, Now: time.Now}
	svc.Launch = func(token string) error {
		cmd := exec.Command(exe, "-test.run=^TestGuestMonitorHelper$")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

		cmd.Env = []string{
			"GUEST_MONITOR_TEST=yes",
			"GUEST_ROOT=" + dir,
			"GUEST_BINARY=" + binary,
			"GUEST_DIGEST=" + digest,
			"GUEST_TOKEN=" + token,
			"GORACE=atexit_sleep_ms=0",
		}
		if err := cmd.Start(); err != nil {
			return err
		}

		return cmd.Process.Release()
	}
	deadline := time.Now().Add(8 * time.Second)

	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()

	ssh := guest.SSH{
		Binary:     "/usr/bin/ssh",
		KnownHosts: "/trusted/known_hosts",
		PrivateKey: "/trusted/key",
		Target:     "guest@node",
		Run: func(ctx context.Context, p execx.Request) (execx.Result, error) {
			var out bytes.Buffer

			err := runConfigured(
				ctx,
				bytes.NewReader(p.Stdin),
				&out,
				func(context.Context) (string, error) { return boot, nil },
				time.Now,
				func() (guest.CPUService, error) { return svc, nil },
			)

			return execx.Result{Stdout: out.Bytes()}, err
		},
	}

	r := guest.Request{
		Version:   guest.Version,
		Method:    guest.Prepare,
		Operation: "cpu-burn",
		Identity:  guest.Identity{RunID: "r", AttemptID: "a", OperationID: "o", BootID: boot},
		Deadline:  deadline,
		CPU: &guest.CPUManifest{
			BinarySHA256: digest,
			Workers:      []guest.CPUWorker{{Threads: 1, DurationMillis: 20}, {Threads: 1, DurationMillis: 20}},
			Expires:      time.Now().Add(4 * time.Second),
		},
	}
	if _, err = ssh.Call(ctx, r); err != nil {
		t.Fatal(err)
	}

	r.CPU = nil

	r.Method = guest.Start
	if _, err = ssh.Call(ctx, r); err != nil {
		t.Fatal(err)
	}

	r.Method = guest.Inspect
	for {
		resp, e := ssh.Call(ctx, r)
		if e != nil {
			t.Fatal(e)
		}

		if resp.State == "complete" {
			break
		}

		if ctx.Err() != nil {
			t.Fatal("incomplete run")
		}

		time.Sleep(10 * time.Millisecond)
	}

	r.Method = guest.Collect

	resp, err := ssh.Call(ctx, r)
	if err != nil || len(resp.Evidence) != 2 {
		raw, _ := json.Marshal(resp)
		t.Fatalf("collect %s %v", raw, err)
	}

	r.Method = guest.Stop
	if _, err = ssh.Call(ctx, r); err != nil {
		t.Fatal(err)
	}

	r.Method = guest.Restore
	if _, err = ssh.Call(ctx, r); err != nil {
		t.Fatal(err)
	}
}
