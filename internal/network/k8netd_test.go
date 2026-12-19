package network

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestK8netdArgvUsesUserManager(t *testing.T) {
	k8netd := NewK8netd(testRuntime1000)

	if k8netd.Unit != testUnit {
		t.Fatalf("unit = %q, want %q", k8netd.Unit, testUnit)
	}

	assertArgs(t, k8netd.StartArgs(), []string{wantUser, wantStart, testUnit})
	assertArgs(t, k8netd.StopArgs(), []string{wantUser, wantStop, testUnit})
	assertArgs(t, k8netd.IsActiveArgs(), []string{wantUser, wantIsActive, wantQuiet, testUnit})
}

func TestK8netdRuntimePathsFollowXDGLayout(t *testing.T) {
	k8netd := NewK8netd(testRuntime1000)

	if got := k8netd.Directory(); got != "/run/user/1000/k8snet" {
		t.Fatalf("Directory() = %q", got)
	}

	if got := k8netd.Socket(); got != "/run/user/1000/k8snet/control.sock" {
		t.Fatalf("Socket() = %q", got)
	}
}

func TestK8netdFromEnvironment(t *testing.T) {
	t.Run("default unit and runtime", func(t *testing.T) {
		t.Setenv("XDG_RUNTIME_DIR", testRuntime1000)
		t.Setenv("UID", "1000")

		k8netd := K8netdFromEnvironment("")
		if k8netd.Unit != testUnit || k8netd.RuntimeDir != testRuntime1000 {
			t.Fatalf("k8netd = %+v", k8netd)
		}
	})

	t.Run("configured unit", func(t *testing.T) {
		t.Setenv("XDG_RUNTIME_DIR", testRuntime1000)
		t.Setenv("UID", "1000")

		k8netd := K8netdFromEnvironment(testCustomUnit)
		if k8netd.Unit != testCustomUnit {
			t.Fatalf("unit = %q", k8netd.Unit)
		}

		if got := k8netd.StartArgs()[2]; got != testCustomUnit {
			t.Fatalf("start arg = %q", got)
		}
	})

	t.Run("explicit runtime directory is kept", func(t *testing.T) {
		t.Setenv("XDG_RUNTIME_DIR", testCustomRuntimeDir)
		t.Setenv("UID", "1234")

		if got := K8netdFromEnvironment("").RuntimeDir; got != testCustomRuntimeDir {
			t.Fatalf("runtime dir = %q, want %q", got, testCustomRuntimeDir)
		}
	})

	t.Run("UID fallback when runtime unset", func(t *testing.T) {
		t.Setenv("XDG_RUNTIME_DIR", "")
		t.Setenv("UID", "1234")

		if got := K8netdFromEnvironment("").RuntimeDir; got != "/run/user/1234" {
			t.Fatalf("runtime dir = %q", got)
		}
	})

	t.Run("numeric runtime basename fallback", func(t *testing.T) {
		t.Setenv("XDG_RUNTIME_DIR", "/run/user/1002")
		t.Setenv("UID", "invalid")

		if got := K8netdFromEnvironment("").RuntimeDir; got != "/run/user/1002" {
			t.Fatalf("runtime dir = %q", got)
		}

		if got := defaultRuntimeDir(); got != "/run/user/1002" {
			t.Fatalf("default runtime dir = %q", got)
		}
	})

	t.Run("default fallback", func(t *testing.T) {
		t.Setenv("XDG_RUNTIME_DIR", "")
		t.Setenv("UID", "")

		if got := K8netdFromEnvironment("").RuntimeDir; got != testRuntime1000 {
			t.Fatalf("runtime dir = %q", got)
		}
	})
}

