package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	store "github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

const (
	legacyTestPayload           = "artifact"
	legacyTestID                = "test"
	legacyTestPath              = "nested/sample.bin"
	legacyTestURL               = "https://example.test/sample.bin"
	legacyTestPlatform          = "linux/amd64"
	legacyImageID               = "image"
	legacyImagePath             = "oci/image"
	legacyInvalidImageReference = "invalid image reference"
)

type legacyRoundTripper struct {
	calls   int
	request *http.Request
	status  int
	body    string
	reader  io.Reader
	err     error
}

func (rt *legacyRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	rt.calls++

	rt.request = request
	if rt.err != nil {
		return nil, rt.err
	}

	status := rt.status
	if status == 0 {
		status = http.StatusOK
	}

	statusText := http.StatusText(status)
	if statusText == "" {
		statusText = "status"
	}

	body := io.Reader(strings.NewReader(rt.body))
	if rt.reader != nil {
		body = rt.reader
	}

	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, statusText),
		Body:       io.NopCloser(body),
		Header:     make(http.Header),
		Request:    request,
	}, nil
}

type legacyFailingReader struct {
	sent bool
}

func (r *legacyFailingReader) Read(buffer []byte) (int, error) {
	if r.sent {
		return 0, errors.New("stream interrupted")
	}

	r.sent = true

	return copy(buffer, "partial"), nil
}

func legacySHA(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

func legacyWrite(t *testing.T, path string, data []byte) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func legacyTempFiles(t *testing.T, root string) []string {
	t.Helper()

	var names []string

	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}

		if strings.HasPrefix(entry.Name(), ".download-") || strings.HasPrefix(entry.Name(), ".metadata-") {
			names = append(names, path)
		}

		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	return names
}

func TestLegacyDownloadWithFakeTransport(t *testing.T) {
	t.Run("fetches nested artifact", func(t *testing.T) {
		root := t.TempDir()
		payload := legacyTestPayload
		item := store.Artifact{
			ID:        legacyTestID,
			CachePath: legacyTestPath,
			SHA256:    legacySHA([]byte(payload)),
			URL:       legacyTestURL,
		}
		transport := &legacyRoundTripper{body: payload}
		client := &http.Client{Transport: transport}

		if err := download(context.Background(), client, root, item); err != nil {
			t.Fatal(err)
		}

		if transport.calls != 1 || transport.request == nil ||
			transport.request.Method != http.MethodGet ||
			transport.request.URL.String() != item.URL {
			t.Fatalf("request = %+v calls=%d", transport.request, transport.calls)
		}

		installed := filepath.Join(root, filepath.FromSlash(item.CachePath))

		data, err := os.ReadFile(installed)
		if err != nil || string(data) != payload {
			t.Fatalf("installed = %q err=%v", data, err)
		}

		info, err := os.Stat(installed)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("mode = %v err=%v", info, err)
		}

		if temps := legacyTempFiles(t, root); len(temps) != 0 {
			t.Fatalf("temporary files left: %v", temps)
		}
	})

	t.Run("reuses verified artifact without request", func(t *testing.T) {
		root := t.TempDir()
		payload := "verified"
		item := store.Artifact{
			ID:        legacyTestID,
			CachePath: legacyTestPath,
			SHA256:    legacySHA([]byte(payload)),
			URL:       legacyTestURL,
		}
		legacyWrite(t, filepath.Join(root, filepath.FromSlash(item.CachePath)), []byte(payload))

		transport := &legacyRoundTripper{err: errors.New("network must not be used")}
		if err := download(context.Background(), &http.Client{Transport: transport}, root, item); err != nil {
			t.Fatal(err)
		}

		if transport.calls != 0 {
			t.Fatalf("verified artifact triggered %d request(s)", transport.calls)
		}
	})

	t.Run("replaces corrupt existing artifact", func(t *testing.T) {
		root := t.TempDir()
		payload := "fresh"
		item := store.Artifact{
			ID:        legacyTestID,
			CachePath: legacyTestPath,
			SHA256:    legacySHA([]byte(payload)),
			URL:       legacyTestURL,
		}
		installed := filepath.Join(root, filepath.FromSlash(item.CachePath))
		legacyWrite(t, installed, []byte("stale"))

		transport := &legacyRoundTripper{body: payload}
		if err := download(context.Background(), &http.Client{Transport: transport}, root, item); err != nil {
			t.Fatal(err)
		}

		data, err := os.ReadFile(installed)
		if err != nil || string(data) != payload || transport.calls != 1 {
			t.Fatalf("installed = %q calls=%d err=%v", data, transport.calls, err)
		}

		if temps := legacyTempFiles(t, root); len(temps) != 0 {
			t.Fatalf("temporary files left: %v", temps)
		}
	})

	t.Run("failures leave no destination or temporary", func(t *testing.T) {
		payload := legacyTestPayload
		item := store.Artifact{
			ID:        legacyTestID,
			CachePath: legacyTestPath,
			SHA256:    legacySHA([]byte(payload)),
			URL:       legacyTestURL,
		}

		cases := []struct {
			name      string
			transport *legacyRoundTripper
			want      string
		}{
			{
				name:      "transport error",
				transport: &legacyRoundTripper{err: errors.New("network unavailable")},
				want:      "network unavailable",
			},
			{
				name:      "http status",
				transport: &legacyRoundTripper{status: http.StatusNotFound, body: "missing"},
				want:      "download test: 404 Not Found",
			},
			{
				name:      "checksum mismatch",
				transport: &legacyRoundTripper{body: "tampered"},
				want:      "checksum mismatch downloading test",
			},
			{
				name:      "interrupted body",
				transport: &legacyRoundTripper{reader: &legacyFailingReader{}},
				want:      "stream interrupted",
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				root := t.TempDir()

				err := download(context.Background(), &http.Client{Transport: tc.transport}, root, item)
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("error = %v, want %q", err, tc.want)
				}

				if _, statErr := os.Stat(filepath.Join(root, filepath.FromSlash(item.CachePath))); !os.IsNotExist(statErr) {
					t.Fatalf("failed download published destination: %v", statErr)
				}

				if temps := legacyTempFiles(t, root); len(temps) != 0 {
					t.Fatalf("temporary files left: %v", temps)
				}
			})
		}
	})
}

