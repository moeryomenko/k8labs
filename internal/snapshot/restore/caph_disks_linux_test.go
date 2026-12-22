//go:build linux

package restore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
	"github.com/moeryomenko/k8labs/internal/snapshot/runprocess"
)

func TestCAPHRestoreDiskPlacement(t *testing.T) {
	base := t.TempDir()
	archive := filepath.Join(base, "archive")
	root := filepath.Join(base, "vms")
	staging := filepath.Join(base, "staging")

	for _, dir := range []string{archive, root, staging} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}

	member := "vm-disk-000000.qcow2"
	source := filepath.Join(archive, member)
	contents := []byte("archived disk")

	if err := os.WriteFile(source, contents, 0o600); err != nil {
		t.Fatal(err)
	}

	digest, err := create.FileSHA256(source)
	if err != nil {
		t.Fatal(err)
	}

	destination := filepath.Join(root, "owner", "root.qcow2")
	metadata := create.Metadata{
		Files: []create.SnapshotFile{{Name: member, SHA256: digest, Size: uint64(len(contents))}},
		VMDisks: []create.DiskCopy{{
			Machine: "machine-uid", File: member, Source: destination, SHA256: digest,
			Size: uint64(len(contents)), Root: true,
		}},
	}

	disks, err := planCAPHDisks(metadata, root)
	if err != nil {
		t.Fatal(err)
	}

	plan := CAPHPlan{Directory: archive, Disks: disks, diskRoot: root}
	ctx := t.Context()

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	for range 2 {
		if err := plan.InstallDisks(ctx, staging, runprocess.Runner{}); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(destination, []byte("existing work disk"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := plan.InstallDisks(ctx, staging, runprocess.Runner{}); err == nil {
		t.Fatal("accepted a different working disk")
	}

	restored, err := os.ReadFile(destination)
	if err != nil || string(restored) != "existing work disk" {
		t.Fatalf("changed existing disk: %q, %v", restored, err)
	}

	metadata.VMDisks[0].Source = filepath.Join(staging, "outside.qcow2")
	if _, err := planCAPHDisks(metadata, root); err == nil {
		t.Fatal("accepted disk destination outside the authorized mount")
	}
}
