//go:build linux

package ownership

import (
	"context"
	"errors"
	"os"
	"syscall"
	"testing"
)

func TestLeaseCheckRejectsReboundLock(t *testing.T) {
	dir := t.TempDir()
	scope := []Scope{{Host, "host"}}
	ctx := context.Background()

	lease, err := AcquireLease(ctx, dir, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()

	if err := lease.Check(ctx); err != nil {
		t.Fatal(err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	cancel()

	if err := lease.Check(cancelled); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled check: %v", err)
	}

	path := lease.Files()[0].Name()
	if err := os.Rename(path, path+".previous"); err != nil {
		t.Fatal(err)
	}

	replacement, err := AcquireLease(ctx, dir, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer replacement.Release()

	if err := lease.Check(ctx); err == nil {
		t.Fatal("accepted a lease on the previous inode")
	}

	replacement.Release()

	if err := replacement.Check(ctx); err == nil {
		t.Fatal("accepted a released lease")
	}
}

func TestAcquireLeaseRejectsUnsafeExistingLock(t *testing.T) {
	dir := t.TempDir()
	scope := []Scope{{Host, "host"}}
	ctx := context.Background()

	lease, err := AcquireLease(ctx, dir, scope)
	if err != nil {
		t.Fatal(err)
	}

	path := lease.Files()[0].Name()
	lease.Release()

	if err := os.Link(path, path+".linked"); err != nil {
		t.Fatal(err)
	}

	assertLeaseRejected(t, dir, scope)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}

	assertLeaseRejected(t, dir, scope)
}

func assertLeaseRejected(t *testing.T, dir string, scope []Scope) {
	t.Helper()

	lease, err := AcquireLease(t.Context(), dir, scope)
	if err == nil {
		lease.Release()
		t.Fatal("acquired an unsafe lock")
	}
}