func TestLegacyDownloadTempIsHiddenSibling(t *testing.T) {
	parent := t.TempDir()

	temp, name, err := createRootTemp(mustLegacyRoot(t, parent), ".download-")
	if err != nil {
		t.Fatal(err)
	}

	if !strings.HasPrefix(name, ".download-") || filepath.Dir(filepath.Join(parent, name)) != parent {
		t.Fatalf("temporary name = %q", name)
	}

	if err := temp.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.Remove(filepath.Join(parent, name)); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyDownloadRejectsUnsafeDestinations(t *testing.T) {
	parent := t.TempDir()

	root := filepath.Join(parent, "cache")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}

	payload := legacyTestPayload
	item := store.Artifact{
		ID:        legacyTestID,
		CachePath: "../escape",
		SHA256:    legacySHA([]byte(payload)),
		URL:       "https://example.test/escape",
	}

	transport := &legacyRoundTripper{body: payload}
	if err := download(context.Background(), &http.Client{Transport: transport}, root, item); err == nil {
		t.Fatal("traversal cache path accepted")
	}

	if _, err := os.Stat(filepath.Join(parent, "escape")); !os.IsNotExist(err) {
		t.Fatalf("traversal created outside file: %v", err)
	}

	item.CachePath = "slot"

	if err := os.Mkdir(filepath.Join(root, "slot"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := download(context.Background(), &http.Client{Transport: transport}, root, item); err == nil {
		t.Fatal("directory destination accepted")
	}

	if transport.calls != 0 {
		t.Fatalf("unsafe destination triggered %d request(s)", transport.calls)
	}
}

func mustLegacyRoot(t *testing.T, path string) *os.Root {
	t.Helper()

	root, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		if closeErr := root.Close(); closeErr != nil {
			t.Error(closeErr)
		}
	})

	return root
}

