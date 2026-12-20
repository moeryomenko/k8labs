//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

const (
	prepareBuildDirectoryName    = "build"
	prepareFirmwareFileName      = "CLOUDHV.fd"
	prepareExcludedBuildImage    = "fedora-cloud-base.qcow2"
	prepareImageSuffix           = ".qcow2"
	prepareUnitFileName          = "k8labs-hypervisor-agent.container"
	prepareNetworkObservationMax = 1 << 20
	prepareReleaseProxyImageID   = "grpcurl-proxy"
	prepareSSHDirectory          = "ssh"
	prepareSSHPrivateFile        = "id_ed25519"
	prepareSSHPublicFile         = "id_ed25519.pub"
	prepareTLSDirectory          = "tls"
	prepareMaxBuildArtifactSize  = int64(64 << 30)
)

// InstallOptions describes explicit, caller-owned inputs for an offline
// HostAgent install. No environment defaults, host tools, or host service
// observations are consulted. Lock or LockPath is required. Certificates and
// SSH key bytes are optional; when omitted they are generated in memory.
// The caller must retain Fence through installation and any recovery.
type InstallOptions struct {
	Root            string
	CacheRoot       string
	BuildRoot       string
	SocketRoot      string
	LockPath        string
	Lock            []byte
	Network         []byte
	AddressOverride string
	RuntimeDir      string
	// UnitDir publishes the HostAgent Quadlet. VMUnitDir is on the user
	// systemd search path for native VM services.
	UnitDir         string
	VMUnitDir       string
	CloudHypervisor string
	Clock           func() time.Time
	Fence           Fence
	Guard           UnitGuard
	Certificates    Certificates
	SSHPrivate      []byte
	SSHPublic       []byte
}

// InstallReport describes the completed offline installation. Paths are
// explicit owned targets; Manifest is present only after Install succeeds.
type InstallReport struct {
	Address           string
	Image             string
	Cache             string
	ReleaseProxyImage string
	SocketRoot        string
	Staged            Paths
	Manifest          agent.Manifest
	UnitPath          string
	SettingsPath      string
	SSHPublicKeyPath  string
}

// PreparedInstall holds validated in-memory inputs and a fenced filesystem
// backend ready for execution. It performs no filesystem effects until Install
// is called. Close clears private key copies and must not race with Install.
type PreparedInstall struct {
	plan    InstallPlan
	backend *FilesystemBackend
	report  InstallReport
	fence   Fence
}

// Plan returns the read-only install plan rendered during preparation.
func (p *PreparedInstall) Plan() InstallPlan {
	if p == nil {
		return InstallPlan{}
	}

	return p.plan
}

// Report returns the preparation report before installation completes. Its
// Manifest field is populated by Install.
func (p *PreparedInstall) Report() InstallReport {
	if p == nil {
		return InstallReport{}
	}

	return p.report
}

// Close clears private key material held by the fenced backend.
func (p *PreparedInstall) Close() {
	if p != nil && p.backend != nil {
		p.backend.Close()
	}
}

// PrepareInstall validates explicit inputs and composes the existing cache,
// address, artifact, credential, socket-root, and fenced backend pieces without
// running external tools or writing to owned targets. It rejects missing or
// inconsistent inputs before any installation effect can occur.
func PrepareInstall(options InstallOptions) (*PreparedInstall, error) {
	if err := validateInstallOptions(options); err != nil {
		return nil, err
	}

	rawLock, err := resolveInstallLock(options)
	if err != nil {
		return nil, err
	}

	providerImage, releaseProxyImage, err := validateLockedImages(rawLock)
	if err != nil {
		return nil, err
	}

	generation, err := verifiedCacheGeneration(options.CacheRoot, rawLock)
	if err != nil {
		return nil, err
	}

	artifacts, err := ScanBuildArtifacts(options.BuildRoot)
	if err != nil {
		return nil, err
	}

	quadlet, plan, err := prepareQuadletPlan(options, providerImage)
	if err != nil {
		return nil, err
	}

	certificates, sshPrivate, sshPublic, err := prepareCredentials(options, plan.Address)
	if err != nil {
		return nil, err
	}

	backend, err := NewFilesystemBackend(FilesystemInputs{
		Quadlet:           quadlet,
		Lock:              rawLock,
		TLS:               certificates,
		SSHPrivate:        sshPrivate,
		SSHPublic:         sshPublic,
		Artifacts:         artifacts,
		SocketRoot:        options.SocketRoot,
		ReleaseProxyImage: releaseProxyImage,
		Clock:             options.Clock,
	}, fencedInstallGuard{fence: options.Fence, unit: options.Guard})
	if err != nil {
		return nil, err
	}

	report := InstallReport{
		Address:           plan.Address,
		Image:             providerImage,
		Cache:             generation,
		ReleaseProxyImage: releaseProxyImage,
		SocketRoot:        options.SocketRoot,
		Staged:            preparedPaths(options.Root),
		UnitPath:          filepath.Join(options.UnitDir, prepareUnitFileName),
		SettingsPath:      filepath.Join(options.Root, settingsFileName),
		SSHPublicKeyPath:  filepath.Join(options.Root, prepareSSHDirectory, prepareSSHPublicFile),
	}

	return &PreparedInstall{plan: plan, backend: backend, report: report, fence: options.Fence}, nil
}

