package vmvalidation

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type fakeFence struct {
	calls int
	err   error
}

func (f *fakeFence) Check(context.Context) error { f.calls++; return f.err }
func inputs(t *testing.T) (Inputs, *fakeFence) {
	t.Helper()
	dir := t.TempDir()
	write := func(name string, b []byte) (string, string) {
		t.Helper()

		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, b, 0o700); err != nil {
			t.Fatal(err)
		}

		sum := sha256.Sum256(b)

		return path, fmt.Sprintf("%x", sum)
	}
	bin, binSHA := write("binary", []byte("mock binary"))
	fw, fwSHA := write("firmware", []byte("firmware"))
	disk, diskSHA := write("disk", []byte(strings.Repeat("d", 512)))
	fence := &fakeFence{}

	return Inputs{
		Binary:         bin,
		Firmware:       fw,
		RawDisk:        disk,
		BinarySHA256:   binSHA,
		FirmwareSHA256: fwSHA,
		RawSHA256:      diskSHA,
		TempRoot:       t.TempDir(),
		Fence:          fence,
	}, fence
}

func TestPreflightOffline(t *testing.T) {
	root := t.TempDir()

	r := Preflight(root, false, false)
	if r.Status != "FAIL" || len(r.Errors) != 5 || r.EnvironmentOK {
		t.Fatalf("report %+v", r)
	}

	for _, p := range []string{r.Artifacts.Firmware, r.Artifacts.UKI, r.Artifacts.QCOW2} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}

		if err := os.WriteFile(p, []byte("test"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	r = Preflight(root, true, true)
	if r.Status != "PASS" || len(r.Errors) != 0 {
		t.Fatalf("report %+v", r)
	}
}

func TestInjectedBootWitness(t *testing.T) {
	in, fence := inputs(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	original, err := os.ReadFile(in.RawDisk)
	if err != nil {
		t.Fatal(err)
	}

	calls := 0

	result, err := RunQualified(ctx, in, func(ctx context.Context, r Request) (ProcessResult, error) {
		calls++

		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("missing deadline")
		}

		if r.Disk == in.RawDisk || !strings.HasPrefix(r.Disk, r.Workspace+string(filepath.Separator)) {
			t.Fatal("disk is not private")
		}

		if err := os.WriteFile(r.Disk, []byte("modified"), 0o600); err != nil {
			t.Fatal(err)
		}

		return ProcessResult{ExitCode: 0, Serial: "K8LABS-BOOT-READY:" + r.Nonce + "\n"}, nil
	})
	if err != nil || result.ExitCode != 0 || calls != 1 || fence.calls != 2 {
		t.Fatalf("result=%+v calls=%d fence=%d err=%v", result, calls, fence.calls, err)
	}

	after, err := os.ReadFile(in.RawDisk)
	if err != nil || !bytes.Equal(after, original) {
		t.Fatal("original disk changed")
	}
}

func TestUnwitnessedNonzeroCancelledAndWrongHashFail(t *testing.T) {
	in, _ := inputs(t)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	for _, tc := range []struct {
		name   string
		runner Runner
	}{{"zero exit without witness", func(context.Context, Request) (ProcessResult, error) { return ProcessResult{}, nil }}, {"nonzero with witness", func(_ context.Context, r Request) (ProcessResult, error) {
		return ProcessResult{ExitCode: 1, Serial: "K8LABS-BOOT-READY:" + r.Nonce}, nil
	}}, {"timeout", func(context.Context, Request) (ProcessResult, error) {
		return ProcessResult{}, context.DeadlineExceeded
	}}} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := RunQualified(ctx, in, tc.runner); err == nil {
				t.Fatal("accepted unqualified execution")
			}
		})
	}

	in.RawSHA256 = strings.Repeat("0", 64)

	calls := 0
	if _, err := RunQualified(ctx, in, func(context.Context, Request) (ProcessResult, error) { calls++; return ProcessResult{}, nil }); err == nil ||
		calls != 0 {
		t.Fatal("invalid hash invoked runner")
	}

	cancelled, stop := context.WithCancel(ctx)
	stop()

	if _, err := RunQualified(cancelled, in, func(context.Context, Request) (ProcessResult, error) {
		t.Fatal("cancelled runner invoked")
		return ProcessResult{}, nil
	}); err == nil {
		t.Fatal("ignored cancellation")
	}
}