func TestLegacyHTTPClientRedirectPolicy(t *testing.T) {
	client := httpClient()
	if client.Timeout != time.Minute {
		t.Fatalf("timeout = %v, want 1m", client.Timeout)
	}

	httpsRequest, err := http.NewRequest(http.MethodGet, "https://example.test/a", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	if err := client.CheckRedirect(httpsRequest, nil); err != nil {
		t.Fatalf("https redirect rejected: %v", err)
	}

	httpRequest, err := http.NewRequest(http.MethodGet, "http://example.test/a", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}

	if err := client.CheckRedirect(httpRequest, nil); err == nil {
		t.Fatal("downgrade redirect accepted")
	}

	if err := client.CheckRedirect(httpsRequest, make([]*http.Request, 9)); err != nil {
		t.Fatalf("nine redirects rejected: %v", err)
	}

	if err := client.CheckRedirect(httpsRequest, make([]*http.Request, 10)); err == nil {
		t.Fatal("ten redirects accepted")
	}
}

func TestLegacyOCICopyArgumentsPinPlatformAndDigest(t *testing.T) {
	digest := strings.Repeat("a", 64)
	item := store.Image{
		ID:        "kind-node",
		CachePath: "oci/kind-node",
		Reference: "kindest/node@sha256:" + digest,
		Platform:  legacyTestPlatform,
	}
	want := []string{
		"copy",
		"--override-os",
		"linux",
		"--override-arch",
		"amd64",
		"docker://kindest/node@sha256:" + digest,
		"oci:/cache/.staging/x/layout:kind-node",
	}

	args, err := ociCopyArgs(item, "/cache/.staging/x/layout")
	if err != nil || !slices.Equal(args, want) {
		t.Fatalf("args=%v err=%v, want %v", args, err, want)
	}

	item.Reference = "kindest/node:v1.37.0@sha256:" + digest

	args, err = ociCopyArgs(item, "/cache/.staging/x/layout")
	if err != nil || !slices.Equal(args, want) {
		t.Fatalf("tagged args=%v err=%v, want %v", args, err, want)
	}

	item.Reference = "registry.example.com:5000/team/app:v1@sha256:" + digest

	args, err = ociCopyArgs(item, "/cache/target")
	if err != nil || args[5] != "docker://registry.example.com:5000/team/app@sha256:"+digest {
		t.Fatalf("registry args=%v err=%v", args, err)
	}
}

func TestLegacyOCIHelpersRejectInvalidInputs(t *testing.T) {
	validDigest := strings.Repeat("a", 64)

	digitCases := []struct {
		name  string
		value string
		ok    bool
	}{
		{"valid", validDigest, true},
		{"uppercase", strings.ToUpper(validDigest), false},
		{"short", validDigest[:63], false},
		{"nonhex", strings.Repeat("g", 64), false},
	}
	for _, tc := range digitCases {
		if got := validOCIDigest(tc.value); got != tc.ok {
			t.Fatalf("validOCIDigest(%q) = %v, want %v", tc.value, got, tc.ok)
		}
	}

	cases := []struct {
		name  string
		image store.Image
		want  string
	}{
		{
			name: "missing platform slash",
			image: store.Image{
				ID: legacyImageID, CachePath: legacyImagePath,
				Reference: "example/image@sha256:" + validDigest, Platform: "linux",
			},
			want: "invalid image platform",
		},
		{
			name: "extra platform component",
			image: store.Image{
				ID: legacyImageID, CachePath: legacyImagePath,
				Reference: "example/image@sha256:" + validDigest, Platform: "linux/amd64/v8",
			},
			want: "invalid image platform",
		},
		{
			name: "mutable reference",
			image: store.Image{
				ID: legacyImageID, CachePath: legacyImagePath,
				Reference: "example/image:latest", Platform: legacyTestPlatform,
			},
			want: legacyInvalidImageReference,
		},
		{
			name: "empty repository",
			image: store.Image{
				ID: legacyImageID, CachePath: legacyImagePath,
				Reference: "@sha256:" + validDigest, Platform: legacyTestPlatform,
			},
			want: legacyInvalidImageReference,
		},
		{
			name: "uppercase digest",
			image: store.Image{
				ID: legacyImageID, CachePath: legacyImagePath,
				Reference: "example/image@sha256:" + strings.ToUpper(validDigest), Platform: legacyTestPlatform,
			},
			want: legacyInvalidImageReference,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ociCopyArgs(tc.image, "/cache/target"); err == nil ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func legacyImageLock(manifestDigest string) ([]byte, store.Inventory, error) {
	raw := []byte(fmt.Sprintf(`schema_version: 2
oci_images:
  - id: kind-node
    cache_path: oci/kind-node
    reference: "kindest/node:v1.37.0@sha256:%s"
    platform: linux/amd64
`, manifestDigest))
	inv, err := store.ReadInventory(raw)

	return raw, inv, err
}

func legacyFakeScript(t *testing.T, directory, name, body string) {
	t.Helper()

	path := filepath.Join(directory, name)
	if err := os.WriteFile(path, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
}

func TestLegacyOCIPopulateWithFakeSkopeo(t *testing.T) {
	t.Run("creates layout directory before copy", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "cache")

		raw, inv, err := legacyImageLock(strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}

		bin := t.TempDir()
		legacyFakeScript(t, bin, "skopeo", `#!/bin/sh
for last; do :; done
target=${last#oci:}
target=${target%:*}
if [ ! -d "$target" ]; then
  echo "missing layout dir $target" >&2
  exit 7
fi
echo "fake skopeo failure" >&2
exit 1
`)
		t.Setenv("PATH", bin)

		_, err = populate(context.Background(), root, raw, inv)
		if err == nil || strings.Contains(err.Error(), "missing layout dir") ||
			!strings.Contains(err.Error(), "command failed") ||
			!strings.Contains(err.Error(), "fake skopeo failure") {
			t.Fatalf("error = %v", err)
		}

		if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
			t.Fatalf("failed populate created root: %v", statErr)
		}
	})

	t.Run("reports failing skopeo", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "cache")

		raw, inv, err := legacyImageLock(strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}

		bin := t.TempDir()
		legacyFakeScript(t, bin, "skopeo", "#!/bin/sh\necho 'manifest unknown' >&2\nexit 1\n")
		t.Setenv("PATH", bin)

		_, err = populate(context.Background(), root, raw, inv)
		if err == nil || !strings.Contains(err.Error(), "command failed") ||
			!strings.Contains(err.Error(), "manifest unknown") {
			t.Fatalf("error = %v", err)
		}

		if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
			t.Fatalf("failed populate created root: %v", statErr)
		}
	})

	t.Run("reports missing skopeo", func(t *testing.T) {
		root := filepath.Join(t.TempDir(), "cache")

		raw, inv, err := legacyImageLock(strings.Repeat("a", 64))
		if err != nil {
			t.Fatal(err)
		}

		t.Setenv("PATH", t.TempDir())

		_, err = populate(context.Background(), root, raw, inv)
		if err == nil || !strings.Contains(err.Error(), "required command not found: skopeo") {
			t.Fatalf("error = %v", err)
		}

		if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
			t.Fatalf("failed populate created root: %v", statErr)
		}
	})

	t.Run("populates from local fixture layout", func(t *testing.T) {
		parent := t.TempDir()
		root := filepath.Join(parent, "cache")
		fixtureLayout := filepath.Join(parent, "fixture-layout")
		manifestDigest := legacyBuildLayout(t, fixtureLayout, legacyTestPlatform)

		raw, inv, err := legacyImageLock(strings.TrimPrefix(manifestDigest, "sha256:"))
		if err != nil {
			t.Fatal(err)
		}

		bin := t.TempDir()
		legacyFakeScript(t, bin, "skopeo", `#!/bin/sh
for last; do :; done
target=${last#oci:}
target=${target%:*}
cp -R "$K8LABS_LAYOUT_SOURCE/." "$target"
`)
		t.Setenv("PATH", bin+string(os.PathListSeparator)+"/usr/bin:/bin")
		t.Setenv("K8LABS_LAYOUT_SOURCE", fixtureLayout)

		dir, err := populate(context.Background(), root, raw, inv)
		if err != nil {
			t.Fatal(err)
		}

		if dir != inv.Directory(root) {
			t.Fatalf("directory = %q, want %q", dir, inv.Directory(root))
		}

		if problems := inv.Verify(root); len(problems) != 0 {
			t.Fatalf("problems = %v", problems)
		}

		if strings.Contains(inv.Images[0].Reference, ":v1.37.0@") ||
			!strings.HasPrefix(inv.Images[0].Reference, "kindest/node@sha256:") {
			t.Fatalf("reference was not normalized: %q", inv.Images[0].Reference)
		}
	})
}