type fencedInstallGuard struct {
	fence Fence
	unit  UnitGuard
}

func (g fencedInstallGuard) Check(ctx context.Context, plan InstallPlan) error {
	if err := g.fence.Check(ctx); err != nil {
		return err
	}

	return g.unit.Check(ctx, plan)
}

// PrepareAndInstall prepares and runs the fenced offline installation workflow.
func PrepareAndInstall(ctx context.Context, options InstallOptions) (InstallReport, error) {
	prepared, err := PrepareInstall(options)
	if err != nil {
		return InstallReport{}, err
	}

	defer prepared.Close()

	return prepared.Install(ctx)
}

// Install checks the host fence before creating the socket root. The unit
// guard can then verify that directory during the remaining workflow.
func (p *PreparedInstall) Install(ctx context.Context) (InstallReport, error) {
	if p == nil || p.backend == nil {
		return InstallReport{}, errors.New("prepared install required")
	}

	if err := validateInstallContext(ctx); err != nil {
		return InstallReport{}, err
	}

	if err := p.fence.Check(ctx); err != nil {
		return InstallReport{}, fmt.Errorf("socket root precondition: %w", err)
	}

	if err := ctx.Err(); err != nil {
		return InstallReport{}, err
	}

	if err := EnsureSocketRoot(p.report.SocketRoot); err != nil {
		return InstallReport{}, err
	}

	if err := validateInstallContext(ctx); err != nil {
		return InstallReport{}, err
	}

	if err := Install(ctx, p.plan, p.backend); err != nil {
		return InstallReport{}, err
	}

	return p.completedReport(ctx)
}

// VerifyCache validates lock bytes and verifies an existing cache generation
// without writes, leases, or network access. The returned path is
// <cacheRoot>/locks/<digest>. Cache failures use the legacy
// "verified management cache required: ..." prefix.
func VerifyCache(cacheRoot string, rawLock []byte) (cache.Inventory, string, error) {
	if err := validIsolatedPreparePath(cacheRoot); err != nil {
		return cache.Inventory{}, "", fmt.Errorf("verified management cache required: invalid cache root: %w", err)
	}

	if err := lockfile.Validate(rawLock); err != nil {
		return cache.Inventory{}, "", fmt.Errorf("invalid lock: %w", err)
	}

	inventory, err := cache.ReadInventory(rawLock)
	if err != nil {
		return cache.Inventory{}, "", fmt.Errorf("verified management cache required: %w", err)
	}

	if problems := inventory.Verify(cacheRoot); len(problems) != 0 {
		return cache.Inventory{}, "", fmt.Errorf(
			"verified management cache required: %s",
			strings.Join(problems, "; "),
		)
	}

	return inventory, inventory.Directory(cacheRoot), nil
}

