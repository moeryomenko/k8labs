//go:build linux

package hostagent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPublishCredentialsInPrivateScratch(t *testing.T) {
	now := time.Now()

	bundle, err := NewCertificates(exampleHostIP, now)
	if err != nil {
		t.Fatal(err)
	}

	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	fence := &fakeFence{}

	dir, err := PublishCredentials(ctx, parent, bundle, exampleHostIP, now, fence)
	if err != nil {
		t.Fatal(err)
	}

	if dir != filepath.Join(parent, "tls") || fence.calls < 2 {
		t.Fatal("incorrect publication or missing fence")
	}

	for _, name := range []string{"ca.crt", "ca.key", "server.crt", "server.key", "manager.crt", "manager.key"} {
		info, err := os.Lstat(filepath.Join(dir, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Fatalf("unsafe credential %s: %v", name, err)
		}
	}

	if _, err := PublishCredentials(ctx, parent, bundle, exampleHostIP, now, fence); err == nil {
		t.Fatal("existing credentials overwritten")
	}

	if _, err := PublishCredentials(ctx, parent, bundle, "192.0.2.3", now, fence); err == nil {
		t.Fatal("mismatched address accepted")
	}

	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 1 || entries[0].Name() != "tls" {
		t.Fatalf("unexpected scratch residue: %v %v", entries, err)
	}
}

func TestPublishCredentialsRejectsCancellationAndUnsafeParents(t *testing.T) {
	now := time.Now()

	bundle, err := NewCertificates(exampleHostIP, now)
	if err != nil {
		t.Fatal(err)
	}

	parent := t.TempDir()
	if err := os.Chmod(parent, 0o700); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	cancel()

	fence := &fakeFence{}
	if _, err := PublishCredentials(ctx, parent, bundle, exampleHostIP, now, fence); err == nil {
		t.Fatal("cancelled publication accepted")
	}

	entries, err := os.ReadDir(parent)
	if err != nil || len(entries) != 0 {
		t.Fatal("cancelled publication changed parent")
	}

	ctx, stop := context.WithTimeout(context.Background(), time.Second)
	defer stop()

	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(parent, link); err != nil {
		t.Fatal(err)
	}

	if _, err := PublishCredentials(ctx, link, bundle, exampleHostIP, now, fence); err == nil {
		t.Fatal("linked parent accepted")
	}

	if _, err := PublishCredentials(ctx, parent, bundle, exampleHostIP, now, nil); err == nil {
		t.Fatal("missing fence accepted")
	}
}
