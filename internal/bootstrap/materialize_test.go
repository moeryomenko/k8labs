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
	"time"
)

func boundedTestContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)

	return ctx
}

func releaseArchive(t *testing.T) (archivePath, digest string) {
	t.Helper()

	files := map[string]string{
		"config/manager/deployment.yaml":    deploymentFixture,
		"config/webhook/manifests.yaml":     webhookFixture,
		"config/release/kustomization.yaml": "resources:\n- ../agent\n- ../manager\n",
		"config/rbac/preserved.yaml":        "kind: Role\n",
	}

	var data bytes.Buffer

	gz := gzip.NewWriter(&data)

	tw := tar.NewWriter(gz)
	for name, content := range files {
		if err := tw.WriteHeader(&tar.Header{Name: "source/" + name, Mode: 0o600, Size: int64(len(content)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}

		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "source.tar.gz")
	if err := os.WriteFile(path, data.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	hash := sha256.Sum256(data.Bytes())

	return path, fmt.Sprintf("%x", hash)
}

func TestMaterializeCompleteReleaseInPrivateScratch(t *testing.T) {
	archive, digest := releaseArchive(t)
	privateDir := func() string {
		t.Helper()

		dir := t.TempDir()
		if err := os.Chmod(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		return dir
	}
	destination := privateDir()

	image := "example/provider@sha256:" + strings.Repeat("a", 64)
	if _, err := MaterializeRelease(context.Background(), archive, privateDir(), digest, image, hostAgentIP, hypervisorAgentName); err == nil {
		t.Fatal("accepted unbounded materialization")
	}

	tree, err := MaterializeRelease(
		boundedTestContext(t),
		archive,
		destination,
		digest,
		image,
		hostAgentIP,
		hypervisorAgentName,
	)
	if err != nil {
		t.Fatal(err)
	}

	read := func(name string) string {
		t.Helper()

		b, err := os.ReadFile(filepath.Join(tree.Root, name))
		if err != nil {
			t.Fatal(err)
		}

		return string(b)
	}
	if !strings.Contains(read(providerDeploymentPath), image) ||
		!strings.Contains(read(providerWebhooksPath), "hypervisor-system/hypervisor-webhook-serving") ||
		strings.Contains(read(providerReleasePath), "../agent") ||
		read("config/rbac/preserved.yaml") != "kind: Role\n" {
		t.Fatal("incorrect or incomplete materialization")
	}

	if tree.Kustomization != filepath.Join(tree.Root, "config", "release") {
		t.Fatal("wrong release path")
	}

	if _, err := MaterializeRelease(boundedTestContext(t), archive, privateDir(), strings.Repeat("0", 64), image, hostAgentIP, hypervisorAgentName); err == nil {
		t.Fatal("accepted unverified archive")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := MaterializeRelease(ctx, archive, privateDir(), digest, image, hostAgentIP, hypervisorAgentName); err == nil {
		t.Fatal("accepted cancellation")
	}

	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(t.TempDir(), link); err != nil {
		t.Fatal(err)
	}

	if _, err := MaterializeRelease(boundedTestContext(t), archive, link, digest, image, hostAgentIP, hypervisorAgentName); err == nil {
		t.Fatal("accepted linked scratch")
	}
}

func TestMaterializePinnedProviderArchive(t *testing.T) {
	archive := os.Getenv("CAPH_SOURCE_ARCHIVE")
	if archive == "" {
		t.Skip("pinned provider archive not supplied")
	}

	dir := t.TempDir()
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	image := "example/provider@sha256:" + strings.Repeat("a", 64)

	tree, err := MaterializeRelease(
		boundedTestContext(t),
		archive,
		dir,
		"160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4",
		image,
		hostAgentIP,
		hypervisorAgentName,
	)
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{providerDeploymentPath, providerWebhooksPath, providerReleasePath, "config/rbac/role.yaml"} {
		if info, err := os.Stat(filepath.Join(tree.Root, name)); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("missing full release input %s: %v", name, err)
		}
	}
}