// ScanBuildArtifacts scans a build root for staging inputs exactly as the
// legacy installer does: <buildRoot>/build when present, otherwise buildRoot;
// every *.qcow2 except fedora-cloud-base.qcow2, plus CLOUDHV.fd. Sources must be
// non-empty, single-link regular files and not symlinks. Digests are SHA-256.
func ScanBuildArtifacts(buildRoot string) (Input, error) {
	if err := validIsolatedPreparePath(buildRoot); err != nil {
		return Input{}, fmt.Errorf("invalid build root: %w", err)
	}

	directory, err := stagingSourceDirectory(buildRoot)
	if err != nil {
		return Input{}, err
	}

	names, err := buildImageNames(directory)
	if err != nil {
		return Input{}, err
	}

	if len(names) == 0 {
		return Input{}, errors.New("no baked QCOW2 images found under build/")
	}

	images := make([]Image, 0, len(names))

	for _, name := range names {
		source := filepath.Join(directory, name)

		digest, err := hashBuildSource(source, "baked base image")
		if err != nil {
			return Input{}, err
		}

		images = append(images, Image{Name: name, Source: source, SHA256: digest})
	}

	firmwareSource := filepath.Join(directory, prepareFirmwareFileName)

	firmwareDigest, err := hashBuildSource(firmwareSource, "firmware")
	if err != nil {
		return Input{}, err
	}

	return Input{
		Images:         images,
		FirmwareSource: firmwareSource,
		FirmwareSHA256: firmwareDigest,
	}, nil
}

func validateInstallOptions(options InstallOptions) error {
	if options.Clock == nil {
		return errors.New("clock required")
	}

	if options.Guard == nil {
		return errors.New("owned-unit guard required")
	}

	if options.Fence == nil {
		return errors.New("host ownership fence required")
	}

	if err := validateInstallPaths(options); err != nil {
		return err
	}

	if err := validateInstallObservation(options); err != nil {
		return err
	}

	if len(options.Lock) == 0 && options.LockPath == "" {
		return errors.New("lock bytes or lock path required")
	}

	if err := validateOwnedInstallDirectory("agent root", options.Root); err != nil {
		return err
	}

	if err := validateOwnedInstallDirectory("unit directory", options.UnitDir); err != nil {
		return err
	}

	return validateOwnedInstallDirectory("VM unit directory", options.VMUnitDir)
}

func validateInstallPaths(options InstallOptions) error {
	for _, item := range []struct {
		label string
		path  string
	}{
		{"agent root", options.Root},
		{"cache root", options.CacheRoot},
		{"build root", options.BuildRoot},
		{"unit directory", options.UnitDir},
		{"VM unit directory", options.VMUnitDir},
	} {
		if err := validIsolatedPreparePath(item.path); err != nil {
			return fmt.Errorf("invalid %s: %w", item.label, err)
		}
	}

	if options.VMUnitDir == options.UnitDir {
		return errors.New("quadlet and VM unit directories must be distinct")
	}

	if !validSocketRootPath(options.SocketRoot) {
		return errors.New(invalidSocketRootMessage)
	}

	if options.RuntimeDir == "" || options.CloudHypervisor == "" {
		return errors.New("runtime directory and cloud-hypervisor path required")
	}

	return nil
}

func validateInstallObservation(options InstallOptions) error {
	if len(options.Network) == 0 {
		return errors.New("network inspection required")
	}

	if len(options.Network) > prepareNetworkObservationMax {
		return errors.New("network observation too large")
	}

	return nil
}

func validateLockedImages(rawLock []byte) (providerImage, releaseProxyImage string, err error) {
	if err = lockfile.Validate(rawLock); err != nil {
		return "", "", fmt.Errorf("invalid lock: %w", err)
	}

	providerImage, err = lockedProviderImage(rawLock)
	if err != nil {
		return "", "", err
	}

	releaseProxyImage, err = lockedReleaseProxyImage(rawLock)
	if err != nil {
		return "", "", err
	}

	return providerImage, releaseProxyImage, nil
}

func verifiedCacheGeneration(cacheRoot string, rawLock []byte) (string, error) {
	_, generation, err := VerifyCache(cacheRoot, rawLock)
	if err != nil {
		return "", err
	}

	return generation, nil
}

func prepareQuadletPlan(options InstallOptions, providerImage string) (agent.QuadletInputs, InstallPlan, error) {
	quadlet := agent.QuadletInputs{
		Image:           providerImage,
		Root:            options.Root,
		RuntimeDir:      options.RuntimeDir,
		UnitDir:         options.UnitDir,
		VMUnitDir:       options.VMUnitDir,
		CloudHypervisor: options.CloudHypervisor,
		SocketRoot:      options.SocketRoot,
	}

	plan, err := PlanInstall(options.Network, options.AddressOverride, quadlet)
	if err != nil {
		return agent.QuadletInputs{}, InstallPlan{}, err
	}

	return quadlet, plan, nil
}

