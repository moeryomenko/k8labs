package agent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func stagedFixture(t *testing.T) (string, Manifest) {
	t.Helper()

	root := t.TempDir()
	for _, d := range []string{"images", "firmware"} {
		if err := os.Mkdir(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	image := []byte("image contents")
	firmware := []byte("firmware contents")
	ih := sha256.Sum256(image)
	fh := sha256.Sum256(firmware)
	ip := filepath.Join(root, "images", "base.qcow2")
	fp := filepath.Join(root, "firmware", "CLOUDHV.fd")

	if err := os.WriteFile(ip, image, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(fp, firmware, 0o600); err != nil {
		t.Fatal(err)
	}

	m := Manifest{
		Images:   map[string]Entry{"/host-state/images/base.qcow2": {Path: ip, SHA256: hex.EncodeToString(ih[:])}},
		Firmware: Entry{Path: fp, SHA256: hex.EncodeToString(fh[:])},
	}
	writeStagedManifest(t, root, m)

	return root, m
}

func writeStagedManifest(t *testing.T, root string, m Manifest) {
	t.Helper()

	data, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(root, "manifest.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestVerifyStagedStrictAndReadOnly(t *testing.T) {
	tests := []struct {
		name  string
		alter func(*testing.T, string, *Manifest)
		valid bool
	}{
		{"valid", func(*testing.T, string, *Manifest) {}, true},
		{"bad digest", func(t *testing.T, r string, m *Manifest) {
			m.Firmware.SHA256 = strings.Repeat("a", 64)
			writeStagedManifest(t, r, *m)
		}, false},
		{"uppercase digest", func(t *testing.T, r string, m *Manifest) {
			m.Firmware.SHA256 = strings.ToUpper(m.Firmware.SHA256)
			writeStagedManifest(t, r, *m)
		}, false},
		{"traversal key", func(t *testing.T, r string, m *Manifest) {
			m.Images["/host-state/images/../base.qcow2"] = m.Images["/host-state/images/base.qcow2"]
			delete(m.Images, "/host-state/images/base.qcow2")
			writeStagedManifest(t, r, *m)
		}, false},
		{"mismatched path", func(t *testing.T, r string, m *Manifest) {
			m.Firmware.Path = filepath.Join(r, "images", "base.qcow2")
			writeStagedManifest(t, r, *m)
		}, false},
		{"empty image", func(t *testing.T, r string, m *Manifest) {
			if err := os.WriteFile(filepath.Join(r, "images", "base.qcow2"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"fifo image", func(t *testing.T, r string, m *Manifest) {
			p := filepath.Join(r, "images", "base.qcow2")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}

			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"symlink image", func(t *testing.T, r string, m *Manifest) {
			p := filepath.Join(r, "images", "base.qcow2")
			if err := os.Remove(p); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink(filepath.Join(r, "firmware", "CLOUDHV.fd"), p); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"linked manifest", func(t *testing.T, r string, m *Manifest) {
			p := filepath.Join(r, "manifest.json")
			if err := os.Rename(p, p+".copy"); err != nil {
				t.Fatal(err)
			}

			if err := os.Symlink("manifest.json.copy", p); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"public manifest", func(t *testing.T, r string, m *Manifest) {
			if err := os.Chmod(filepath.Join(r, "manifest.json"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"duplicate field", func(t *testing.T, r string, m *Manifest) {
			p := filepath.Join(r, "manifest.json")

			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}

			b = append([]byte(`{"images":{},`), b[1:]...)
			if err = os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"case variant field", func(t *testing.T, r string, m *Manifest) {
			p := filepath.Join(r, "manifest.json")

			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}

			b = []byte(strings.Replace(string(b), `"images":`, `"Images":`, 1))
			if err = os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"unknown field", func(t *testing.T, r string, m *Manifest) {
			p := filepath.Join(r, "manifest.json")

			b, err := os.ReadFile(p)
			if err != nil {
				t.Fatal(err)
			}

			b = append([]byte(`{"extra":true,`), b[1:]...)
			if err = os.WriteFile(p, b, 0o600); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root, m := stagedFixture(t)
			tc.alter(t, root, &m)

			err := VerifyStaged(context.Background(), root)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v error=%v", tc.valid, err)
			}
		})
	}
}

func TestVerifyStagedCancellation(t *testing.T) {
	root, _ := stagedFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if err := VerifyStaged(ctx, root); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}
