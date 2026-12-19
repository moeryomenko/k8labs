package operational

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const (
	corpusOperationalDigest = "598bc67025741005875d1a642e4019d6f9e52036e06028c3733dac6014dc9459"
	corpusOperationalConfig = `schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 1
      ram: 1024
      disk: 10240
`
)

func TestLegacyConfigLockImageCorpusCLI(t *testing.T) {
	root := repositoryRoot(t)
	bin := t.TempDir()
	build := exec.Command("go", "build", "-o", bin, "./cmd/k8labs", "./cmd/lock")
	build.Dir = root

	build.Env = append(os.Environ(), "GOMAXPROCS=2")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build corpus binaries: %v: %s", err, out)
	}

	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	env := append(os.Environ(), "HOME="+home, "XDG_CACHE_HOME="+filepath.Join(home, "cache"))

	run := func(name string, args ...string) ([]byte, error) {
		t.Helper()

		cmd := exec.Command(filepath.Join(bin, name), args...)
		cmd.Env = env

		return cmd.CombinedOutput()
	}

	t.Run("config invalid UTF-8", func(t *testing.T) {
		cfg := filepath.Join(dir, "invalid.yaml")
		if err := os.WriteFile(cfg, []byte("schema_version: 1\n# \xff\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := run("k8labs", "--quiet", "--config", cfg, "cluster", "list")

		want := "error: configuration error: failed to read " + cfg + "\n"
		if err == nil || string(out) != want {
			t.Fatalf("out=%q err=%v, want %q", out, err, want)
		}
	})

	t.Run("image hidden qcow2 excluded", func(t *testing.T) {
		imageDir := filepath.Join(dir, "images")
		if err := os.MkdirAll(imageDir, 0o700); err != nil {
			t.Fatal(err)
		}

		for name, body := range map[string]string{
			".qcow2":        "hidden-only",
			".hidden.qcow2": "hid",
		} {
			if err := os.WriteFile(filepath.Join(imageDir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}

		cfg := filepath.Join(dir, "image.yaml")

		text := "schema_version: 1\nglobal:\n  base_image: " + filepath.Join(imageDir, "base.qcow2") +
			"\n  firmware: " + filepath.Join(imageDir, "firmware.fd") + "\n" +
			strings.Replace(corpusOperationalConfig, "schema_version: 1\n", "", 1)
		if err := os.WriteFile(cfg, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := run("k8labs", "--quiet", "--config", cfg, "image", "list")

		want := filepath.Join(imageDir, ".hidden.qcow2") + " (3 bytes)\n"
		if err != nil || string(out) != want {
			t.Fatalf("out=%q err=%v, want %q", out, err, want)
		}
	})

	t.Run("lock complex canonical keys and read errors", func(t *testing.T) {
		base, err := os.ReadFile(filepath.Join(root, "versions.lock.yaml"))
		if err != nil {
			t.Fatal(err)
		}

		complexLock := filepath.Join(dir, "complex.lock.yaml")

		body := append(append([]byte(nil), base...), []byte(
			"x_extra: {{z: 1, a: 2}: value}\nx_custom: {!foo bar: 1}\nx_collision: {\"1\": first, 1: second}\n",
		)...)
		if err := os.WriteFile(complexLock, body, 0o600); err != nil {
			t.Fatal(err)
		}

		out, err := run("lock", "--lock", complexLock)
		if err != nil || string(out) != "lock_sha256="+corpusOperationalDigest+"\n" {
			t.Fatalf("lock digest out=%q err=%v", out, err)
		}

		jsonOut, err := run("lock", "--lock", complexLock, "--json")
		if err != nil {
			t.Fatal(err)
		}

		sum := sha256.Sum256(jsonOut)
		if hex.EncodeToString(sum[:]) != corpusOperationalDigest ||
			!strings.Contains(string(jsonOut), `"x_extra":{"z: 1\na: 2":"value"}`) {
			t.Fatalf("canonical JSON = %q", jsonOut)
		}

		bomLock := filepath.Join(dir, "bom.lock.yaml")

		bom := append([]byte{0xEF, 0xBB, 0xBF}, base...)
		if err := os.WriteFile(bomLock, bom, 0o600); err != nil {
			t.Fatal(err)
		}

		if out, err = run("lock", "--lock", bomLock); err == nil || !strings.Contains(string(out), "byte order mark") {
			t.Fatalf("BOM lock out=%q err=%v", out, err)
		}

		cfg := filepath.Join(dir, "cache.yaml")

		text := "management:\n  lock_file: " + bomLock + "\n" +
			strings.Replace(corpusOperationalConfig, "schema_version: 1\n", "", 1)
		if err := os.WriteFile(cfg, []byte("schema_version: 1\n"+text), 0o600); err != nil {
			t.Fatal(err)
		}

		out, err = run("k8labs", "--quiet", "--config", cfg, "cache", "verify")
		if err == nil || string(out) != "error: lock file error: failed to parse "+bomLock+"\n" {
			t.Fatalf("cache BOM lock out=%q err=%v", out, err)
		}
	})
}
