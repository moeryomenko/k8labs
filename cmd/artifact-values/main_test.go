package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPinnedStockAndSysextResolution(t *testing.T) {
	root := filepath.Join("..", "..")
	lock := filepath.Join(root, "versions.lock.yaml")
	manifest := filepath.Join(root, "extensions", "manifest.yaml")

	var out bytes.Buffer
	if err := run([]string{stockLabel, lock, fixtureKernelRelease}, &out); err != nil ||
		strings.Count(out.String(), "\n") != 4 {
		t.Fatalf("stock %q %v", out.String(), err)
	}

	out.Reset()

	if err := run([]string{"sysext", manifest, lock}, &out); err != nil ||
		len(strings.Split(strings.TrimSpace(out.String()), "|")) != 22 {
		t.Fatalf("extensions %q %v", out.String(), err)
	}

	if err := run([]string{stockLabel, lock, "wrong"}, &out); err == nil {
		t.Fatal("wrong version accepted")
	}

	b, err := os.ReadFile(lock)
	if err != nil {
		t.Fatal(err)
	}

	p := filepath.Join(t.TempDir(), "lock.yaml")
	if err = os.WriteFile(p, []byte(strings.Replace(string(b), "schema_version: 2", "schema_version: 99", 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = run([]string{stockLabel, p, fixtureKernelRelease}, &out); err == nil {
		t.Fatal("invalid lock accepted")
	}
}

func TestStockRejectsUnsafeEntriesBeforePrinting(t *testing.T) {
	raw, err := os.ReadFile("../../versions.lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	source := string(raw)

	for _, tc := range []struct{ name, old, new string }{
		{"http", "https://kojipkgs.fedoraproject.org/packages/kernel/7.3.0/65.fc46/x86_64/kernel-core-7.3.0-65.fc46.x86_64.rpm", "http://example.invalid/core.rpm"},
		{"query", "kernel-core-7.3.0-65.fc46.x86_64.rpm\"", "kernel-core-7.3.0-65.fc46.x86_64.rpm?x=1\""},
		{"bad hash", "8f5559bbc6b6c469c85738bcf255d3c3b39799089a309df67b97bef7b67316b4", "8F5559bbc6b6c469c85738bcf255d3c3b39799089a309df67b97bef7b67316b4"},
		{"unsafe id", "id: kernel-core", "id: ../unsafe"},
		{"duplicate id", "id: kernel-modules\n", "id: kernel-core\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(source, tc.old) {
				t.Fatal("fixture marker missing")
			}

			p := filepath.Join(t.TempDir(), "lock.yaml")
			if err := os.WriteFile(p, []byte(strings.Replace(source, tc.old, tc.new, 1)), 0o600); err != nil {
				t.Fatal(err)
			}

			var out bytes.Buffer
			if err := run([]string{stockLabel, p, fixtureKernelRelease}, &out); err == nil || out.Len() != 0 {
				t.Fatalf("err=%v out=%q", err, out.String())
			}
		})
	}
}
