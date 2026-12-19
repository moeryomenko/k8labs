//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

type failAtFence struct{ calls, failAt int }

func (f *failAtFence) Check(context.Context) error {
	f.calls++
	if f.calls == f.failAt {
		return errors.New("lost fence")
	}

	return nil
}

func TestPublishServerRotationRetainsPreviousIdentity(t *testing.T) {
	now := time.Now()

	old, err := NewCertificates(exampleHostIP, now)
	if err != nil {
		t.Fatal(err)
	}

	updated, err := RotateServer(old, "192.0.2.3", now)
	if err != nil {
		t.Fatal(err)
	}

	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := PublishCredentials(ctx, parent, old, exampleHostIP, now, &fakeFence{}); err != nil {
		t.Fatal(err)
	}

	result, err := PublishServerRotation(ctx, parent, exampleHostIP, "192.0.2.3", old, updated, now, &fakeFence{})
	if err != nil {
		t.Fatal(err)
	}

	active, err := os.ReadFile(filepath.Join(result.Current, "server.crt"))
	if err != nil || !bytes.Equal(active, updated.ServerCert) {
		t.Fatal("new server certificate not active")
	}

	previous, err := os.ReadFile(filepath.Join(result.Previous, "server.crt"))
	if err != nil || !bytes.Equal(previous, old.ServerCert) {
		t.Fatal("previous certificate not retained")
	}

	inspected, phase, err := InspectServerRotation(ctx, parent, filepath.Base(result.Journal), old, updated, &fakeFence{})
	if err != nil || phase != statusExchanged || inspected != result {
		t.Fatalf("inspect: %+v %q %v", inspected, phase, err)
	}

	if _, err := PublishServerRotation(ctx, parent, exampleHostIP, "192.0.2.3", old, updated, now, &fakeFence{}); err == nil {
		t.Fatal("stale current identity accepted")
	}

	if _, _, err := InspectServerRotation(ctx, parent, "../escape", old, updated, &fakeFence{}); err == nil {
		t.Fatal("unsafe journal name accepted")
	}

	fd, err := unix.Open(parent, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	if err := unix.Renameat2(fd, "tls", fd, filepath.Base(result.Previous), unix.RENAME_EXCHANGE); err != nil {
		_ = unix.Close(fd)

		t.Fatal(err)
	}

	if err := unix.Close(fd); err != nil {
		t.Fatal(err)
	}

	if _, phase, err := InspectServerRotation(ctx, parent, filepath.Base(result.Journal), old, updated, &fakeFence{}); err != nil ||
		phase != statusStaged {
		t.Fatalf("inspect staged: %s %v", phase, err)
	}

	if err := FinalizeServerRotation(ctx, parent, filepath.Base(result.Journal), old, updated, &fakeFence{}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(result.Previous); !os.IsNotExist(err) {
		t.Fatal("staged credentials not removed")
	}

	if _, err := os.Stat(result.Journal); !os.IsNotExist(err) {
		t.Fatal("resolved journal not removed")
	}
}

func TestRotationReportsExchangeWhenFenceIsLost(t *testing.T) {
	now := time.Now()

	old, err := NewCertificates(exampleHostIP, now)
	if err != nil {
		t.Fatal(err)
	}

	updated, err := RotateServer(old, "192.0.2.3", now)
	if err != nil {
		t.Fatal(err)
	}

	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	if _, err := PublishCredentials(ctx, parent, old, exampleHostIP, now, &fakeFence{}); err != nil {
		t.Fatal(err)
	}

	result, err := PublishServerRotation(
		ctx,
		parent,
		exampleHostIP,
		"192.0.2.3",
		old,
		updated,
		now,
		&failAtFence{failAt: 9},
	)
	if err == nil || result.Current == "" || result.Previous == "" || result.Journal == "" {
		t.Fatalf("exchange uncertainty lost: %+v %v", result, err)
	}

	if _, err := os.Stat(filepath.Join(result.Previous, "server.key")); err != nil {
		t.Fatal("previous credentials not retained", err)
	}

	if _, phase, err := InspectServerRotation(ctx, parent, filepath.Base(result.Journal), old, updated, &fakeFence{}); err != nil ||
		phase != statusExchanged {
		t.Fatalf("inspect after lost fence: %s %v", phase, err)
	}

	if err := FinalizeServerRotation(ctx, parent, filepath.Base(result.Journal), old, updated, &failAtFence{failAt: 3}); err == nil {
		t.Fatal("cleanup ignored fence loss")
	}

	if _, phase, err := InspectServerRotation(ctx, parent, filepath.Base(result.Journal), old, updated, &fakeFence{}); err != nil ||
		phase != "cleanup-pending-new" {
		t.Fatalf("inspect interrupted cleanup: %s %v", phase, err)
	}

	if err := FinalizeServerRotation(ctx, parent, filepath.Base(result.Journal), old, updated, &fakeFence{}); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(result.Journal); !os.IsNotExist(err) {
		t.Fatal("resolved journal not removed")
	}
}
