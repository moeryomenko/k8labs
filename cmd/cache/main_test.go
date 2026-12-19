package main

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	store "github.com/moeryomenko/k8labs/internal/cache"
)

type fakeTransport struct{ body string }

func (f fakeTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return &http.Response{
		StatusCode: 200,
		Status:     "200 OK",
		Body:       io.NopCloser(strings.NewReader(f.body)),
		Header:     make(http.Header),
	}, nil
}

func TestUpgradeInventoryFromRepositoryLock(t *testing.T) {
	raw, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	items, err := upgradeInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	if len(items) != 18 {
		t.Fatalf("got %d artifacts", len(items))
	}

	ids := map[string]bool{}

	for _, a := range items {
		if a.ID == "" || a.CachePath == "" || a.SHA256 == "" || a.URL == "" {
			t.Fatalf("invalid artifact %+v", a)
		}

		ids[a.ID] = true
	}

	for _, id := range []string{"kubelet-v1.32.13", "kubernetes-server-v1.37.0", "cri-o-v1.37.0"} {
		if !ids[id] {
			t.Errorf("missing matrix artifact %s", id)
		}
	}

	for _, id := range []string{"crun-1.29.1", "etcd-v3.5.17"} {
		if ids[id] {
			t.Errorf("non-matrix artifact selected: %s", id)
		}
	}

	management, err := store.ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	if len(management.Artifacts) != 3 {
		t.Fatalf("got %d management artifacts", len(management.Artifacts))
	}

	for _, item := range management.Artifacts {
		if ids[item.ID] {
			t.Errorf("upgrade artifact in management inventory: %s", item.ID)
		}
	}
}

func TestOfflineDownloaderWithFakeTransport(t *testing.T) {
	dir := t.TempDir()
	payload := "artifact"
	h := sha256.Sum256([]byte(payload))
	item := store.Artifact{
		ID:        "test",
		CachePath: "sub/file",
		SHA256:    fmt.Sprintf("%x", h),
		URL:       "https://example.test/file",
	}

	client := &http.Client{Transport: fakeTransport{payload}}
	if err := download(context.Background(), client, dir, item); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(filepath.Join(dir, item.CachePath))
	if err != nil || string(got) != payload {
		t.Fatalf("got %q: %v", got, err)
	}

	bad := item
	bad.CachePath = "bad"

	bad.SHA256 = strings.Repeat("0", 64)
	if err = download(context.Background(), client, dir, bad); err == nil {
		t.Fatal("accepted bad digest")
	}

	if _, err = os.Stat(filepath.Join(dir, "bad")); !os.IsNotExist(err) {
		t.Fatal("published failed download")
	}
}

func TestWriteMetadataRequiresVerifiedFiles(t *testing.T) {
	root := t.TempDir()
	data := []byte("fixture")
	h := sha256.Sum256(data)
	raw := []byte(
		fmt.Sprintf(
			"schema_version: 2\nartifacts:\n  - id: sample\n    cache_path: samples/a\n    sha256: %x\n    url: https://example.test/a\noci_images: []\n",
			h,
		),
	)

	inv, err := store.ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	dir := inv.Directory(root)
	if err = os.MkdirAll(filepath.Join(dir, "samples"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err = emitMetadata(root, raw, inv); err == nil {
		t.Fatal("accepted missing artifact")
	}

	if err = os.WriteFile(filepath.Join(dir, "samples", "a"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err = emitMetadata(root, raw, inv); err != nil {
		t.Fatal(err)
	}

	if problems := inv.Verify(root); len(problems) != 0 {
		t.Fatalf("cache rejected: %v", problems)
	}
}

func TestDownloadRejectsSymlinkDirectory(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "sub")); err != nil {
		t.Fatal(err)
	}

	payload := "artifact"
	hash := sha256.Sum256([]byte(payload))

	item := store.Artifact{
		ID:        "test",
		CachePath: "sub/file",
		SHA256:    fmt.Sprintf("%x", hash),
		URL:       "https://example.test/file",
	}
	if err := download(context.Background(), &http.Client{Transport: fakeTransport{payload}}, dir, item); err == nil {
		t.Fatal("followed symlinked cache directory")
	}

	if _, err := os.Stat(filepath.Join(outside, "file")); !os.IsNotExist(err) {
		t.Fatalf("outside file was created: %v", err)
	}
}

func TestMetadataRejectsSymlinkDestination(t *testing.T) {
	dir := t.TempDir()

	outside := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("sentinel"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, filepath.Join(dir, "lock.json")); err != nil {
		t.Fatal(err)
	}

	if err := writeCacheMetadata(store.Inventory{}, dir, []byte("{}")); err == nil {
		t.Fatal("accepted symlinked metadata destination")
	}

	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "sentinel" {
		t.Fatalf("outside file changed: %q %v", data, err)
	}
}