func TestLegacyUpgradeInventoryFiltersAndDeduplicates(t *testing.T) {
	raw := []byte(fmt.Sprintf(`schema_version: 2
artifacts:
  - id: normal
    cache_path: files/normal
    sha256: %s
    url: https://example.test/normal
guest_upgrade_artifacts:
  - id: kubelet
    cache_path: guest/kubelet
    sha256: %s
    url: https://example.test/kubelet
  - id: control
    cache_path: guest/control
    sha256: %s
    url: https://example.test/control
  - id: cri
    cache_path: guest/cri
    sha256: %s
    url: https://example.test/cri
  - id: extra
    cache_path: guest/extra
    sha256: %s
    url: https://example.test/extra
kubernetes_upgrade_matrix:
  - kubernetes: v1.37.0
    kubelet_artifact: kubelet
    control_plane_artifact: control
    cri_o_artifact: cri
  - kubernetes: v1.37.0
    kubelet_artifact: kubelet
    control_plane_artifact: control
    cri_o_artifact: cri
`, strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("c", 64),
		strings.Repeat("d", 64), strings.Repeat("e", 64)))

	items, err := upgradeInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	ids := make([]string, 0, len(items))
	for _, item := range items {
		ids = append(ids, item.ID)
	}

	want := []string{"kubelet", "control", "cri"}
	if !slices.Equal(ids, want) {
		t.Fatalf("ids = %v, want %v", ids, want)
	}

	missing := []byte(strings.Replace(string(raw), "kubelet_artifact: kubelet", "kubelet_artifact: missing", 1))
	if _, err = upgradeInventory(missing); err == nil ||
		!strings.Contains(err.Error(), "missing upgrade artifact: missing") {
		t.Fatalf("missing error = %v", err)
	}
}