func prepareCredentials(
	options InstallOptions,
	address string,
) (certificates Certificates, sshPrivate, sshPublic []byte, err error) {
	certificates, err = installCertificates(options.Certificates, address, options.Clock())
	if err != nil {
		return Certificates{}, nil, nil, err
	}

	sshPrivate, sshPublic, err = installSSHKey(options.SSHPrivate, options.SSHPublic)
	if err != nil {
		return Certificates{}, nil, nil, err
	}

	return certificates, sshPrivate, sshPublic, nil
}

func validateOwnedInstallDirectory(label, path string) error {
	if err := checkPrivateParent(path); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}

	return nil
}

func validIsolatedPreparePath(path string) error {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == string(filepath.Separator) {
		return errors.New("path must be absolute, clean, and not the filesystem root")
	}

	return nil
}

func resolveInstallLock(options InstallOptions) ([]byte, error) {
	var raw []byte

	if len(options.Lock) != 0 {
		raw = bytes.Clone(options.Lock)
	}

	if options.LockPath != "" {
		data, err := os.ReadFile(options.LockPath)
		if err != nil {
			return nil, fmt.Errorf("read lock file %s: %w", options.LockPath, err)
		}

		if raw == nil {
			raw = data
		} else if !bytes.Equal(raw, data) {
			return nil, errors.New("lock bytes differ from lock path")
		}
	}

	if len(raw) == 0 {
		return nil, errors.New("lock bytes or lock path required")
	}

	return raw, nil
}

func lockedProviderImage(rawLock []byte) (string, error) {
	ociImage, err := LockedImage(rawLock)
	if err != nil {
		return "", err
	}

	canonical, err := lockfile.Canonical(rawLock)
	if err != nil {
		return "", err
	}

	var lock struct {
		Provider struct {
			Image struct {
				Reference string `json:"reference"`
			} `json:"image"`
		} `json:"cluster_api_hypervisor"`
	}
	if err := json.Unmarshal(canonical, &lock); err != nil {
		return "", err
	}

	if lock.Provider.Image.Reference == "" {
		return "", errors.New("lock provider image reference missing")
	}

	if ociImage != lock.Provider.Image.Reference {
		return "", fmt.Errorf(
			"provider image differs from lock provider reference: %q != %q",
			ociImage,
			lock.Provider.Image.Reference,
		)
	}

	return ociImage, nil
}

func lockedReleaseProxyImage(rawLock []byte) (string, error) {
	canonical, err := lockfile.Canonical(rawLock)
	if err != nil {
		return "", err
	}

	var lock struct {
		Images []struct {
			ID        string `json:"id"`
			Reference string `json:"reference"`
		} `json:"oci_images"`
	}
	if err := json.Unmarshal(canonical, &lock); err != nil {
		return "", err
	}

	image := ""

	for _, entry := range lock.Images {
		if entry.ID != prepareReleaseProxyImageID {
			continue
		}

		if image != "" {
			return "", errors.New("duplicate release proxy image")
		}

		image = entry.Reference
	}

	return image, nil
}

func installCertificates(provided Certificates, address string, now time.Time) (Certificates, error) {
	fields := [][]byte{
		provided.CACert, provided.CAKey, provided.ServerCert,
		provided.ServerKey, provided.ManagerCert, provided.ManagerKey,
	}

	present := 0

	for _, field := range fields {
		if len(field) != 0 {
			present++
		}
	}

	if present == 0 {
		return NewCertificates(address, now)
	}

	if present != len(fields) {
		return Certificates{}, errors.New("pre-generated certificate bundle is incomplete")
	}

	if err := VerifyCertificates(provided, address, now); err != nil {
		return Certificates{}, fmt.Errorf("pre-generated certificates: %w", err)
	}

	return provided, nil
}

func installSSHKey(private, public []byte) (privateKey, publicKey []byte, err error) {
	if len(private) == 0 && len(public) == 0 {
		return NewSSHKey()
	}

	if len(private) == 0 || len(public) == 0 {
		return nil, nil, errors.New("pre-generated SSH key pair is incomplete")
	}

	if err := validateSSHKey(private, public); err != nil {
		return nil, nil, fmt.Errorf("pre-generated SSH key: %w", err)
	}

	return bytes.Clone(private), bytes.Clone(public), nil
}

