// Command kernel-build-harness validates the pinned kernel build recipe.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"go.yaml.in/yaml/v3"
)

const (
	source = "2efb7a11f1aa4d2dc285fe2680cca22cb9f72f64"
	image  = "registry.fedoraproject.org/fedora@sha256:10667e171df877cedd245b7065238143e09eaae7da4656d3e62eb7c094378011"
)

func requiredConfig() []string {
	return []string{
		"CONFIG_SCHED_CLASS_EXT",
		"CONFIG_BPF_SYSCALL",
		"CONFIG_BPF_JIT",
		"CONFIG_DEBUG_INFO_BTF",
		"CONFIG_CGROUPS",
		"CONFIG_CGROUP_SCHED",
		"CONFIG_CFS_BANDWIDTH",
		"CONFIG_FAIR_GROUP_SCHED",
		"CONFIG_DEBUG_FS",
		"CONFIG_PREEMPT_DYNAMIC",
		"CONFIG_EFI_STUB",
		"CONFIG_MODULE_SIG",
	}
}

func requiredRPMs() []string {
	return []string{"kernel-core", "kernel-modules", "kernel-modules-core", "kernel-modules-extra"}
}

func configDigest(fragment []byte) string {
	s := strings.ReplaceAll(string(fragment), "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	s = strings.TrimRight(s, "\n") + "\n"
	h := sha256.Sum256([]byte(s))

	return fmt.Sprintf("%x", h)
}

func nvr(commit string, fragment []byte) (string, error) {
	if commit != source {
		return "", fmt.Errorf("source commit is not the pinned source")
	}

	return "kernel-7.3.0-0.0.next.20261016.64.k8." + configDigest(fragment)[:7] + ".fc44", nil
}

func lfs(root string) error {
	for _, k := range []string{"K8LABS_LFS_AVAILABLE", "GIT_LFS_AVAILABLE", "K8LABS_LFS_STORAGE_AVAILABLE"} {
		if os.Getenv(k) == "0" {
			return fmt.Errorf("git LFS storage is unavailable")
		}
	}

	if _, err := exec.LookPath("git-lfs"); err != nil {
		return fmt.Errorf("git LFS storage is unavailable")
	}

	cmd := exec.Command("git", "-C", root, "lfs", "version")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("git LFS storage is unavailable")
	}

	return nil
}

func validateProvisioner(text string) error {
	if !strings.Contains(text, "kernel-modules-extra-") ||
		strings.Contains(text, "Exact kernel") && strings.Contains(text, "is unavailable") {
		return fmt.Errorf("RPM install path is not fail-closed on exact package hashes")
	}

	return nil
}

func validateKernelBuildRepository(root string) error {
	attrs, err := os.ReadFile(filepath.Join(root, ".gitattributes"))
	if err != nil {
		return err
	}

	if err := checkRPMTracking(root, attrs); err != nil {
		return err
	}

	provisioner, err := os.ReadFile(filepath.Join(root, "packer", "scripts", "01-configure-system.sh"))
	if err != nil {
		return err
	}

	return validateProvisioner(string(provisioner))
}

func validateBuildLockHeader(root string, b []byte) error {
	var v struct {
		Source string `yaml:"source_commit"`
		Image  string `yaml:"fedora_image"`
	}
	if err := yaml.Unmarshal(b, &v); err != nil {
		return err
	}

	if v.Source != "" && v.Source != source {
		return fmt.Errorf("kernel build lock source commit mismatch")
	}

	if v.Image != "" && v.Image != image {
		return fmt.Errorf("kernel build lock Fedora image mismatch")
	}

	return verifyArtifactHashes(root, b)
}

type kernelSafetyLock struct {
	NVR        string   `yaml:"nvr"`
	ConfigHash string   `yaml:"config_fragment_sha256"`
	Options    []string `yaml:"rpmbuild_opts"`
	Builds     int      `yaml:"clean_builds_required"`
	HSM        bool     `yaml:"hsm_signature_required"`
	Approval   bool     `yaml:"operator_approval_required"`
	Recipe     struct {
		Timestamp string `yaml:"kbuild_build_timestamp"`
		User      string `yaml:"kbuild_build_user"`
		Host      string `yaml:"kbuild_build_host"`
		Tar       string `yaml:"tar_options"`
		Macro     string `yaml:"rpm_macro"`
	} `yaml:"reproducible_build"`
}