func TestK8netdStartStopAndStatus(t *testing.T) {
	k8netd := NewK8netd(testRuntime1000)
	runner := newFakeRunner()

	if err := k8netd.Start(context.Background(), runner); err != nil {
		t.Fatal(err)
	}

	if err := k8netd.Stop(context.Background(), runner); err != nil {
		t.Fatal(err)
	}

	if !k8netd.IsActive(context.Background(), runner) {
		t.Fatal("unit should report active")
	}

	status := k8netd.Status(context.Background(), runner)
	if status.Unit != testUnit || !status.Active || status.SocketPresent || status.Healthy() {
		t.Fatalf("status = %+v", status)
	}

	if got := status.Directory(); got != "/run/user/1000/k8snet" {
		t.Fatalf("status directory = %q", got)
	}

	assertCalls(t, runner, wantSystemctl, [][]string{
		{wantUser, wantStart, testUnit},
		{wantUser, wantStop, testUnit},
		{wantUser, wantIsActive, wantQuiet, testUnit},
		{wantUser, wantIsActive, wantQuiet, testUnit},
	})
}

func TestK8netdStatusReportsSocket(t *testing.T) {
	root := t.TempDir()
	k8netd := NewK8netd(root)
	runner := newFakeRunner()

	status := k8netd.Status(context.Background(), runner)
	if status.SocketPresent || status.Healthy() {
		t.Fatalf("status without socket = %+v", status)
	}

	runtimeDir := filepath.Join(root, RuntimeDirectory)
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(runtimeDir, ControlSocket), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	status = k8netd.Status(context.Background(), runner)
	if !status.SocketPresent || !status.Healthy() {
		t.Fatalf("status with socket = %+v", status)
	}

	if status.Socket != filepath.Join(runtimeDir, ControlSocket) {
		t.Fatalf("socket = %q", status.Socket)
	}

	if status.Directory() != runtimeDir {
		t.Fatalf("directory = %q, want %q", status.Directory(), runtimeDir)
	}
}

func TestK8netdInactiveAndErrors(t *testing.T) {
	k8netd := NewK8netd(t.TempDir())
	runner := newFakeRunner().failing(wantSystemctl, testSystemctlExit3)

	if k8netd.IsActive(context.Background(), runner) {
		t.Fatal("inactive unit reported active")
	}

	status := k8netd.Status(context.Background(), runner)
	if status.Active || status.Healthy() {
		t.Fatalf("status = %+v", status)
	}

	err := k8netd.Start(context.Background(), runner)
	requireErrorContains(t, err, "failed to start "+testUnit, "is k8netd installed as a user unit?")

	err = k8netd.Stop(context.Background(), runner)
	requireErrorContains(t, err, "failed to stop "+testUnit)

	for _, reason := range []string{testNotLoaded, testPlainNotLoaded} {
		t.Run(reason, func(t *testing.T) {
			tolerant := newFakeRunner().failing(wantSystemctl, reason)
			if err := k8netd.Stop(context.Background(), tolerant); err != nil {
				t.Fatalf("stop refused missing unit: %v", err)
			}
		})
	}
}

func TestK8netdConfiguredAndZeroUnitArgs(t *testing.T) {
	k8netd := K8netd{Unit: testCustomUnit, RuntimeDir: testRuntime1000}
	assertArgs(t, k8netd.StartArgs(), []string{wantUser, wantStart, testCustomUnit})

	zeroUnit := K8netd{RuntimeDir: testRuntime1000}
	assertArgs(t, zeroUnit.StopArgs(), []string{wantUser, wantStop, testUnit})
}

func TestK8netdCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	k8netd := NewK8netd(t.TempDir())
	runner := newFakeRunner()

	if err := k8netd.Start(ctx, runner); !errors.Is(err, context.Canceled) {
		t.Fatalf("start error = %v, want context.Canceled", err)
	}

	if err := k8netd.Stop(ctx, runner); !errors.Is(err, context.Canceled) {
		t.Fatalf("stop error = %v, want context.Canceled", err)
	}

	if k8netd.IsActive(ctx, runner) {
		t.Fatal("cancelled is-active reported active")
	}

	if len(runner.calls) != 0 {
		t.Fatalf("cancelled calls invoked runner: %v", runner.calls)
	}
}
