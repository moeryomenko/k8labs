package firmware

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
	"golang.org/x/sys/unix"
)

const (
	FirmwareCommit       = "d46aa46c8361194521391aa581593e556c707c6e"
	FirmwareTag          = "edk2-stable202508"
	PublicKeyFingerprint = "81b6f09f7be0746ca177e07fdc1503d44803dcf6e701b85c7777ba7f3dc017a4"
	UKIPath              = "build/uki/EFI/BOOT/BOOTX64.EFI"
	QCOW2Path            = "build/k8labs-custom-kernel.qcow2"
)

func LoadManifest(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}

	var m map[string]any
	if err := yaml.Unmarshal(raw, &m); err != nil {
		return nil, err
	}

	if len(m) == 0 {
		return nil, errors.New("manifest not found or empty")
	}

	return m, nil
}

func Flatten(m map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m {
		out[k] = v
	}

	var add func(map[string]any, int)

	add = func(source map[string]any, depth int) {
		for k, v := range source {
			if _, ok := out[k]; !ok {
				out[k] = v
			}

			if nested, ok := v.(map[string]any); ok && depth < 1 {
				add(nested, depth+1)
			}
		}
	}

	for _, name := range []string{"firmware", "uki", "qcow2", "secure_boot", "pins", "hashes", "toolchain"} {
		if section, ok := m[name].(map[string]any); ok {
			add(section, 0)
		}
	}

	addManifestAliases(out)

	return out
}

func addManifestAliases(out map[string]any) {
	for canonical, aliases := range map[string][]string{"uki_sha256": {"uki_hash", "uki_sha"}, "qcow2_sha256": {"qcow2_hash"}, fieldPublicKeyFingerprint: {"public_cert_fingerprint", "key_fingerprint", "fingerprint"}} {
		if _, ok := out[canonical]; !ok {
			for _, alias := range aliases {
				if v, ok := out[alias]; ok {
					out[canonical] = v
					break
				}
			}
		}
	}
}

func SHA256(path string) (string, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}

	f := os.NewFile(uintptr(fd), path)
	defer func() { _ = f.Close() }()

	i, err := f.Stat()
	if err != nil || !i.Mode().IsRegular() {
		return "", errors.New("artifact is not regular")
	}

	h := sha256.New()
	if _, err = io.Copy(h, f); err != nil {
		return "", err
	}

	return hex.EncodeToString(h.Sum(nil)), nil
}

type privateKeyScanner struct {
	root     string
	input    *os.Root
	ignored  map[string]bool
	binary   map[string]bool
	markers  [][]byte
	findings []string
}

func ScanPrivateKeys(root string) ([]string, error) {
	input, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer func() { _ = input.Close() }()

	markers := make([][]byte, 0, 5)
	for _, p := range []string{"", "RSA ", "EC ", "OPENSSH ", "ENCRYPTED "} {
		markers = append(markers, []byte("-----BEGIN "+p+"PRIVATE KEY-----"))
	}

	scanner := &privateKeyScanner{
		root:  root,
		input: input,
		ignored: map[string]bool{
			".git":          true,
			".venv":         true,
			"build":         true,
			"__pycache__":   true,
			".pytest_cache": true,
			".ruff_cache":   true,
			"node_modules":  true,
		},
		binary: map[string]bool{
			".png":   true,
			".jpg":   true,
			".jpeg":  true,
			".gif":   true,
			".ico":   true,
			".qcow2": true,
			".raw":   true,
			".fd":    true,
			".efi":   true,
			".rpm":   true,
		},
		markers:  markers,
		findings: []string{},
	}
	err = filepath.WalkDir(root, scanner.walk)

	return scanner.findings, err
}

func (s *privateKeyScanner) walk(path string, d fs.DirEntry, err error) error {
	if err != nil {
		return err
	}

	if path != s.root && d.IsDir() && s.ignored[d.Name()] {
		return filepath.SkipDir
	}

	if d.IsDir() {
		return nil
	}

	if d.Type()&os.ModeSymlink != 0 {
		return fmt.Errorf("linked scan input: %s", path)
	}

	if !d.Type().IsRegular() {
		return fmt.Errorf("nonregular scan input: %s", path)
	}

	if s.binary[strings.ToLower(filepath.Ext(path))] {
		return nil
	}

	return s.scanFile(path)
}