func validateKernelReleasePolicy(s *kernelSafetyLock) error {
	if err := validateBuildOptions(s.Options); err != nil {
		return err
	}

	if s.Builds != 2 || !s.HSM || !s.Approval {
		return fmt.Errorf("kernel release policy is not pinned")
	}

	return nil
}

func validateKernelReleaseDigest(s *kernelSafetyLock, actualConfigDigest string) error {
	if len(s.ConfigHash) != 64 {
		return fmt.Errorf("invalid recorded config hash")
	}

	if _, err := hex.DecodeString(s.ConfigHash); err != nil {
		return err
	}

	if s.ConfigHash != actualConfigDigest {
		return fmt.Errorf(
			"kernel config fragment digest differs from historical lock: actual %s recorded %s",
			actualConfigDigest,
			s.ConfigHash,
		)
	}

	recorded := "kernel-7.3.0-0.0.next.20261016.64.k8." + s.ConfigHash[:7] + ".fc44"
	if s.NVR != recorded {
		return fmt.Errorf("recorded kernel NVR does not match config hash")
	}

	return nil
}

func validatePinnedKernelRelease(b []byte, actualConfigDigest string) error {
	var safety kernelSafetyLock
	if err := yaml.Unmarshal(b, &safety); err != nil {
		return err
	}

	if err := validateKernelReleasePolicy(&safety); err != nil {
		return err
	}

	if err := validateRecipe(
		map[string]string{
			tarOptionsEnv:            safety.Recipe.Tar,
			"KBUILD_BUILD_TIMESTAMP": safety.Recipe.Timestamp,
			"KBUILD_BUILD_USER":      safety.Recipe.User,
			"KBUILD_BUILD_HOST":      safety.Recipe.Host,
		},
		safety.Recipe.Macro,
	); err != nil {
		return err
	}

	return validateKernelReleaseDigest(&safety, actualConfigDigest)
}

func validateKernelBuildLock(root, actualConfigDigest string) error {
	b, err := os.ReadFile(filepath.Join(root, "kernel_build_lock.yaml"))
	if err != nil {
		return err
	}

	if len(b) == 0 {
		return fmt.Errorf("kernel build lock is empty")
	}

	if err := validateBuildLockHeader(root, b); err != nil {
		return err
	}

	return validatePinnedKernelRelease(b, actualConfigDigest)
}

func check(root string) error {
	b, err := os.ReadFile(filepath.Join(root, "configs", "fedora-44-kernel.config-fragment"))
	if err != nil {
		return err
	}

	if err := checkRequiredConfig(b); err != nil {
		return err
	}

	actualConfigDigest := configDigest(b)
	if _, err := nvr(source, b); err != nil {
		return err
	}

	if err := validateKernelBuildRepository(root); err != nil {
		return err
	}

	return validateKernelBuildLock(root, actualConfigDigest)
}

func checkRequiredConfig(b []byte) error {
	enabled := map[string]bool{}

	for _, line := range strings.Split(string(b), "\n") {
		key, value, ok := strings.Cut(strings.TrimSpace(line), "=")
		if ok && strings.TrimSpace(value) == "y" {
			enabled[strings.TrimSpace(key)] = true
		}
	}

	for _, k := range requiredConfig() {
		if !enabled[k] {
			return fmt.Errorf("config fragment does not enable %s", k)
		}
	}

	return nil
}

func checkRPMTracking(root string, attrs []byte) error {
	for _, name := range requiredRPMs() {
		found := false

		for _, line := range strings.Split(string(attrs), "\n") {
			if strings.Contains(line, name+"-") && strings.Contains(line, "filter=lfs") {
				found = true
			}
		}

		if !found {
			return fmt.Errorf("missing Git LFS tracking for %s", name)
		}
	}

	if err := lfs(root); err != nil {
		return err
	}

	return nil
}

func readGitAttributes(repo *os.Root, path string) (info os.FileInfo, text string, err error) {
	info, err = repo.Lstat(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, "", err
	}

	if err == nil && (!info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0) {
		return nil, "", fmt.Errorf("gitattributes is not a regular file")
	}

	existing, err := repo.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, "", err
	}

	return info, string(existing), nil
}

