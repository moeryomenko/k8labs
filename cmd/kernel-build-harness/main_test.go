package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const writeAttributesFlag = "--write-gitattributes"

func TestNVRAndPinnedSource(t *testing.T) {
	b, err := os.ReadFile("../../configs/fedora-44-kernel.config-fragment")
	if err != nil {
		t.Fatal(err)
	}

	got, err := nvr(source, b)
	if err != nil || got != "kernel-7.3.0-0.0.next.20261016.64.k8.10439ac.fc44" {
		t.Fatalf("nvr=%s err=%v", got, err)
	}

	if _, err = nvr("unapproved", b); err == nil {
		t.Fatal("wrong source accepted")
	}

	a, err := nvr(source, []byte("x\r\ny\r\n\r\n"))
	if err != nil {
		t.Fatal(err)
	}

	b2, err := nvr(source, []byte("x\ny\n"))
	if err != nil || a != b2 {
		t.Fatal("normalization differs")
	}
}

func TestWriteAttributesOnlyInExplicitRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".gitattributes"), []byte("unrelated filter=custom\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{writeAttributesFlag}, root, &out); err != nil {
		t.Fatal(err)
	}

	b, err := os.ReadFile(filepath.Join(root, ".gitattributes"))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(b), "unrelated filter=custom\n") {
		t.Fatal("unrelated attributes lost")
	}

	for _, name := range requiredRPMs() {
		if !strings.Contains(string(b), name+"-*.rpm filter=lfs") {
			t.Fatal(string(b))
		}
	}
}

func TestLFSUnavailableIsFailClosed(t *testing.T) {
	t.Setenv("K8LABS_LFS_AVAILABLE", "0")

	var out bytes.Buffer
	if err := run([]string{"--ensure-lfs"}, t.TempDir(), &out); err == nil || out.Len() != 0 {
		t.Fatalf("%q %v", out.String(), err)
	}
}

func TestHashVerificationAndForbiddenOptions(t *testing.T) {
	root := t.TempDir()

	data := []byte("artifact")
	if err := os.WriteFile(filepath.Join(root, "artifact.rpm"), data, 0o600); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(data)

	valid := []byte(fmt.Sprintf("artifacts:\n  - cache_path: artifact.rpm\n    sha256: %x\n", sum))
	if err := verifyArtifactHashes(root, valid); err != nil {
		t.Fatal(err)
	}

	bad := []byte("artifacts:\n  - cache_path: artifact.rpm\n    sha256: " + strings.Repeat("0", 64) + "\n")
	if err := verifyArtifactHashes(root, bad); err == nil {
		t.Fatal("wrong artifact hash accepted")
	}

	if err := validateBuildOptions([]string{"--without debuginfo"}); err == nil {
		t.Fatal("forbidden debuginfo option accepted")
	}

	if err := validateBuildOptions([]string{"--without debug"}); err != nil {
		t.Fatal(err)
	}
}

func TestReproducibleRecipePins(t *testing.T) {
	env := map[string]string{
		tarOptionsEnv:            "--mtime=@1792368000 --owner=0 --group=0 --numeric-owner --sort=name",
		"KBUILD_BUILD_TIMESTAMP": "Mon Oct 19 00:00:00 UTC 2026",
		"KBUILD_BUILD_USER":      "k8labs",
		"KBUILD_BUILD_HOST":      "k8labs-build",
	}
	if err := validateRecipe(env, "%_buildtime 1792368000"); err != nil {
		t.Fatal(err)
	}

	if err := validateRecipe(map[string]string{tarOptionsEnv: ""}, ""); err == nil {
		t.Fatal("missing pins accepted")
	}

	if err := validateRecipe(env, ""); err == nil {
		t.Fatal("missing buildtime accepted")
	}
}

func TestAttributesConflictIsPreserved(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, ".gitattributes")

	old := "kernel-core-*.rpm -filter\nunrelated text\n"
	if err := os.WriteFile(p, []byte(old), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{writeAttributesFlag}, root, &out); err == nil {
		t.Fatal("conflicting rule accepted")
	}

	after, err := os.ReadFile(p)
	if err != nil || string(after) != old {
		t.Fatal("conflicting file changed")
	}
}