func TestLegacyMetadataWriterCanonicalLayout(t *testing.T) {
	payload := []byte(legacyTestPayload)
	raw := []byte(fmt.Sprintf(`schema_version: 2
artifacts:
  - id: a
    cache_path: files/a
    sha256: %s
    url: "https://example.test/a?x=1&y=2"
`, legacySHA(payload)))

	inv, err := store.ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	root := t.TempDir()
	directory := inv.Directory(root)
	legacyWrite(t, filepath.Join(directory, "files", "a"), payload)

	if err = emitMetadata(root, raw, inv); err != nil {
		t.Fatal(err)
	}

	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}

	lockData, err := os.ReadFile(filepath.Join(directory, "lock.json"))
	if err != nil || !bytes.Equal(lockData, canonical) {
		t.Fatalf("lock.json mismatch: %v", err)
	}

	artifactsData, err := os.ReadFile(filepath.Join(directory, "artifacts.json"))
	if err != nil {
		t.Fatal(err)
	}

	text := string(artifactsData)
	if !strings.HasSuffix(text, "]\n") || !strings.Contains(text, "\n  {\n    \"id\": \"a\"") ||
		!strings.Contains(text, "https://example.test/a?x=1&y=2") ||
		strings.Contains(text, `\u0026`) {
		t.Fatalf("artifacts.json not canonical pretty JSON:\n%s", text)
	}

	var artifacts []metadataArtifact
	if err = json.Unmarshal(artifactsData, &artifacts); err != nil ||
		len(artifacts) != 1 || artifacts[0].ID != "a" {
		t.Fatalf("artifacts = %+v err=%v", artifacts, err)
	}

	imagesData, err := os.ReadFile(filepath.Join(directory, "oci-images.json"))
	if err != nil || string(imagesData) != "[]\n" {
		t.Fatalf("oci-images.json = %q err=%v", imagesData, err)
	}

	checksumsData, err := os.ReadFile(filepath.Join(directory, "checksums.txt"))
	if err != nil || string(checksumsData) != legacySHA(payload)+"  files/a\n" {
		t.Fatalf("checksums.txt = %q err=%v", checksumsData, err)
	}

	completeData, err := os.ReadFile(filepath.Join(directory, "complete.json"))
	if err != nil {
		t.Fatal(err)
	}

	completeText := string(completeData)
	wantOrder := []string{`"schema_version": 1`, `"lock_sha256"`, `"artifact_count": 1`, `"oci_image_count": 0`}
	previous := -1

	for _, token := range wantOrder {
		index := strings.Index(completeText, token)
		if index <= previous {
			t.Fatalf("complete.json order/value mismatch for %s:\n%s", token, completeText)
		}

		previous = index
	}

	if !strings.HasSuffix(completeText, "}\n") {
		t.Fatalf("complete.json missing final newline: %q", completeText)
	}

	if problems := inv.Verify(root); len(problems) != 0 {
		t.Fatalf("problems = %v", problems)
	}

	if temps := legacyTempFiles(t, directory); len(temps) != 0 {
		t.Fatalf("metadata temporary files left: %v", temps)
	}
}

