//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLoadServiceRequiresTrustedConfiguration(t *testing.T) {
	root := t.TempDir()

	binary := filepath.Join(root, "cpu")
	if err := os.WriteFile(binary, []byte("binary"), 0o700); err != nil {
		t.Fatal(err)
	}

	state := filepath.Join(root, "state")
	if err := os.Mkdir(state, 0o700); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256([]byte("binary"))
	cfg := configuration{StateRoot: state, CPUBinary: binary, CPUHash: hex.EncodeToString(sum[:])}
	data, _ := json.Marshal(cfg)

	path := filepath.Join(root, "guest.json")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := loadService(path); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(path, 0o666); err != nil {
		t.Fatal(err)
	}

	if _, err := loadService(path); err == nil {
		t.Fatal("writable configuration accepted")
	}

	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(state, 0o755); err != nil {
		t.Fatal(err)
	}

	if _, err := loadService(path); err == nil {
		t.Fatal("public state root accepted")
	}
}