func TestCheckRejectsChangedLockedNVR(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"configs", "packer/scripts", "bin"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	copyFile := func(src, dst string) {
		b, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(filepath.Join(root, dst), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	copyFile("../../configs/fedora-44-kernel.config-fragment", "configs/fedora-44-kernel.config-fragment")
	copyFile("../../kernel_build_lock.yaml", "kernel_build_lock.yaml")

	lockPath := filepath.Join(root, "kernel_build_lock.yaml")

	lockBytes, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatal(err)
	}

	fragmentBytes, err := os.ReadFile(filepath.Join(root, "configs", "fedora-44-kernel.config-fragment"))
	if err != nil {
		t.Fatal(err)
	}

	updated := strings.Replace(
		string(lockBytes),
		"46c58e1ac6d6a7162a38f31d42ffeda13e5820e800add2dff49dd03505b59497",
		configDigest(fragmentBytes),
		1,
	)

	updated = strings.Replace(
		updated,
		"nvr: kernel-7.3.0-0.0.next.20261016.64.k8.46c58e1.fc44",
		"nvr: kernel-7.3.0-0.0.next.20261016.64.k8."+configDigest(fragmentBytes)[:7]+".fc44",
		1,
	)
	if err = os.WriteFile(lockPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "packer", "scripts", "01-configure-system.sh"), []byte("kernel-modules-extra-"), 0o600); err != nil {
		t.Fatal(err)
	}

	var attrs strings.Builder
	for _, name := range requiredRPMs() {
		fmt.Fprintf(&attrs, "%s-*.rpm filter=lfs\n", name)
	}

	if err := os.WriteFile(filepath.Join(root, ".gitattributes"), []byte(attrs.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{"git", "git-lfs"} {
		if err := os.WriteFile(filepath.Join(root, "bin", name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", filepath.Join(root, "bin"))
	t.Setenv("K8LABS_LFS_AVAILABLE", "1")
	t.Setenv("GIT_LFS_AVAILABLE", "1")
	t.Setenv("K8LABS_LFS_STORAGE_AVAILABLE", "1")

	if err := check(root); err != nil {
		t.Fatalf("valid lock: %v", err)
	}

	configPath := filepath.Join(root, "configs", "fedora-44-kernel.config-fragment")
	if err := os.WriteFile(configPath, append(append([]byte(nil), fragmentBytes...), []byte("# changed\n")...), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := check(root); err == nil || !strings.Contains(err.Error(), "config fragment digest differs") {
		t.Fatalf("config drift accepted: %v", err)
	}

	if err := os.WriteFile(configPath, fragmentBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	p := filepath.Join(root, "kernel_build_lock.yaml")

	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}

	changed := strings.Replace(
		string(b),
		"nvr: kernel-7.3.0-0.0.next.20261016.64.k8."+configDigest(fragmentBytes)[:7]+".fc44",
		"nvr: kernel-invalid",
		1,
	)
	if changed == string(b) {
		t.Fatal("NVR fixture missing")
	}

	if err = os.WriteFile(p, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}

	if err = check(root); err == nil {
		t.Fatal("changed NVR accepted")
	}
}

func TestRecordedKernelLockAndReleasePolicy(t *testing.T) {
	raw, err := os.ReadFile("../../kernel_build_lock.yaml")
	if err != nil {
		t.Fatal(err)
	}

	var doc struct {
		Source   string   `yaml:"source_commit"`
		Image    string   `yaml:"fedora_image"`
		NVR      string   `yaml:"nvr"`
		Builds   int      `yaml:"clean_builds_required"`
		HSM      bool     `yaml:"hsm_signature_required"`
		Approval bool     `yaml:"operator_approval_required"`
		Options  []string `yaml:"rpmbuild_opts"`
		Recipe   struct {
			Timestamp string `yaml:"kbuild_build_timestamp"`
			User      string `yaml:"kbuild_build_user"`
			Host      string `yaml:"kbuild_build_host"`
			Tar       string `yaml:"tar_options"`
			Macro     string `yaml:"rpm_macro"`
		} `yaml:"reproducible_build"`
	}
	if err = yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}

	if doc.Source != source || doc.Image != image || !strings.HasPrefix(doc.NVR, "kernel-") || doc.Builds != 2 ||
		!doc.HSM ||
		!doc.Approval {
		t.Fatal("release pins differ")
	}

	if err = validateBuildOptions(doc.Options); err != nil {
		t.Fatal(err)
	}

	env := map[string]string{
		tarOptionsEnv:            doc.Recipe.Tar,
		"KBUILD_BUILD_TIMESTAMP": doc.Recipe.Timestamp,
		"KBUILD_BUILD_USER":      doc.Recipe.User,
		"KBUILD_BUILD_HOST":      doc.Recipe.Host,
	}
	if err = validateRecipe(env, doc.Recipe.Macro); err != nil {
		t.Fatal(err)
	}

	if len(requiredRPMs()) != 4 {
		t.Fatalf("runtime RPM count %d", len(requiredRPMs()))
	}

	want := map[string]bool{
		"kernel-core":          true,
		"kernel-modules":       true,
		"kernel-modules-core":  true,
		"kernel-modules-extra": true,
	}
	for _, name := range requiredRPMs() {
		if !want[name] {
			t.Fatalf("unexpected RPM %s", name)
		}

		delete(want, name)
	}

	if len(want) != 0 {
		t.Fatal(want)
	}
}

func TestWriteAttributesRejectsSymlink(t *testing.T) {
	root, outside := t.TempDir(), filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(outside, []byte("sentinel\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, filepath.Join(root, ".gitattributes")); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	if err := run([]string{writeAttributesFlag}, root, &out); err == nil {
		t.Fatal("accepted symlinked attributes")
	}

	data, err := os.ReadFile(outside)
	if err != nil || string(data) != "sentinel\n" {
		t.Fatalf("outside file changed: %q %v", data, err)
	}
}