func TestLegacyMetadataWriterWithImageInventory(t *testing.T) {
	digest := strings.Repeat("b", 64)
	raw := []byte(fmt.Sprintf(`schema_version: 2
oci_images:
  - id: kind-node
    cache_path: oci/kind-node
    reference: "kindest/node:v1.37.0@sha256:%s"
    platform: linux/amd64
`, digest))

	inv, err := store.ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	directory := filepath.Join(t.TempDir(), "generation")
	if err = writeCacheMetadata(inv, directory, []byte("{}\n")); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(directory, "oci-images.json"))
	if err != nil {
		t.Fatal(err)
	}

	text := string(data)
	wantReference := `"reference": "kindest/node@sha256:` + digest + `"`

	wantDigest := `"manifest_digest": "sha256:` + digest + `"`
	if !strings.HasSuffix(text, "]\n") || !strings.Contains(text, "\n  {\n    \"id\": \"kind-node\"") ||
		!strings.Contains(text, wantReference) || !strings.Contains(text, wantDigest) ||
		strings.Contains(text, ":v1.37.0@sha256:") {
		t.Fatalf("oci-images.json not canonical:\n%s", text)
	}
}

func TestLegacyMetadataWriterReplacesAtomically(t *testing.T) {
	payload := []byte(legacyTestPayload)
	raw := []byte(fmt.Sprintf(`schema_version: 2
artifacts:
  - id: a
    cache_path: files/a
    sha256: %s
    url: https://example.test/a
`, legacySHA(payload)))

	inv, err := store.ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	directory := filepath.Join(t.TempDir(), "generation")
	if err = writeCacheMetadata(inv, directory, []byte("first\n")); err != nil {
		t.Fatal(err)
	}

	if err = writeCacheMetadata(inv, directory, []byte("second\n")); err != nil {
		t.Fatal(err)
	}

	lockData, err := os.ReadFile(filepath.Join(directory, "lock.json"))
	if err != nil || string(lockData) != "second\n" {
		t.Fatalf("lock.json = %q err=%v", lockData, err)
	}

	if temps := legacyTempFiles(t, directory); len(temps) != 0 {
		t.Fatalf("metadata temporary files left: %v", temps)
	}
}

