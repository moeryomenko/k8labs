//go:build linux

package guest

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestCPUMonitorHelper(t *testing.T) {
	if os.Getenv("K8LABS_TEST_MONITOR") != "yes" {
		return
	}

	s := CPUService{
		Root:           os.Getenv("K8LABS_TEST_ROOT"),
		Binary:         os.Getenv("K8LABS_TEST_BINARY"),
		ApprovedDigest: os.Getenv("K8LABS_TEST_DIGEST"),
		Now:            time.Now,
	}
	if err := s.Monitor(context.Background(), os.Getenv("K8LABS_TEST_TOKEN")); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	os.Exit(0)
}

func TestCPUServiceDetachedLifecycle(t *testing.T) {
	cc, err := exec.LookPath("cc")
	if err != nil {
		t.Skip("C compiler unavailable")
	}

	base := t.TempDir()
	binary := filepath.Join(base, "cpu")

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

	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	s := CPUService{Root: base, Binary: binary, ApprovedDigest: digest, Now: time.Now}
	s.Launch = func(token string) error {
		cmd := exec.Command(exe, "-test.run=^TestCPUMonitorHelper$")
		cmd.Env = []string{
			"K8LABS_TEST_MONITOR=yes",
			"K8LABS_TEST_ROOT=" + base,
			"K8LABS_TEST_BINARY=" + binary,
			"K8LABS_TEST_DIGEST=" + digest,
			"K8LABS_TEST_TOKEN=" + token,
			"GORACE=atexit_sleep_ms=0",
		}
		cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

		if err := cmd.Start(); err != nil {
			return err
		}

		return cmd.Process.Release()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()

	newRequest := func(id string, duration int64, expiry time.Duration) Request {
		return Request{
			Version:   Version,
			Method:    Prepare,
			Identity:  Identity{RunID: "run", AttemptID: id, OperationID: "op", BootID: strings.TrimSpace(string(boot))},
			Deadline:  time.Now().Add(7 * time.Second),
			Operation: "cpu-burn",
			CPU: &CPUManifest{
				BinarySHA256: digest,
				Workers:      []CPUWorker{{Threads: 1, DurationMillis: duration}, {Threads: 1, DurationMillis: duration}},
				Expires:      time.Now().Add(expiry),
			},
		}
	}

	r := newRequest("done", 20, 3*time.Second)
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	r.Method = Start

	r.CPU = nil
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	if _, err = s.Handle(ctx, r); err == nil {
		t.Fatal("duplicate dispatch")
	}

	r.Method = Inspect
	for {
		state, e := s.Handle(ctx, r)
		if e != nil {
			t.Fatal(e)
		}

		if state == "complete" {
			break
		}

		if ctx.Err() != nil {
			t.Fatal("monitor did not complete")
		}

		time.Sleep(10 * time.Millisecond)
	}

	r.Method = Collect
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	evidence, err := s.Evidence(ctx, r)
	if err != nil || len(evidence) != 2 || validateArtifacts(evidence) != nil {
		t.Fatalf("invalid evidence: %v %v", evidence, err)
	}

	r.Method = Stop
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	r.Method = Restore
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	r = newRequest("crash", 5000, 3*time.Second)
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	r.Method = Start

	r.CPU = nil
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	crashToken, _ := s.token(r.Identity)

	crashDir, _ := s.dir(crashToken)
	for !exists(filepath.Join(crashDir, "start")) {
		if ctx.Err() != nil {
			t.Fatal("barrier not published")
		}

		time.Sleep(10 * time.Millisecond)
	}

	var monitor ProcessIdentity
	if err = readJSON(filepath.Join(crashDir, "monitor.json"), &monitor); err != nil {
		t.Fatal(err)
	}

	if err = Fence(monitor); err != nil {
		t.Fatal(err)
	}

	r.Method = Restore
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	gone, err := WorkersGone(crashDir)
	if err != nil || !gone {
		t.Fatalf("crashed monitor left workers: %v %v", gone, err)
	}

	r.Method = Collect
	if _, err = s.Handle(ctx, r); err == nil {
		t.Fatal("crashed measurement accepted")
	}

	r = newRequest("watchdog", 5000, 350*time.Millisecond)
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	r.Method = Start

	r.CPU = nil
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	token, _ := s.token(r.Identity)

	dir, _ := s.dir(token)
	for !exists(filepath.Join(dir, "monitor.json")) {
		if ctx.Err() != nil {
			t.Fatal("monitor did not start")
		}

		time.Sleep(10 * time.Millisecond)
	}

	time.Sleep(500 * time.Millisecond)

	r.Method = Collect
	if _, err = s.Handle(ctx, r); err == nil {
		t.Fatal("expired workload accepted")
	}

	r.Method = Restore
	if _, err = s.Handle(ctx, r); err != nil {
		t.Fatal(err)
	}

	gone, err = WorkersGone(dir)
	if err != nil || !gone {
		t.Fatalf("workers still present: %v %v", gone, err)
	}
}
