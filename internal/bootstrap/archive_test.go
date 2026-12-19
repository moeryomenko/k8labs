package bootstrap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func archive(t *testing.T, name string, kind byte) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)

	h := &tar.Header{Name: name, Mode: 0o600, Typeflag: kind}
	if kind == tar.TypeReg {
		h.Size = 1
	}

	if err := tw.WriteHeader(h); err != nil {
		t.Fatal(err)
	}

	if kind == tar.TypeReg {
		if _, err := tw.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	return buf.Bytes()
}

func TestExtractRejectsUnsafeArchivesBeforeWrites(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		kind       byte
	}{{"traversal", "../escape", tar.TypeReg}, {"absolute", "/outside", tar.TypeReg}, {"symlink", "source/link", tar.TypeSymlink}, {"root file", "file", tar.TypeReg}} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			data := archive(t, tc.path, tc.kind)

			p := filepath.Join(dir, "a.tgz")
			if err := os.WriteFile(p, data, 0o600); err != nil {
				t.Fatal(err)
			}

			dest := filepath.Join(dir, "dest")
			if err := os.Mkdir(dest, 0o700); err != nil {
				t.Fatal(err)
			}

			hash := sha256.Sum256(data)
			if _, err := Extract(context.Background(), p, dest, fmt.Sprintf("%x", hash)); err == nil {
				t.Fatal("accepted unsafe archive")
			}

			entries, err := os.ReadDir(dest)
			if err != nil || len(entries) != 0 {
				t.Fatal("wrote invalid archive")
			}
		})
	}
}

func TestExtractOfflineFixture(t *testing.T) {
	dir := t.TempDir()
	data := archive(t, "provider/file.txt", tar.TypeReg)

	p := filepath.Join(dir, "a.tgz")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(dir, "dest")
	if err := os.Mkdir(dest, 0o700); err != nil {
		t.Fatal(err)
	}

	hash := sha256.Sum256(data)

	root, err := Extract(context.Background(), p, dest, fmt.Sprintf("%x", hash))
	if err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(filepath.Join(root, "file.txt"))
	if err != nil || string(got) != "x" {
		t.Fatalf("got %q %v", got, err)
	}
}

func TestPinnedProviderArchive(t *testing.T) {
	p := os.Getenv("CAPH_SOURCE_ARCHIVE")
	if p == "" {
		t.Skip("pinned provider archive not supplied")
	}

	dest := t.TempDir()

	root, err := Extract(context.Background(), p, dest, "160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4")
	if err != nil {
		t.Fatal(err)
	}

	deployment, err := os.ReadFile(filepath.Join(root, "config", "manager", "deployment.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	webhooks, err := os.ReadFile(filepath.Join(root, "config", "webhook", "manifests.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	image := "ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:" + strings.Repeat("a", 64)

	changed, hooks, err := PatchProvider(deployment, webhooks, image, hostAgentIP, hypervisorAgentName)
	if err != nil {
		t.Fatal(err)
	}

	for _, want := range []string{image, "--agent-address=169.254.1.2:9444", "k8labs-manager-agent-client", "k8labs-host-agent-ca", "HYPERVISOR_SSH_PUBLIC_KEY_FILE"} {
		if !strings.Contains(string(changed), want) {
			t.Fatalf("patched deployment missing %s", want)
		}
	}

	if !strings.Contains(string(hooks), "hypervisor-system/hypervisor-webhook-serving") {
		t.Fatal("webhook CA injection missing")
	}

	bad := strings.Replace(string(deployment), "--agent-ca=", "--missing-ca=", 1)
	if _, _, err = PatchProvider([]byte(bad), webhooks, image, hostAgentIP, hypervisorAgentName); err == nil {
		t.Fatal("accepted missing TLS flag")
	}
}