func (s *privateKeyScanner) scanFile(path string) error {
	relative, e := filepath.Rel(s.root, path)
	if e != nil {
		return e
	}

	f, e := s.input.Open(relative)
	if e != nil {
		return e
	}

	defer func() { _ = f.Close() }()

	data, e := io.ReadAll(io.LimitReader(f, (16<<20)+1))
	if e != nil {
		return e
	}

	prefix := data
	if len(prefix) > 1024 {
		prefix = prefix[:1024]
	}

	if bytes.IndexByte(prefix, 0) >= 0 {
		return nil
	}

	if len(data) > 16<<20 {
		return fmt.Errorf("file too large to scan: %s", path)
	}

	for _, marker := range s.markers {
		if bytes.Contains(data, marker) {
			s.findings = append(s.findings, "private key material found in "+path)
			break
		}
	}

	return nil
}

func Check(manifestPath, root string) ([]string, error) {
	m, err := LoadManifest(manifestPath)
	if err != nil {
		return nil, err
	}

	return checkFirmwareManifest(root, m)
}

func checkFirmwareManifest(root string, m map[string]any) ([]string, error) {
	flat := Flatten(m)
	issues := validateFirmwareFields(flat)

	if section, ok := m["firmware"].(map[string]any); ok {
		nested := map[string]string{
			"source_repo":             firmwareRepoKey,
			"source_commit":           firmwareCommitKey,
			"source_tag":              firmwareTagKey,
			"architecture":            fieldFirmwareArch,
			fieldPublicKeyFingerprint: fieldPublicKeyFingerprint,
		}
		for name, flatName := range nested {
			if value, present := section[name]; present && value != flat[flatName] {
				issues = append(issues, "conflicting firmware pin: "+flatName)
			}
		}
	}

	firmwarePath := filepath.Join(root, "build", "firmware", "k8labs-cloudhv-secureboot.fd")
	if _, e := os.Lstat(firmwarePath); e == nil {
		actual, e := SHA256(firmwarePath)
		if e != nil {
			return nil, e
		}

		section, _ := m["firmware"].(map[string]any)

		recorded, _ := section["sha256"].(string)
		if recorded == "" {
			issues = append(issues, "firmware artifact exists but no firmware sha256 is recorded")
		} else if recorded != actual {
			issues = append(issues, "firmware hash mismatch")
		}
	} else if !os.IsNotExist(e) {
		return nil, e
	}

	return validateFirmwareArtifacts(root, flat, issues)
}

func validateFirmwareArtifacts(root string, flat map[string]any, issues []string) ([]string, error) {
	for _, artifact := range []struct{ label, path, field string }{{"UKI", UKIPath, "uki_sha256"}, {"QCOW2", QCOW2Path, "qcow2_sha256"}} {
		path := filepath.Join(root, artifact.path)
		if _, err := os.Lstat(path); os.IsNotExist(err) {
			continue
		} else if err != nil {
			return nil, err
		}

		actual, err := SHA256(path)
		if err != nil {
			return nil, err
		}

		recorded, ok := flat[artifact.field].(string)
		if !ok || recorded == "" {
			issues = append(issues, fmt.Sprintf("%s artifact exists but no %s is recorded", artifact.label, artifact.field))
		} else if recorded != actual {
			issues = append(issues, fmt.Sprintf("%s hash mismatch", artifact.label))
		}
	}

	findings, err := ScanPrivateKeys(root)
	if err != nil {
		return nil, err
	}

	return append(issues, findings...), nil
}

func validateFirmwareFields(flat map[string]any) []string {
	issues := []string{}

	for _, field := range []string{firmwareRepoKey, firmwareCommitKey, firmwareTagKey, fieldFirmwareArch, fieldPublicKeyFingerprint} {
		value, ok := flat[field]
		if !ok || value == nil || value == "" {
			issues = append(issues, "missing required pin field: "+field)
		}
	}

	expectedPins := map[string]string{
		firmwareRepoKey:           "https://github.com/tianocore/edk2.git",
		firmwareCommitKey:         FirmwareCommit,
		firmwareTagKey:            FirmwareTag,
		fieldFirmwareArch:         "x86_64",
		fieldPublicKeyFingerprint: PublicKeyFingerprint,
	}
	for key, want := range expectedPins {
		if value, ok := flat[key]; ok && value != want {
			issues = append(issues, "firmware pin mismatch: "+key)
		}
	}

	return issues
}
