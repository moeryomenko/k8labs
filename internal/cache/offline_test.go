package cache

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func offlineFixture(t *testing.T) (cachePath, mirrorPath string, lockData []byte) {
	t.Helper()
	parent := t.TempDir()
	root := filepath.Join(parent, "cache")

	mirror := filepath.Join(parent, "mirror")
	if err := os.MkdirAll(filepath.Join(mirror, "files"), 0o700); err != nil {
		t.Fatal(err)
	}

	data := []byte("artifact")

	h := sha256.Sum256(data)
	if err := os.WriteFile(filepath.Join(mirror, "files", "a"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	return root, mirror, []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: a\n    cache_path: files/a\n    sha256: %x\n    url: https://example.invalid/a\n",
			h,
		),
	)
}

func TestOfflineWarmAbsentMirrorAndPreview(t *testing.T) {
	root, mirror, lock := offlineFixture(t)
	if _, _, err := PreviewPopulation(context.Background(), root, "", lock); err == nil {
		t.Fatal("cold preview without mirror accepted")
	}

	if _, err := PopulateContext(context.Background(), root, "", lock); err == nil {
		t.Fatal("cold without mirror accepted")
	}

	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatalf("cold failure changed root: %v", err)
	}

	if _, reused, err := PreviewPopulation(context.Background(), root, mirror, lock); err != nil || reused {
		t.Fatalf("cold preview %v %v", reused, err)
	}

	if _, err := os.Lstat(root); !os.IsNotExist(err) {
		t.Fatal("preview created root")
	}

	dest, err := PopulateContext(context.Background(), root, mirror, lock)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.RemoveAll(mirror); err != nil {
		t.Fatal(err)
	}

	if got, err := PopulateContext(context.Background(), root, "", lock); err != nil || got != dest {
		t.Fatalf("warm: %s %v", got, err)
	}

	if got, reused, err := PreviewPopulation(context.Background(), root, "", lock); err != nil || !reused || got != dest {
		t.Fatalf("preview %s %v %v", got, reused, err)
	}

	if err = os.WriteFile(filepath.Join(dest, "files", "a"), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(filepath.Join(dest, "files", "a"))
	if err != nil {
		t.Fatal(err)
	}

	if _, err = PopulateContext(context.Background(), root, "", lock); err == nil {
		t.Fatal("corruption reused")
	}

	if _, _, err = PreviewPopulation(context.Background(), root, "", lock); err == nil {
		t.Fatal("corruption previewed as reusable")
	}

	after, err := os.ReadFile(filepath.Join(dest, "files", "a"))
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("corruption modified: %v", err)
	}
}

func TestWarmReuseRejectsUnknownFilesAndLinkedLease(t *testing.T) {
	root, mirror, lock := offlineFixture(t)

	dest, err := PopulateContext(context.Background(), root, mirror, lock)
	if err != nil {
		t.Fatal(err)
	}

	extra := filepath.Join(dest, "unknown")
	if err = os.WriteFile(extra, []byte("preserve"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = PopulateContext(context.Background(), root, "", lock); err == nil {
		t.Fatal("unknown file accepted")
	}

	if _, _, err = PreviewPopulation(context.Background(), root, "", lock); err == nil {
		t.Fatal("unknown file preview accepted")
	}

	if data, err := os.ReadFile(extra); err != nil || string(data) != "preserve" {
		t.Fatal("unknown file changed")
	}

	if err = os.Remove(extra); err != nil {
		t.Fatal(err)
	}

	if err = os.Remove(filepath.Join(root, ".populate.lock")); err != nil {
		t.Fatal(err)
	}

	if err = os.Symlink(filepath.Join(dest, "lock.json"), filepath.Join(root, ".populate.lock")); err != nil {
		t.Fatal(err)
	}

	if _, err = PopulateContext(context.Background(), root, "", lock); err == nil {
		t.Fatal("linked lease accepted")
	}

	if _, err = PruneContext(context.Background(), root, strings.Repeat("a", 64), false); err == nil {
		t.Fatal("linked lease accepted by prune")
	}
}

func TestPopulationAndPruneLeaseCancellation(t *testing.T) {
	root, mirror, lock := offlineFixture(t)

	dest, err := PopulateContext(context.Background(), root, mirror, lock)
	if err != nil {
		t.Fatal(err)
	}

	lease, err := lockStore(context.Background(), root, false)
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = lease.Close() }()

	for _, fn := range []func(context.Context) error{func(ctx context.Context) error { _, e := PopulateContext(ctx, root, "", lock); return e }, func(ctx context.Context) error { _, _, e := PreviewPopulation(ctx, root, "", lock); return e }, func(ctx context.Context) error {
		_, e := PruneContext(ctx, root, strings.Repeat("a", 64), false)
		return e
	}, func(ctx context.Context) error {
		_, e := PruneContext(ctx, root, strings.Repeat("a", 64), true)
		return e
	}} {
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		err := fn(ctx)

		cancel()

		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("lease error %v", err)
		}
	}

	if _, err := os.Stat(dest); err != nil {
		t.Fatal(err)
	}
}

func TestOfflineRejectsLinkedMirrorAndLocks(t *testing.T) {
	root, mirror, lock := offlineFixture(t)
	if err := os.Rename(filepath.Join(mirror, "files", "a"), filepath.Join(mirror, "files", "real")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("real", filepath.Join(mirror, "files", "a")); err != nil {
		t.Fatal(err)
	}

	if _, err := PopulateContext(context.Background(), root, mirror, lock); err == nil {
		t.Fatal("linked input accepted")
	}

	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatal("linked mirror created root")
	}

	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(mirror, filepath.Join(root, "locks")); err != nil {
		t.Fatal(err)
	}

	if _, _, err := PreviewPopulation(context.Background(), root, "", lock); err == nil {
		t.Fatal("linked locks accepted")
	}

	if _, err := PruneContext(context.Background(), root, strings.Repeat("a", 64), true); err == nil {
		t.Fatal("linked locks pruned")
	}
}

func TestFIFOLeaseAndArtifactAreRejected(t *testing.T) {
	root, mirror, lock := offlineFixture(t)
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Mkfifo(filepath.Join(root, ".populate.lock"), 0o600); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if _, err := PruneContext(ctx, root, strings.Repeat("a", 64), true); err == nil {
		t.Fatal("FIFO lease accepted")
	}

	if err := os.Remove(filepath.Join(mirror, "files", "a")); err != nil {
		t.Fatal(err)
	}

	if err := syscall.Mkfifo(filepath.Join(mirror, "files", "a"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := ValidateMirror(mirror, lock); err == nil {
		t.Fatal("FIFO artifact accepted")
	}
}

func TestPruneRejectsUppercaseActiveDigest(t *testing.T) {
	root, mirror, lock := offlineFixture(t)

	dest, err := PopulateContext(context.Background(), root, mirror, lock)
	if err != nil {
		t.Fatal(err)
	}

	inv, err := ReadInventory(lock)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = PruneContext(context.Background(), root, strings.ToUpper(inv.Digest), false); err == nil {
		t.Fatal("uppercase digest accepted")
	}

	if _, err = os.Stat(dest); err != nil {
		t.Fatal("active generation changed", err)
	}
}