func buildGitAttributesAdditions(text string) (string, error) {
	var additions strings.Builder

	for _, name := range requiredRPMs() {
		pattern := name + "-*.rpm"
		found := false

		for _, line := range strings.Split(text, "\n") {
			fields := strings.Fields(line)
			if len(fields) > 0 && fields[0] == pattern {
				if line != pattern+" filter=lfs diff=lfs merge=lfs -text" {
					return "", fmt.Errorf("conflicting LFS rule %s", pattern)
				}

				found = true
			}
		}

		if !found {
			fmt.Fprintf(&additions, "%s filter=lfs diff=lfs merge=lfs -text\n", pattern)
		}
	}

	return additions.String(), nil
}

func appendGitAttributesText(text, additions string) string {
	if text != "" && !strings.HasSuffix(text, "\n") {
		text += "\n"
	}

	return text + additions
}

func gitAttributesMode(info os.FileInfo) os.FileMode {
	mode := os.FileMode(0o644)
	if info != nil {
		mode = info.Mode().Perm()
	}

	return mode
}

func writeGitAttributes(root string, out io.Writer) error {
	repo, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() { _ = repo.Close() }()

	const path = ".gitattributes"

	info, text, err := readGitAttributes(repo, path)
	if err != nil {
		return err
	}

	additions, err := buildGitAttributesAdditions(text)
	if err != nil {
		return err
	}

	if additions != "" {
		text = appendGitAttributesText(text, additions)
		if err := repo.WriteFile(path, []byte(text), gitAttributesMode(info)); err != nil {
			return err
		}
	}

	_, err = fmt.Fprintln(out, "wrote .gitattributes")

	return err
}

func ensureLFS(root string, out io.Writer) error {
	if err := lfs(root); err != nil {
		return err
	}

	_, err := fmt.Fprintln(out, "Git LFS storage available")

	return err
}

func deriveNVR(commit, fragment string, out io.Writer) error {
	b, err := os.ReadFile(fragment)
	if err != nil {
		return err
	}

	value, err := nvr(commit, b)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintln(out, value)

	return err
}

func runCheck(root string, out io.Writer) error {
	if err := check(root); err != nil {
		return err
	}

	_, err := fmt.Fprintln(out, "kernel build harness OK")

	return err
}

func runConfigMutations(root string, out io.Writer, write, ensure bool) error {
	if write {
		if err := writeGitAttributes(root, out); err != nil {
			return err
		}
	}

	if ensure {
		if err := ensureLFS(root, out); err != nil {
			return err
		}
	}

	return nil
}

func noHarnessOperation(ensure, write bool) bool {
	return !ensure && !write
}

func run(args []string, root string, out io.Writer) error {
	fs := flag.NewFlagSet("kernel-build-harness", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	checkFlag := fs.Bool("check", false, "")
	derive := fs.Bool("derive-nvr", false, "")
	ensure := fs.Bool("ensure-lfs", false, "")
	write := fs.Bool("write-gitattributes", false, "")
	commit := fs.String("source-commit", source, "")

	fragment := fs.String("config-fragment", filepath.Join(root, "configs", "fedora-44-kernel.config-fragment"), "")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected arguments")
	}

	if *write || *ensure {
		if err := runConfigMutations(root, out, *write, *ensure); err != nil {
			return err
		}
	}

	if *derive {
		return deriveNVR(*commit, *fragment, out)
	}

	if *checkFlag {
		return runCheck(root, out)
	}

	if noHarnessOperation(*ensure, *write) {
		return fmt.Errorf("operation required")
	}

	return nil
}

func main() {
	root, err := os.Getwd()
	if err == nil {
		err = run(os.Args[1:], root, os.Stdout)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}
}

func validateRecipe(env map[string]string, macros string) error {
	for _, v := range []string{"--mtime=@1792368000", "--owner=0", "--group=0", "--sort=name"} {
		if !strings.Contains(env[tarOptionsEnv], v) {
			return fmt.Errorf("TAR_OPTIONS missing %s", v)
		}
	}

	for _, k := range []string{"KBUILD_BUILD_TIMESTAMP", "KBUILD_BUILD_USER", "KBUILD_BUILD_HOST"} {
		if env[k] == "" {
			return fmt.Errorf("%s is not pinned", k)
		}
	}

	if env["KBUILD_BUILD_TIMESTAMP"] != "Mon Oct 19 00:00:00 UTC 2026" || env["KBUILD_BUILD_USER"] != "k8labs" ||
		env["KBUILD_BUILD_HOST"] != "k8labs-build" {
		return fmt.Errorf("kernel build identity differs from pinned recipe")
	}

	if !strings.Contains(macros, "%_buildtime 1792368000") {
		return fmt.Errorf("_buildtime is not pinned")
	}

	return nil
}

