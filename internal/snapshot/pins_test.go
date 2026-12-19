package snapshot

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestScanPins(t *testing.T) {
	root := t.TempDir()
	snap := filepath.Join(root, "snapshots")

	overlay := filepath.Join(root, "overlay")
	if err := os.MkdirAll(overlay, 0o700); err != nil {
		t.Fatal(err)
	}

	backing := "../snapshots/s/vm-node.qcow2"
	b := make([]byte, 104+len(backing))
	copy(b, "QFI\xfb")
	binary.BigEndian.PutUint32(b[4:8], 3)
	binary.BigEndian.PutUint64(b[8:16], 104)
	binary.BigEndian.PutUint32(b[16:20], uint32(len(backing)))
	copy(b[104:], backing)

	if err := os.WriteFile(filepath.Join(overlay, "disk.qcow2"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	scan := ScanPins(snap, []string{overlay}, map[string]bool{"s": true})
	if len(scan.Pins) != 1 || len(scan.Dangling) != 0 || len(scan.Problems) != 0 {
		t.Fatalf("%+v", scan)
	}

	scan = ScanPins(snap, []string{overlay}, nil)
	if len(scan.Dangling) != 1 {
		t.Fatalf("%+v", scan)
	}
}
