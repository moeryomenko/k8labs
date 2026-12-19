//go:build linux

package agent

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

type inventorySource struct{ o DiskObservation }

func (s inventorySource) Observe(context.Context) (DiskObservation, error) { return s.o, nil }
func qcow(backing string) []byte {
	b := make([]byte, 128+len(backing))
	copy(b, "QFI\xfb")
	binary.BigEndian.PutUint32(b[4:8], 3)

	if backing != "" {
		binary.BigEndian.PutUint64(b[8:16], 128)
		binary.BigEndian.PutUint32(b[16:20], uint32(len(backing)))
		copy(b[128:], backing)
	}

	return b
}

func TestVerifiedDiskInventory(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "state", "vms"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(root, "snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "state", "vms", "disk"), qcow("../../snapshots/base"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "snapshots", "base"), qcow(""), 0o600); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}
	src := inventorySource{
		DiskObservation{
			Owner:      owner,
			ObservedAt: now,
			Complete:   true,
			Disks:      []DiskIdentity{{UID: "d", Path: "state/vms/disk"}},
		},
	}

	v, err := VerifyDiskInventory(context.Background(), root, owner, time.Minute, now, src)
	if err != nil || len(v.Disks) != 1 || len(v.Disks[0].Backing) != 1 || v.Disks[0].Backing[0] != "snapshots/base" {
		t.Fatalf("%+v %v", v, err)
	}

	src.o.Complete = false
	if _, err = VerifyDiskInventory(context.Background(), root, owner, time.Minute, now, src); err == nil {
		t.Fatal("incomplete inventory accepted")
	}

	src.o.Complete = true

	if err = os.Remove(filepath.Join(root, "snapshots", "base")); err != nil {
		t.Fatal(err)
	}

	if _, err = VerifyDiskInventory(context.Background(), root, owner, time.Minute, now, src); err == nil {
		t.Fatal("dangling backing accepted")
	}
}
