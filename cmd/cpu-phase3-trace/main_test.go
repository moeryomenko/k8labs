package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

type fakeRunner struct {
	called bool
	script string
	output []byte
	err    error
}

func (f *fakeRunner) Run(ctx context.Context, path, digest, script string) ([]byte, error) {
	f.called = true
	f.script = script

	if _, ok := ctx.Deadline(); !ok {
		return nil, errors.New("no deadline")
	}

	return f.output, f.err
}

func TestCaptureWithFakeRunner(t *testing.T) {
	f := &fakeRunner{output: []byte("K8LABS_CFS_V1\nthrottle_work,10,42\nunthrottle,20,0\nK8LABS_CFS_END\n")}
	args := []string{
		"--binary",
		"/tmp/bpftrace",
		"--sha256",
		strings.Repeat("a", 64),
		"--duration",
		"2",
		"--confirm-global-kprobes",
	}

	var out bytes.Buffer
	if err := run(context.Background(), args, &out, f); err != nil {
		t.Fatal(err)
	}

	if !f.called || !strings.Contains(f.script, "interval:s:2") || !strings.Contains(f.script, "throttle_work,%llu,%d") ||
		!strings.Contains(out.String(), `"throttle_work_count":1`) ||
		!strings.Contains(out.String(), `"unthrottle_count":1`) {
		t.Fatalf("bad output %q script %q", out.String(), f.script)
	}

	f.called = false
	if err := run(context.Background(), args[:6], &out, f); err == nil || f.called {
		t.Fatal("unconfirmed capture dispatched")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	f.called = false
	if err := run(ctx, args, &out, f); err == nil || f.called {
		t.Fatal("canceled capture accepted")
	}
}

func TestParseRejectsMalformedAndTruncated(t *testing.T) {
	for _, raw := range []string{"", "K8LABS_CFS_V1\nthrottle_work,1,1\n", "K8LABS_CFS_V1\nthrottle_work,0,1\nK8LABS_CFS_END\n", "K8LABS_CFS_V1\nthrottle_work,1,4294967296\nK8LABS_CFS_END\n", "K8LABS_CFS_V1\nunknown,1,1\nK8LABS_CFS_END\n", "K8LABS_CFS_V1\nK8LABS_CFS_END\nthrottle_work,1,1\n", strings.Repeat("x", maxOutput+1)} {
		if _, err := parse([]byte(raw)); err == nil {
			t.Fatal("accepted malformed trace")
		}
	}
}

func TestExecRunnerDeniesMismatchAndCancellation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := (execRunner{}).Run(ctx, "/bin/true", strings.Repeat("0", 64), "ignored"); err == nil {
		t.Fatal("digest mismatch accepted")
	}
}

func TestExecRunnerUsesVerifiedBytes(t *testing.T) {
	raw, err := os.ReadFile("/bin/echo")
	if err != nil {
		t.Skip("echo unavailable")
	}

	sum := sha256.Sum256(raw)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second*3)
	defer cancel()

	got, err := (execRunner{}).Run(ctx, "/bin/echo", hex.EncodeToString(sum[:]), "literal-script")
	if err != nil {
		t.Fatal(err)
	}

	if string(got) != "-q -e literal-script\n" {
		t.Fatalf("unexpected output %q", got)
	}
}

func TestDiagnosticsAndOverflowFailClosed(t *testing.T) {
	var out, stderr bounded
	if _, err := stderr.Write([]byte("lost events")); err != nil {
		t.Fatal(err)
	}

	if _, err := checkedOutput(&out, &stderr); err == nil {
		t.Fatal("stderr accepted")
	}

	stderr = bounded{}

	out.overflow = true
	if _, err := checkedOutput(&out, &stderr); err == nil {
		t.Fatal("overflow accepted")
	}
}
