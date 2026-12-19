package stockkernel

import (
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestOfflineCacheMissAndVerifiedHit(t *testing.T) {
	repo, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}

	tmp := t.TempDir()

	bin := filepath.Join(tmp, "bin")
	if err = os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}

	scripts := map[string]string{
		"curl":     "#!/bin/sh\nprintf called > \"$CURL_MARKER\"\nexit 1\n",
		"rpm2cpio": "#!/bin/sh\nprintf fixture-config\n",
		"cpio":     "#!/bin/sh\ncat\n",
	}
	for name, s := range scripts {
		if err = os.WriteFile(filepath.Join(bin, name), []byte(s), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	raw, err := os.ReadFile(filepath.Join(repo, "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	var doc struct {
		Kernel struct {
			Stock struct {
				RPMs []struct {
					URL string `yaml:"url"`
					SHA string `yaml:"sha256"`
				} `yaml:"rpms"`
			} `yaml:"stock"`
		} `yaml:"kernel_comparison"`
	}
	if err = yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}

	if len(doc.Kernel.Stock.RPMs) != 4 {
		t.Fatal("expected four RPMs")
	}

	payload := []byte("verified fake RPM")
	hash := sha256.Sum256(payload)

	text := string(raw)
	for _, a := range doc.Kernel.Stock.RPMs {
		text = strings.Replace(text, a.SHA, fmt.Sprintf("%x", hash), 1)
	}

	lock := filepath.Join(tmp, "lock.yaml")
	if err = os.WriteFile(lock, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}

	dest := filepath.Join(tmp, "rpms")
	marker := filepath.Join(tmp, "curl-called")
	run := func() (string, error) {
		cmd := exec.Command("bash", filepath.Join(repo, "scripts", "fetch-stock-kernel.sh"))

		cmd.Env = append(
			os.Environ(),
			"OFFLINE=1",
			"GOMAXPROCS=2",
			"PATH="+bin+":"+os.Getenv("PATH"),
			"LOCK="+lock,
			"DEST="+dest,
			"CURL_MARKER="+marker,
		)
		out, e := cmd.CombinedOutput()

		return string(out), e
	}

	out, err := run()
	if err == nil || !strings.Contains(out, "offline cache miss") {
		t.Fatalf("miss %s %v", out, err)
	}

	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("offline miss contacted curl")
	}

	for _, a := range doc.Kernel.Stock.RPMs {
		file := filepath.Join(dest, filepath.Base(a.URL))
		if err = os.WriteFile(file, payload, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	out, err = run()
	if err != nil {
		t.Fatalf("verified hit %s %v", out, err)
	}

	if _, err = os.Stat(marker); !os.IsNotExist(err) {
		t.Fatal("offline hit contacted curl")
	}

	b, err := os.ReadFile(filepath.Join(dest, "config-7.3.0-65.fc46"))
	if err != nil || string(b) != "fixture-config" {
		t.Fatalf("config=%q err=%v", b, err)
	}
}