func stagingSourceDirectory(buildRoot string) (string, error) {
	nested := filepath.Join(buildRoot, prepareBuildDirectoryName)

	info, err := os.Lstat(nested)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return buildRoot, nil
	case err != nil:
		return "", fmt.Errorf("inspect build directory %s: %w", nested, err)
	case info.Mode()&os.ModeSymlink != 0:
		return "", fmt.Errorf("build directory must not be a symlink: %s", nested)
	case info.IsDir():
		return nested, nil
	default:
		return buildRoot, nil
	}
}

func buildImageNames(directory string) ([]string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}

		return nil, fmt.Errorf("read build directory %s: %w", directory, err)
	}

	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, prepareImageSuffix) || name == prepareExcludedBuildImage {
			continue
		}

		names = append(names, name)
	}

	sort.Strings(names)

	return names, nil
}

func hashBuildSource(source, description string) (string, error) {
	before, err := validateBuildSource(source, description)
	if err != nil {
		return "", err
	}

	fd, err := unix.Open(source, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return "", fmt.Errorf("open %s %s: %w", description, source, err)
	}

	file := os.NewFile(uintptr(fd), source)
	digest, hashErr := hashOpenBuildSource(file, description, source, before)
	closeErr := file.Close()

	if hashErr != nil {
		return "", hashErr
	}

	if closeErr != nil {
		return "", fmt.Errorf("close %s %s: %w", description, source, closeErr)
	}

	return digest, nil
}

func validateBuildSource(source, description string) (os.FileInfo, error) {
	before, err := os.Lstat(source)
	if err != nil || before.Mode()&os.ModeSymlink != 0 || !before.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file: %s", description, source)
	}

	if before.Size() <= 0 {
		return nil, fmt.Errorf("%s is empty: %s", description, source)
	}

	if before.Size() > prepareMaxBuildArtifactSize {
		return nil, fmt.Errorf("%s exceeds size limit: %s", description, source)
	}

	stat, ok := before.Sys().(*syscall.Stat_t)
	if !ok || stat.Nlink != 1 {
		return nil, fmt.Errorf("%s must be a single-link regular file: %s", description, source)
	}

	return before, nil
}

func hashOpenBuildSource(file *os.File, description, source string, before os.FileInfo) (string, error) {
	info, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("stat %s %s: %w", description, source, err)
	}

	if !info.Mode().IsRegular() || info.Size() != before.Size() || !info.ModTime().Equal(before.ModTime()) {
		return "", fmt.Errorf("%s changed while opening: %s", description, source)
	}

	hash := sha256.New()
	if _, err := io.Copy(hash, file); err != nil {
		return "", fmt.Errorf("hash %s %s: %w", description, source, err)
	}

	after, err := file.Stat()
	if err != nil {
		return "", fmt.Errorf("stat %s %s: %w", description, source, err)
	}

	if after.Size() != info.Size() || !after.ModTime().Equal(info.ModTime()) {
		return "", fmt.Errorf("%s changed while read: %s", description, source)
	}

	return hex.EncodeToString(hash.Sum(nil)), nil
}

func preparedPaths(root string) Paths {
	state := filepath.Join(root, "state")

	return Paths{
		State:    state,
		Images:   filepath.Join(state, "images"),
		Firmware: filepath.Join(state, "firmware"),
		VMs:      filepath.Join(state, "vms"),
		Manifest: filepath.Join(state, "manifest.json"),
	}
}

func validateInstallContext(ctx context.Context) error {
	if ctx == nil {
		return errors.New("context required")
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	deadline, ok := ctx.Deadline()
	if !ok || !deadline.After(time.Now()) {
		return errors.New("operation requires a future deadline")
	}

	return nil
}

func (p *PreparedInstall) completedReport(ctx context.Context) (InstallReport, error) {
	if err := agent.VerifyStaged(ctx, p.report.Staged.State); err != nil {
		return InstallReport{}, fmt.Errorf("verify staged state: %w", err)
	}

	file, err := os.Open(p.report.Staged.Manifest)
	if err != nil {
		return InstallReport{}, fmt.Errorf("open staged manifest: %w", err)
	}

	manifest, readErr := agent.ReadManifest(file)
	closeErr := file.Close()

	if readErr != nil {
		return InstallReport{}, fmt.Errorf("read staged manifest: %w", readErr)
	}

	if closeErr != nil {
		return InstallReport{}, fmt.Errorf("close staged manifest: %w", closeErr)
	}

	report := p.report
	report.Manifest = manifest
	p.report = report

	return report, nil
}
