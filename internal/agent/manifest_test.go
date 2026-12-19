package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyStagedImage(t *testing.T) {
	path := filepath.Join(t.TempDir(), "image.raw")

	content := []byte("image")
	if err := os.WriteFile(path, content, 0o600); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(content)
	m := Manifest{
		Images:   map[string]Entry{"ref": {Path: path, SHA256: hex.EncodeToString(sum[:])}},
		Firmware: Entry{Path: path, SHA256: hex.EncodeToString(sum[:])},
	}

	encoded, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	parsed, err := ReadManifest(bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}

	if err := parsed.VerifyImage("ref", path); err != nil {
		t.Fatal(err)
	}

	if err := parsed.VerifyImage("ref-2", path); err == nil {
		t.Fatal("wrong key accepted")
	}

	if err := os.WriteFile(path, []byte("changed"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := parsed.VerifyImage("ref", path); err == nil {
		t.Fatal("changed artifact accepted")
	}
}