func TestLegacyOfflineRefusalDoesNotCreateRoot(t *testing.T) {
	raw := []byte(fmt.Sprintf(`schema_version: 2
artifacts:
  - id: a
    cache_path: files/a
    sha256: %s
    url: https://example.invalid/a
`, strings.Repeat("a", 64)))

	inv, err := store.ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	t.Setenv("OFFLINE", "0")

	if offlineForbidden(cacheOptions{populate: true}) {
		t.Fatal("OFFLINE=0 forbade population")
	}

	t.Setenv("OFFLINE", "1")

	cases := []struct {
		name string
		opts cacheOptions
	}{
		{"populate", cacheOptions{populate: true}},
		{"populate upgrade", cacheOptions{populateUpgrade: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := filepath.Join(t.TempDir(), "cache")
			if code := executeCache(tc.opts, root, raw, inv); code != 2 {
				t.Fatalf("code = %d, want 2", code)
			}

			if _, statErr := os.Lstat(root); !os.IsNotExist(statErr) {
				t.Fatalf("offline refusal created root: %v", statErr)
			}
		})
	}
}

type legacyCommandFixture struct {
	root   string
	mirror string
	raw    []byte
	inv    store.Inventory
	dest   string
}

func legacyBuildLayout(t *testing.T, layout, platform string) string {
	t.Helper()

	osName, arch, ok := strings.Cut(platform, "/")
	if !ok {
		osName, arch = platform, platform
	}

	writeBlob := func(data []byte) string {
		digest := legacySHA(data)
		legacyWrite(t, filepath.Join(layout, "blobs", "sha256", digest), data)

		return "sha256:" + digest
	}
	configDigest := writeBlob([]byte(fmt.Sprintf(`{"os":%q,"architecture":%q}`, osName, arch)))
	layerDigest := writeBlob([]byte("layer-bytes"))
	manifestDigest := writeBlob([]byte(fmt.Sprintf(
		`{"config":{"digest":%q},"layers":[{"digest":%q}]}`,
		configDigest,
		layerDigest,
	)))
	legacyWrite(
		t,
		filepath.Join(layout, "index.json"),
		[]byte(fmt.Sprintf(`{"manifests":[{"digest":%q}]}`, manifestDigest)),
	)
	legacyWrite(t, filepath.Join(layout, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`))

	return manifestDigest
}

func newLegacyCommandFixture(t *testing.T) legacyCommandFixture {
	t.Helper()

	parent := t.TempDir()
	root := filepath.Join(parent, "cache")
	mirror := filepath.Join(parent, "mirror")
	layout := filepath.Join(mirror, "oci", "kind-node")
	manifestDigest := legacyBuildLayout(t, layout, legacyTestPlatform)
	payload := []byte(legacyTestPayload)
	legacyWrite(t, filepath.Join(mirror, "files", "a"), payload)
	raw := []byte(fmt.Sprintf(`schema_version: 2
artifacts:
  - id: a
    cache_path: files/a
    sha256: %s
    url: https://example.invalid/a
oci_images:
  - id: kind-node
    cache_path: oci/kind-node
    reference: "kindest/node:v1.37.0@sha256:%s"
    platform: linux/amd64
`, legacySHA(payload), strings.TrimPrefix(manifestDigest, "sha256:")))

	inv, err := store.ReadInventory(raw)
	if err != nil {
		t.Fatal(err)
	}

	dest, err := store.PopulateContext(context.Background(), root, mirror, raw)
	if err != nil {
		t.Fatal(err)
	}

	return legacyCommandFixture{root: root, mirror: mirror, raw: raw, inv: inv, dest: dest}
}

func TestLegacyVerifyWiringReportsGenerationProblems(t *testing.T) {
	fixture := newLegacyCommandFixture(t)

	if code := verifyCache(fixture.root, fixture.raw, fixture.inv, cacheOptions{check: true}); code != 0 {
		t.Fatalf("valid cache code = %d", code)
	}

	name := filepath.Base(fixture.dest)
	if name != fixture.inv.Digest || len(name) != 64 || strings.ToLower(name) != name {
		t.Fatalf("generation name = %q, digest = %q", name, fixture.inv.Digest)
	}

	for _, character := range name {
		if (character < '0' || character > '9') && (character < 'a' || character > 'f') {
			t.Fatalf("generation name %q is not lowercase hexadecimal", name)
		}
	}

	missing := filepath.Join(t.TempDir(), "missing")
	if code := verifyCache(missing, fixture.raw, fixture.inv, cacheOptions{check: true}); code != 1 {
		t.Fatalf("missing cache code = %d, want 1", code)
	}

	if _, err := os.Lstat(missing); !os.IsNotExist(err) {
		t.Fatalf("verify created missing root: %v", err)
	}

	cases := []struct {
		name   string
		mutate func(*testing.T, string)
	}{
		{"missing completion marker", func(t *testing.T, directory string) {
			t.Helper()

			if err := os.Remove(filepath.Join(directory, "complete.json")); err != nil {
				t.Fatal(err)
			}
		}},
		{"missing artifact", func(t *testing.T, directory string) {
			t.Helper()

			if err := os.Remove(filepath.Join(directory, "files", "a")); err != nil {
				t.Fatal(err)
			}
		}},
		{"checksum mismatch", func(t *testing.T, directory string) {
			t.Helper()
			legacyWrite(t, filepath.Join(directory, "files", "a"), []byte("tampered"))
		}},
		{"inventory disagreement", func(t *testing.T, directory string) {
			t.Helper()
			legacyWrite(t, filepath.Join(directory, "artifacts.json"), []byte("[]\n"))
		}},
		{"malformed metadata", func(t *testing.T, directory string) {
			t.Helper()
			legacyWrite(t, filepath.Join(directory, "artifacts.json"), []byte("not json"))
		}},
		{"invalid OCI layout", func(t *testing.T, directory string) {
			t.Helper()
			legacyWrite(t, filepath.Join(directory, "oci", "kind-node", "oci-layout"), []byte(`{"imageLayoutVersion":"9.9.9"}`))
			legacyWrite(t, filepath.Join(directory, "oci", "kind-node", "index.json"), []byte(`{"manifests":[]}`))
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			broken := newLegacyCommandFixture(t)
			tc.mutate(t, broken.dest)

			if code := verifyCache(broken.root, broken.raw, broken.inv, cacheOptions{check: true}); code != 1 {
				t.Fatalf("verify code = %d, want 1", code)
			}
		})
	}
}

func TestLegacyPruneWiringRemovesOnlyStaleVerifiedGenerations(t *testing.T) {
	fixture := newLegacyCommandFixture(t)
	oldRaw := []byte(strings.Replace(string(fixture.raw), "id: a", "id: old", 1))

	old, err := store.PopulateContext(context.Background(), fixture.root, fixture.mirror, oldRaw)
	if err != nil {
		t.Fatal(err)
	}

	if old == fixture.dest {
		t.Fatal("old lock selected the active generation")
	}

	if err = pruneCache(context.Background(), fixture.root, fixture.inv, cacheOptions{prune: true}); err != nil {
		t.Fatal(err)
	}

	if _, statErr := os.Stat(old); !os.IsNotExist(statErr) {
		t.Fatalf("stale generation retained: %v", statErr)
	}

	if _, statErr := os.Stat(fixture.dest); statErr != nil {
		t.Fatalf("active generation removed: %v", statErr)
	}

	if code := verifyCache(fixture.root, fixture.raw, fixture.inv, cacheOptions{check: true}); code != 0 {
		t.Fatalf("verify after prune code = %d", code)
	}

	missing := filepath.Join(t.TempDir(), "missing")
	if err = pruneCache(context.Background(), missing, fixture.inv, cacheOptions{prune: true}); err != nil {
		t.Fatal(err)
	}

	if _, statErr := os.Lstat(missing); !os.IsNotExist(statErr) {
		t.Fatalf("prune created missing root: %v", statErr)
	}

	if err = pruneCache(context.Background(), fixture.root, fixture.inv, cacheOptions{}); err != nil {
		t.Fatal(err)
	}
}