func validateBuildOptions(opts []string) error {
	for _, v := range opts {
		if strings.Contains(v, "--without debuginfo") {
			return fmt.Errorf("forbidden --without debuginfo removes BTF")
		}
	}

	return nil
}

func appendArtifactList(entries []map[string]any, v any) []map[string]any {
	if list, ok := v.([]any); ok {
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				entries = append(entries, m)
			}
		}
	}

	return entries
}

func collectArtifactEntries(doc map[string]any) []map[string]any {
	var entries []map[string]any

	if groups, ok := doc["artifacts"].(map[string]any); ok {
		for _, v := range groups {
			entries = appendArtifactList(entries, v)
		}
	} else {
		entries = appendArtifactList(entries, doc["artifacts"])
	}

	for _, key := range []string{"non_lfs_artifacts", "out_of_lfs", "locked_artifacts", "non_lfs", "runtime_rpms"} {
		entries = appendArtifactList(entries, doc[key])
	}

	return entries
}

func artifactDigest(entry map[string]any) (digest string, ok bool, err error) {
	rawDigest, exists := entry["sha256"]
	if !exists || rawDigest == nil {
		return "", false, nil
	}

	digest, ok = rawDigest.(string)
	if !ok || digest == "" {
		return "", false, fmt.Errorf("invalid artifact digest")
	}

	if len(digest) != 64 {
		return "", false, fmt.Errorf("invalid artifact digest")
	}

	if _, err := hex.DecodeString(digest); err != nil {
		return "", false, fmt.Errorf("invalid artifact digest")
	}

	return digest, true, nil
}

func artifactEntryName(entry map[string]any) string {
	name := ""

	for _, key := range []string{"cache_path", "path", "file"} {
		if v, ok := entry[key].(string); ok && v != "" {
			name = v
			break
		}
	}

	return name
}

func unsafeArtifactPath(name string) bool {
	return filepath.IsAbs(name) || filepath.Clean(name) != name || name == ".." || strings.HasPrefix(name, "../")
}

func artifactFileDigest(path string) (string, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return "", err
	}

	f := os.NewFile(uintptr(fd), path)

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return "", err
	}

	if !info.Mode().IsRegular() {
		_ = f.Close()
		return "", fmt.Errorf("artifact is not regular")
	}

	h := sha256.New()
	_, err = io.Copy(h, f)
	closeErr := f.Close()

	if err != nil {
		return "", err
	}

	if closeErr != nil {
		return "", closeErr
	}

	return fmt.Sprintf("%x", h.Sum(nil)), nil
}

func verifyArtifactFile(root, name, digest string) error {
	path := filepath.Join(root, name)

	resolved, err := filepath.EvalSymlinks(path)
	if os.IsNotExist(err) {
		return nil
	}

	if err != nil {
		return err
	}

	if resolved != path {
		return fmt.Errorf("artifact contains a symlink")
	}

	actual, err := artifactFileDigest(path)
	if err != nil {
		return err
	}

	if !strings.EqualFold(actual, digest) {
		return fmt.Errorf("hash mismatch: %s", name)
	}

	return nil
}

// verifyArtifactHashes checks present, hash-pinned local artifacts; absent or
// unbuilt artifacts remain unverified. It never follows a linked artifact.
func verifyArtifactHashes(root string, data []byte) error {
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return err
	}

	entries := collectArtifactEntries(doc)
	for _, entry := range entries {
		digest, ok, err := artifactDigest(entry)
		if err != nil {
			return err
		}

		if !ok {
			continue
		}

		name := artifactEntryName(entry)
		if name == "" {
			continue
		}

		if unsafeArtifactPath(name) {
			return fmt.Errorf("unsafe artifact path")
		}

		if err := verifyArtifactFile(root, name, digest); err != nil {
			return err
		}
	}

	return nil
}
