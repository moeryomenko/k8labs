package guestupgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func archive(t *testing.T, files map[string]string) []byte {
	t.Helper()

	var buf bytes.Buffer

	gz := gzip.NewWriter(&buf)

	tw := tar.NewWriter(gz)
	for name, body := range files {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: int64(len(body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}

		if _, err := tw.Write([]byte(body)); err != nil {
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

func fixture(t *testing.T, missing bool) (lockBytes []byte, cachePath, repoPath, workPath, outputPath string) {
	t.Helper()

	raw, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		t.Fatal(err)
	}

	var doc map[string]any
	if err = json.Unmarshal(canonical, &doc); err != nil {
		t.Fatal(err)
	}

	first := doc["kubernetes_upgrade_matrix"].([]any)[0].(map[string]any)
	version := first["kubernetes"].(string)

	control := map[string]string{}
	for _, name := range binariesFor(controlPlaneName) {
		control["kubernetes/server/bin/"+name] = "locked-" + name
	}

	cri := map[string]string{}

	for _, name := range binariesFor(criOLabel) {
		if missing && name == "crictl" {
			continue
		}

		cri["cri-o/bin/"+name] = "locked-" + name
	}

	payloads := map[string][]byte{
		first["kubelet_artifact"].(string):       []byte("locked-kubelet"),
		first["control_plane_artifact"].(string): archive(t, control),
		first["cri_o_artifact"].(string):         archive(t, cri),
	}
	paths := map[string]string{}

	for _, group := range []string{"artifacts", "guest_upgrade_artifacts"} {
		for _, raw := range doc[group].([]any) {
			a := raw.(map[string]any)

			id := a["id"].(string)
			if b, ok := payloads[id]; ok {
				sum := sha256.Sum256(b)
				a["sha256"] = fmt.Sprintf("%x", sum)
				paths[id] = a["cache_path"].(string)
			}
		}
	}

	raw, err = json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}

	digest, err := lockfile.Digest(raw)
	if err != nil {
		t.Fatal(err)
	}

	base := t.TempDir()

	cacheRoot := filepath.Join(base, "cache")
	for id, b := range payloads {
		p := filepath.Join(cacheRoot, "locks", digest, paths[id])
		if err = os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	repo := filepath.Join(base, "repo")

	for _, name := range []string{kubeletName, controlPlaneName, criOLabel} {
		names := binariesFor(name)

		dir := filepath.Join(repo, "sysext", name, "usr", "bin")
		if err = os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}

		for _, n := range names {
			if err = os.WriteFile(filepath.Join(dir, n), []byte("stale"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}

	if err = os.MkdirAll(filepath.Join(repo, "extensions"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(repo, "extensions", "build.sh"), []byte("fixture"), 0o600); err != nil {
		t.Fatal(err)
	}

	return raw, cacheRoot, repo, filepath.Join(base, "output"), version
}

func fakeBuilder(t *testing.T, calls *int) Runner {
	return func(_ context.Context, script, repo, source, name string) error {
		*calls++

		for _, binary := range binariesFor(name) {
			raw, err := os.ReadFile(filepath.Join(source, "usr", "bin", binary))
			if err != nil || string(raw) != "locked-"+binary {
				t.Fatalf("binary %s: %q %v", binary, raw, err)
			}
		}

		target := filepath.Join(filepath.Dir(script), "release", name+".raw")
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}

		return os.WriteFile(target, []byte("fake image "+name), 0o600)
	}
}

func TestBuildStageUsesLockedInputsAndAtomicPublish(t *testing.T) {
	raw, root, repo, out, version := fixture(t, false)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	calls := 0
	if err := Build(ctx, raw, root, repo, out, version, fakeBuilder(t, &calls)); err != nil {
		t.Fatal(err)
	}

	if calls != 3 {
		t.Fatalf("calls %d", calls)
	}

	if _, err := os.Stat(filepath.Join(out, version, "manifest.json")); err != nil {
		t.Fatal(err)
	}

	old, err := os.ReadFile(filepath.Join(repo, "sysext", kubeletName, "usr", "bin", kubeletName))
	if err != nil || string(old) != "stale" {
		t.Fatal("template changed")
	}

	if err = Build(ctx, raw, root, repo, out, version, fakeBuilder(t, &calls)); err == nil {
		t.Fatal("existing output accepted")
	}
}

func TestMissingArchiveMemberAndTamperFailBeforePublish(t *testing.T) {
	raw, root, repo, out, version := fixture(t, true)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	calls := 0

	err := Build(ctx, raw, root, repo, out, version, fakeBuilder(t, &calls))
	if err == nil || !strings.Contains(err.Error(), "crictl") || calls != 0 {
		t.Fatalf("err=%v calls=%d", err, calls)
	}

	if _, err = os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("failed output published")
	}
}

func TestUnsafeArchiveMemberDoesNotEscape(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"../bin/crio":      "escape",
		"cri-o/bin/crio":   "a",
		"cri-o/bin/crictl": "b",
		"cri-o/bin/pinns":  "c",
	}

	p := filepath.Join(root, "input.tar.gz")
	if err := os.WriteFile(p, archive(t, files), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := extract(context.Background(), p, filepath.Join(root, "out"), criOLabel); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(root, "bin", "crio")); !os.IsNotExist(err) {
		t.Fatal("archive escaped")
	}
}

func TestTamperedArtifactAndRunnerFailureNeverPublish(t *testing.T) {
	t.Run("tampered artifact", func(t *testing.T) {
		raw, root, repo, out, version := fixture(t, false)

		digest, stages, items, err := readLock(raw)
		if err != nil {
			t.Fatal(err)
		}

		item := items[stages[0].Kubelet]

		p := filepath.Join(root, "locks", digest, item.Path)
		if err = os.WriteFile(p, []byte("tampered"), 0o600); err != nil {
			t.Fatal(err)
		}

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		calls := 0
		if err = Build(ctx, raw, root, repo, out, version, fakeBuilder(t, &calls)); err == nil || calls != 0 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}

		if _, err = os.Stat(out); !os.IsNotExist(err) {
			t.Fatal("published tampered build")
		}
	})
	t.Run("runner failure", func(t *testing.T) {
		raw, root, repo, out, version := fixture(t, false)

		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()

		calls := 0

		err := Build(ctx, raw, root, repo, out, version, func(context.Context, string, string, string, string) error {
			calls++
			return fmt.Errorf("fake failure")
		})
		if err == nil || calls != 1 {
			t.Fatalf("err=%v calls=%d", err, calls)
		}

		if _, err = os.Stat(out); !os.IsNotExist(err) {
			t.Fatal("published failed build")
		}
	})
}

func TestDuplicateArchiveMembersFail(t *testing.T) {
	var b bytes.Buffer

	gz := gzip.NewWriter(&b)

	tw := tar.NewWriter(gz)
	for _, name := range []string{"cri-o/bin/crio", "other/bin/crio", "cri-o/bin/crictl", "cri-o/bin/pinns"} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0o755, Size: 1, Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}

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

	dir := t.TempDir()

	p := filepath.Join(dir, "a.tar.gz")
	if err := os.WriteFile(p, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := extract(context.Background(), p, filepath.Join(dir, "out"), criOLabel); err == nil {
		t.Fatal("accepted duplicate archive binary")
	}
}
