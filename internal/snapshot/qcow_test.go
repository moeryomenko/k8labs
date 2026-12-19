package snapshot

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestReadBacking(t *testing.T) {
	p := filepath.Join(t.TempDir(), "disk.qcow2")
	b := make([]byte, 128)
	copy(b, "QFI\xfb")
	binary.BigEndian.PutUint32(b[4:8], 3)
	binary.BigEndian.PutUint64(b[8:16], 104)
	binary.BigEndian.PutUint32(b[16:20], 4)
	copy(b[104:], "base")

	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}

	got, err := ReadBacking(p)
	if err != nil || got != "base" {
		t.Fatalf("%q %v", got, err)
	}

	binary.BigEndian.PutUint64(b[8:16], 1000)

	if err = os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = ReadBacking(p); err == nil {
		t.Fatal("out-of-range path accepted")
	}
}
