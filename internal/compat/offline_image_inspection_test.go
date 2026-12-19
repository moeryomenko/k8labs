package compat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func imageConfig(t *testing.T, dir, imageDir string) string {
	t.Helper()
	text := compatBaseConfig(t)
	text = strings.Replace(
		text,
		"base_image: build/k8labs-base.qcow2",
		"base_image: "+filepath.Join(imageDir, "base.qcow2"),
		1,
	)
	text = strings.Replace(
		text,
		"firmware: build/CLOUDHV.fd",
		"firmware: "+filepath.Join(imageDir, "firmware.fd"),
		1,
	)

	return writeCompatConfig(t, dir, "config.yaml", text)
}

func TestImageInspectionRejectsNonregularAndSymlinkAndIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	imageDir := filepath.Join(dir, "images")
	cfg := imageConfig(t, dir, imageDir)

	stdout, _, err := executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandImage,
		commandList,
	)
	if err == nil || stdout != "" {
		t.Fatalf("missing image directory list stdout=%q err=%v", stdout, err)
	}

	if _, err = os.Lstat(imageDir); !os.IsNotExist(err) {
		t.Fatalf("image list created missing directory: %v", err)
	}

	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandImage,
		commandStatus,
	)
	if err != nil || !strings.Contains(stdout, "(missing)") {
		t.Fatalf("missing image status stdout=%q err=%v", stdout, err)
	}

	if _, err = os.Lstat(imageDir); !os.IsNotExist(err) {
		t.Fatalf("image status created missing directory: %v", err)
	}

	writeCompatFile(t, filepath.Join(imageDir, "base.qcow2"), "abc")
	writeCompatFile(t, filepath.Join(imageDir, "second.qcow2"), "12345")
	writeCompatFile(t, filepath.Join(imageDir, "firmware.fd"), "fw")
	writeCompatFile(t, filepath.Join(imageDir, "ignored.txt"), "ignored")
	before := compatTreeState(t, imageDir)
	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandImage,
		commandList,
	)

	wantList := filepath.Join(imageDir, "base.qcow2") + " (3 bytes)\n" +
		filepath.Join(imageDir, "second.qcow2") + " (5 bytes)\n"
	if err != nil || stdout != wantList {
		t.Fatalf("image list stdout=%q err=%v", stdout, err)
	}

	stdout, _, err = executeCompatCLI(
		quietFlag,
		jsonFlag,
		configFlag,
		cfg,
		commandImage,
		commandStatus,
	)

	var status struct {
		BaseImage imageFile `json:"base_image"`
		Firmware  imageFile `json:"firmware"`
		BakeImage string    `json:"bake_image"`
	}
	if err != nil || json.Unmarshal([]byte(stdout), &status) != nil ||
		!status.BaseImage.Present || status.BaseImage.SizeBytes == nil || *status.BaseImage.SizeBytes != 3 ||
		!status.Firmware.Present || status.Firmware.SizeBytes == nil || *status.Firmware.SizeBytes != 2 ||
		status.BakeImage == "" {
		t.Fatalf("image status JSON stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, imageDir); !reflect.DeepEqual(before, after) {
		t.Fatal("image inspection mutated image directory")
	}

	alias := filepath.Join(imageDir, "alias.qcow2")
	if err = os.Symlink(filepath.Join(imageDir, "second.qcow2"), alias); err != nil {
		t.Fatal(err)
	}

	before = compatTreeState(t, imageDir)

	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandImage,
		commandList,
	)
	if err == nil || !strings.Contains(err.Error(), "not a regular file") || stdout != "" {
		t.Fatalf("symlink image accepted stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, imageDir); !reflect.DeepEqual(before, after) {
		t.Fatal("symlink rejection mutated image directory")
	}

	if err = os.Remove(alias); err != nil {
		t.Fatal(err)
	}

	if err = os.Mkdir(filepath.Join(imageDir, "folder.qcow2"), 0o700); err != nil {
		t.Fatal(err)
	}

	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandImage,
		commandList,
	)
	if err == nil || !strings.Contains(err.Error(), "not a regular file") || stdout != "" {
		t.Fatalf("directory image accepted stdout=%q err=%v", stdout, err)
	}

	if err = os.Remove(filepath.Join(imageDir, "folder.qcow2")); err != nil {
		t.Fatal(err)
	}

	if err = os.Remove(filepath.Join(imageDir, "base.qcow2")); err != nil {
		t.Fatal(err)
	}

	if err = os.Symlink(filepath.Join(imageDir, "second.qcow2"), filepath.Join(imageDir, "base.qcow2")); err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{commandImage, commandList}, {commandImage, commandStatus}} {
		stdout, _, err = executeCompatCLI(append([]string{quietFlag, configFlag, cfg}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "not a regular file") || stdout != "" {
			t.Fatalf("base symlink %v: stdout=%q err=%v", args, stdout, err)
		}
	}

	data, err := os.ReadFile(filepath.Join(imageDir, "second.qcow2"))
	if err != nil || string(data) != "12345" {
		t.Fatalf("symlink target changed: %q %v", data, err)
	}
}
