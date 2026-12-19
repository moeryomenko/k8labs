// Package agent provides read-only HostAgent staging checks.
package agent

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

type Entry struct {
	Path   string `json:"path"`
	SHA256 string `json:"sha256"`
}
type Manifest struct {
	Images   map[string]Entry `json:"images"`
	Firmware Entry            `json:"firmware"`
}

func ReadManifest(r io.Reader) (Manifest, error) {
	var m Manifest

	data, err := io.ReadAll(io.LimitReader(r, 1<<20+1))
	if err != nil {
		return m, err
	}

	if len(data) > 1<<20 {
		return m, errors.New("manifest too large")
	}

	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()

	if err := dec.Decode(&m); err != nil {
		return m, err
	}

	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		return m, errors.New("invalid trailing manifest data")
	}

	if len(m.Images) == 0 {
		return m, errors.New("no staged images")
	}

	return m, nil
}

// VerifyImage requires the exact agent-facing key and an independently chosen
// absolute path. Callers must hold the staging lease and recheck before use.
func (m Manifest) VerifyImage(key, expectedPath string) error {
	e, ok := m.Images[key]
	if !ok || key == "" {
		return errors.New("artifact key absent")
	}

	return verify(e, expectedPath)
}

func (m Manifest) VerifyFirmware(expectedPath string) error { return verify(m.Firmware, expectedPath) }

func verify(e Entry, expected string) error {
	if !filepath.IsAbs(expected) || filepath.Clean(expected) != expected || e.Path != expected {
		return errors.New("unexpected artifact path")
	}

	return verifyEntryDigest(e, expected)
}

func verifyEntryDigest(e Entry, expected string) error {
	want, err := hex.DecodeString(e.SHA256)
	if err != nil || len(want) != sha256.Size || hex.EncodeToString(want) != e.SHA256 {
		return errors.New("invalid artifact digest")
	}

	f, err := os.Open(expected)
	if err != nil {
		return err
	}

	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return err
	}

	if !info.Mode().IsRegular() {
		return errors.New("artifact is not a regular file")
	}

	hash := sha256.New()
	if _, err = io.Copy(hash, f); err != nil {
		return err
	}

	if got := hash.Sum(nil); !equal(got, want) {
		return fmt.Errorf("artifact digest mismatch")
	}

	return nil
}

func equal(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}

	var diff byte
	for i := range a {
		diff |= a[i] ^ b[i]
	}

	return diff == 0
}
