package firmware

import (
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRepositoryFirmwareManifest(t *testing.T) {
	m, err := LoadManifest("../../firmware_uki_manifest.yaml")
	if err != nil {
		t.Fatal(err)
	}

	flat := Flatten(m)
	if flat[firmwareCommitKey] != FirmwareCommit || flat[firmwareTagKey] != FirmwareTag ||
		flat[fieldPublicKeyFingerprint] != PublicKeyFingerprint {
		t.Fatal("manifest pins differ")
	}

	uki, ok := m["uki"].(map[string]any)
	if !ok || uki["install_path"] != "EFI/BOOT/BOOTX64.EFI" || uki["fallback_boot"] != true || uki["signed"] != true ||
		m["secure_boot_enabled"] != true {
		t.Fatal("missing secure boot metadata")
	}

	for _, field := range []string{"uki_sha256", "qcow2_sha256"} {
		if flat[field] == strings.Repeat("0", 64) {
			t.Fatalf("placeholder hash %s", field)
		}
	}

	issues, err := Check("../../firmware_uki_manifest.yaml", "../..")
	if err != nil || len(issues) > 0 {
		t.Fatalf("issues %v err %v", issues, err)
	}
}

func TestArtifactHashAndPrivateKeyScan(t *testing.T) {
	root := t.TempDir()
	manifest := filepath.Join(root, "manifest.yaml")

	pins := fmt.Sprintf(
		"firmware_source_repo: https://github.com/tianocore/edk2.git\nfirmware_source_commit: %s\nfirmware_source_tag: %s\nfirmware_arch: x86_64\npublic_key_fingerprint: %s\n",
		FirmwareCommit,
		FirmwareTag,
		PublicKeyFingerprint,
	)
	if err := os.WriteFile(manifest, []byte(pins), 0o600); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(root, QCOW2Path)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	payload := []byte("fixture")
	if err := os.WriteFile(path, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	issues, err := Check(manifest, root)
	if err != nil || len(issues) != 1 || !strings.Contains(issues[0], "no qcow2_sha256") {
		t.Fatalf("issues %v err %v", issues, err)
	}

	sum := sha256.Sum256(payload)
	if err = os.WriteFile(manifest, []byte(fmt.Sprintf("%sqcow2_sha256: %x\n", pins, sum)), 0o600); err != nil {
		t.Fatal(err)
	}

	issues, err = Check(manifest, root)
	if err != nil || len(issues) != 0 {
		t.Fatalf("issues %v err %v", issues, err)
	}

	secret := filepath.Join(root, "secret.txt")
	if err = os.WriteFile(secret, []byte("-----BEGIN "+"PRIVATE KEY-----\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	issues, err = Check(manifest, root)
	if err != nil || len(issues) != 1 || !strings.Contains(issues[0], "private key") {
		t.Fatalf("issues %v err %v", issues, err)
	}
}

func TestRejectsPinConflictsAndUnverifiedFirmware(t *testing.T) {
	root := t.TempDir()
	manifest := filepath.Join(root, "manifest.yaml")
	pins := fmt.Sprintf(
		"firmware_source_repo: https://github.com/tianocore/edk2.git\nfirmware_source_commit: %s\nfirmware_source_tag: %s\nfirmware_arch: x86_64\npublic_key_fingerprint: %s\n",
		FirmwareCommit,
		FirmwareTag,
		PublicKeyFingerprint,
	)

	conflicting := pins + "firmware:\n  source_commit: 0000000000000000000000000000000000000000\n"
	if err := os.WriteFile(manifest, []byte(conflicting), 0o600); err != nil {
		t.Fatal(err)
	}

	issues, err := Check(manifest, root)
	if err != nil || len(issues) == 0 {
		t.Fatal("accepted conflicting commit")
	}

	changed := strings.Replace(pins, FirmwareCommit, strings.Repeat("0", 40), 1)
	if err = os.WriteFile(manifest, []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}

	issues, err = Check(manifest, root)
	if err != nil || len(issues) == 0 {
		t.Fatal("accepted mismatched commit")
	}

	firmwarePath := filepath.Join(root, "build", "firmware", "k8labs-cloudhv-secureboot.fd")
	if err = os.MkdirAll(filepath.Dir(firmwarePath), 0o700); err != nil {
		t.Fatal(err)
	}

	data := []byte("firmware")
	if err = os.WriteFile(firmwarePath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(manifest, []byte(pins), 0o600); err != nil {
		t.Fatal(err)
	}

	issues, err = Check(manifest, root)
	if err != nil || len(issues) == 0 {
		t.Fatal("accepted missing firmware hash")
	}

	sum := sha256.Sum256(data)

	valid := fmt.Sprintf("%sfirmware:\n  sha256: %x\n", pins, sum)
	if err = os.WriteFile(manifest, []byte(valid), 0o600); err != nil {
		t.Fatal(err)
	}

	issues, err = Check(manifest, root)
	if err != nil || len(issues) != 0 {
		t.Fatalf("valid firmware: %v %v", issues, err)
	}
}
