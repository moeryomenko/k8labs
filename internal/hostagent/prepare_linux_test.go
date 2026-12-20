//go:build linux

package hostagent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/lockfile"
	"github.com/moeryomenko/k8labs/internal/qcow"
)

const (
	prepNetworkJSON       = `[{"subnets":[{"subnet":"192.0.2.0/24","gateway":"192.0.2.1"}]}]`
	prepCustomQcow        = "k8labs-custom-kernel.qcow2"
	prepProviderCache     = "oci/cluster-api-hypervisor"
	prepProxyCache        = "oci/grpcurl-proxy"
	prepArtifactPath      = "manifests/fixture.yaml"
	prepArtifactID        = "fixture-artifact"
	prepProviderRepo      = "example.invalid/cluster-api-hypervisor"
	prepProxyRepo         = "example.invalid/grpcurl-proxy"
	prepFixturePayload    = "fixture-artifact-bytes"
	prepRuntimeDirName    = "runtime"
	prepUnitDirName       = "units"
	prepSocketRootRelPath = "sockets/ch-capi"
	prepCacheErrPrefix    = "verified management cache required: "
	prepCloudHypervisor   = "/usr/bin/cloud-hypervisor"
	prepLockFileName      = "versions.lock.yaml"
	prepNoImagesError     = "no baked QCOW2 images found under build/"
)

const prepLockTemplate = `schema_version: 2
platform: linux/amd64
fedora:
  release: "44"
  kernel: "7.3.0-65.fc46"
kubernetes:
  version: v1.37.0
  cri_o: v1.37.0
  crun: 1.29.1
  cni_plugins: v1.9.1
cilium:
  version: v1.20.2
  gateway_api: v1.6.2
cluster_api:
  version: v1.14.2
cert_manager:
  version: v1.21.2
  manifest:
    url: https://example.invalid/cert-manager.yaml
    sha256: %[1]s
cluster_api_hypervisor:
  version: v0.3.17
  commit: 9633fede2b0f6c5cec40a93f935e9ae823768a99
  source:
    url: https://example.invalid/provider.tar.gz
    sha256: %[1]s
  image:
    reference: %[2]q
    platform: linux/amd64
oci_images:
  - id: cluster-api-hypervisor
    cache_path: oci/cluster-api-hypervisor
    reference: %[2]q
    platform: linux/amd64
  - id: grpcurl-proxy
    cache_path: oci/grpcurl-proxy
    reference: %[3]q
    platform: linux/amd64
artifacts:
  - id: fixture-artifact
    cache_path: manifests/fixture.yaml
    sha256: %[1]s
    url: https://example.invalid/fixture.yaml
guest_upgrade_artifacts:
  - id: kubelet-v1.37.0
    component: kubelet
    version: v1.37.0
    cache_path: guest/kubelet
    sha256: %[1]s
    url: https://example.invalid/kubelet
  - id: control-plane-v1.37.0
    component: kubernetes-control-plane
    version: v1.37.0
    cache_path: guest/control-plane
    sha256: %[1]s
    url: https://example.invalid/control-plane
  - id: cri-o-v1.37.0
    component: cri-o
    version: v1.37.0
    cache_path: guest/cri-o
    sha256: %[1]s
    url: https://example.invalid/cri-o
kubernetes_upgrade_matrix:
  - kubernetes: v1.37.0
    cri_o: v1.37.0
    kubelet_artifact: kubelet-v1.37.0
    control_plane_artifact: control-plane-v1.37.0
    cri_o_artifact: cri-o-v1.37.0
kind:
  version: v0.33.0
  node_image: "kindest/node:v1.37.0@sha256:%[1]s"
packer:
  version: v1.15.0
cloud_hypervisor:
  version: v51.0
`

type prepGuard struct {
	calls  int
	failAt int
}

func (g *prepGuard) Check(ctx context.Context, plan InstallPlan) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	g.calls++

	if plan.Address == "" || plan.Unit == "" {
		return errors.New("unexpected install plan")
	}

	if g.failAt > 0 && g.calls == g.failAt {
		return errors.New("fence lost")
	}

	return nil
}

type prepFixture struct {
	base          string
	root          string
	unitDir       string
	vmUnitDir     string
	cacheRoot     string
	generation    string
	lock          []byte
	lockPath      string
	providerImage string
	proxyImage    string
	buildRoot     string
	runtimeDir    string
	socketRoot    string
	network       []byte
	now           time.Time
	guard         *prepGuard
}

func newPrepFixture(t *testing.T) *prepFixture {
	t.Helper()

	base := t.TempDir()
	fixture := &prepFixture{
		base:       base,
		root:       filepath.Join(base, "agent"),
		unitDir:    filepath.Join(base, prepUnitDirName),
		vmUnitDir:  filepath.Join(base, "vm-units"),
		cacheRoot:  filepath.Join(base, "cache"),
		buildRoot:  filepath.Join(base, "build-root"),
		runtimeDir: filepath.Join(base, prepRuntimeDirName),
		socketRoot: filepath.Join(base, filepath.FromSlash(prepSocketRootRelPath)),
		network:    []byte(prepNetworkJSON),
		now:        time.Now(),
		guard:      &prepGuard{},
	}

	for _, directory := range []string{fixture.root, fixture.unitDir, fixture.vmUnitDir} {
		prepMkdir(t, directory)
	}

	prepBuildTree(t, fixture.buildRoot, true)
	fixture.lock, fixture.generation, fixture.providerImage, fixture.proxyImage = prepPopulateCache(
		t,
		fixture.base,
		fixture.cacheRoot,
	)
	fixture.lockPath = filepath.Join(fixture.base, prepLockFileName)
	prepWriteFile(t, fixture.lockPath, fixture.lock)

	return fixture
}

func (f *prepFixture) options() InstallOptions {
	return InstallOptions{
		Root:            f.root,
		CacheRoot:       f.cacheRoot,
		BuildRoot:       f.buildRoot,
		SocketRoot:      f.socketRoot,
		Lock:            f.lock,
		Network:         f.network,
		RuntimeDir:      f.runtimeDir,
		UnitDir:         f.unitDir,
		VMUnitDir:       f.vmUnitDir,
		CloudHypervisor: prepCloudHypervisor,
		Clock:           func() time.Time { return f.now },
		Fence:           &fakeFence{},
		Guard:           f.guard,
	}
}

func prepMkdir(t *testing.T, path string) {
	t.Helper()

	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
}

func prepWriteFile(t *testing.T, path string, data []byte) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func prepSHA256(data []byte) string {
	sum := sha256.Sum256(data)

	return hex.EncodeToString(sum[:])
}

func prepWriteQCOW(t *testing.T, path string, payload []byte) {
	t.Helper()

	raw := append([]byte(nil), payload...)
	if len(raw) == 0 {
		raw = []byte{0}
	}

	if remainder := len(raw) % 512; remainder != 0 {
		raw = append(raw, make([]byte, 512-remainder)...)
	}

	var buffer bytes.Buffer
	if err := qcow.Encode(context.Background(), bytes.NewReader(raw), int64(len(raw)), &buffer); err != nil {
		t.Fatal(err)
	}

	prepWriteFile(t, path, buffer.Bytes())
}

func prepBuildTree(t *testing.T, buildRoot string, nested bool) {
	t.Helper()

	directory := buildRoot
	if nested {
		directory = filepath.Join(buildRoot, prepareBuildDirectoryName)
	}

	prepMkdir(t, directory)
	prepWriteQCOW(t, filepath.Join(directory, k8labsBaseQcow2File), []byte("base-image-bytes"))
	prepWriteQCOW(t, filepath.Join(directory, prepCustomQcow), []byte("custom-image-bytes"))
	prepWriteFile(t, filepath.Join(directory, prepareExcludedBuildImage), []byte("excluded"))
	prepWriteFile(t, filepath.Join(directory, "notes.txt"), []byte("ignored"))
	prepWriteFile(t, filepath.Join(directory, prepareFirmwareFileName), []byte("firmware-bytes"))
}

func prepBuildLayout(t *testing.T, mirror, cachePath, marker string) string {
	t.Helper()

	layout := filepath.Join(mirror, filepath.FromSlash(cachePath))
	layerDigest := prepWriteBlob(t, layout, []byte("layer-"+marker))
	configDigest := prepWriteBlob(t, layout, []byte(`{"os":"linux","architecture":"amd64"}`))
	manifest := fmt.Sprintf(`{"config":{"digest":%q},"layers":[{"digest":%q}]}`, configDigest, layerDigest)
	manifestDigest := prepWriteBlob(t, layout, []byte(manifest))
	index := fmt.Sprintf(`{"manifests":[{"digest":%q}]}`, manifestDigest)

	prepWriteFile(t, filepath.Join(layout, "index.json"), []byte(index))
	prepWriteFile(t, filepath.Join(layout, "oci-layout"), []byte(`{"imageLayoutVersion":"1.0.0"}`))

	return strings.TrimPrefix(manifestDigest, "sha256:")
}

func prepWriteBlob(t *testing.T, layout string, data []byte) string {
	t.Helper()

	digest := prepSHA256(data)
	prepWriteFile(t, filepath.Join(layout, "blobs", "sha256", digest), data)

	return "sha256:" + digest
}

func prepPopulateCache(
	t *testing.T,
	base, cacheRoot string,
) (lock []byte, generation, providerImage, proxyImage string) {
	t.Helper()

	mirror := filepath.Join(base, "mirror")
	prepMkdir(t, mirror)

	providerDigest := prepBuildLayout(t, mirror, prepProviderCache, "provider")
	proxyDigest := prepBuildLayout(t, mirror, prepProxyCache, "proxy")
	prepWriteFile(t, filepath.Join(mirror, filepath.FromSlash(prepArtifactPath)), []byte(prepFixturePayload))

	artifactDigest := prepSHA256([]byte(prepFixturePayload))
	providerImage = prepProviderRepo + "@sha256:" + providerDigest
	proxyImage = prepProxyRepo + "@sha256:" + proxyDigest
	lock = []byte(fmt.Sprintf(prepLockTemplate, artifactDigest, providerImage, proxyImage))

	if err := lockfile.Validate(lock); err != nil {
		t.Fatalf("fixture lock invalid: %v", err)
	}

	gen, err := cache.PopulateFromDir(cacheRoot, mirror, lock)
	if err != nil {
		t.Fatalf("populate fixture cache: %v", err)
	}

	generation = gen

	if err := os.Remove(filepath.Join(cacheRoot, ".populate.lock")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	return lock, generation, providerImage, proxyImage
}

func prepRequireEmptyDir(t *testing.T, directory string) {
	t.Helper()

	entries, err := os.ReadDir(directory)
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 0 {
		t.Fatalf("%s is not empty: %v", directory, entries)
	}
}

func prepRequireMissing(t *testing.T, path string) {
	t.Helper()

	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s exists or stat error: %v", path, err)
	}
}

func prepAssertNoEffects(t *testing.T, fixture *prepFixture) {
	t.Helper()

	prepRequireEmptyDir(t, fixture.root)
	prepRequireEmptyDir(t, fixture.unitDir)
	prepRequireMissing(t, fixture.socketRoot)
}

type prepTreeEntry struct {
	Mode    os.FileMode
	Hash    string
	ModTime int64
}

func prepTreeState(t *testing.T, root string) map[string]prepTreeEntry {
	t.Helper()

	state := map[string]prepTreeEntry{}

	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if errors.Is(walkErr, os.ErrNotExist) && path == root {
				return nil
			}

			return walkErr
		}

		info, err := entry.Info()
		if err != nil {
			return err
		}

		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}

		record := prepTreeEntry{Mode: info.Mode()}
		if info.Mode().IsRegular() {
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}

			record.Hash = prepSHA256(data)
			record.ModTime = info.ModTime().UnixNano()
		}

		state[rel] = record

		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}

	return state
}

func prepAssertTreeUnchanged(t *testing.T, root string, before map[string]prepTreeEntry) {
	t.Helper()

	after := prepTreeState(t, root)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("%s changed:\nbefore=%#v\nafter=%#v", root, before, after)
	}
}

func prepRequireMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	if !info.Mode().IsRegular() || info.Mode().Perm() != mode {
		t.Fatalf("%s mode = %v, want regular %o", path, info.Mode(), mode)
	}
}

func prepRequireDirMode(t *testing.T, path string, mode os.FileMode) {
	t.Helper()

	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}

	if !info.IsDir() || info.Mode().Perm() != mode {
		t.Fatalf("%s mode = %v, want dir %o", path, info.Mode(), mode)
	}
}

func prepReadCertificates(t *testing.T, directory string) Certificates {
	t.Helper()

	read := func(name string) []byte {
		data, err := os.ReadFile(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}

		return data
	}

	return Certificates{
		CACert:      read("ca.crt"),
		CAKey:       read("ca.key"),
		ServerCert:  read("server.crt"),
		ServerKey:   read("server.key"),
		ManagerCert: read("manager.crt"),
		ManagerKey:  read("manager.key"),
	}
}

func prepInstallFakeTools(t *testing.T, fixture *prepFixture) (markers, fakeHome string) {
	t.Helper()

	memoryRoot := filepath.Join(fixture.base, "fake-home")
	toolDir := filepath.Join(fixture.base, "tools")
	markers = filepath.Join(fixture.base, "markers")

	for _, directory := range []string{memoryRoot, toolDir, markers} {
		prepMkdir(t, directory)
	}

	for _, tool := range []string{"podman", "openssl", "ssh-keygen", "systemctl", "cloud-hypervisor"} {
		script := fmt.Sprintf("#!/bin/sh\n: > %q\n", filepath.Join(markers, tool))
		if err := os.WriteFile(filepath.Join(toolDir, tool), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("PATH", toolDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", memoryRoot)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(memoryRoot, "config"))
	t.Setenv("XDG_RUNTIME_DIR", filepath.Join(memoryRoot, "run"))

	return markers, memoryRoot
}

func TestPrepareAndInstallOfflineComposition(t *testing.T) {
	fixture := newPrepFixture(t)
	markers, fakeHome := prepInstallFakeTools(t, fixture)
	cacheBefore := prepTreeState(t, fixture.cacheRoot)

	prepared, err := PrepareInstall(fixture.options())
	if err != nil {
		t.Fatal(err)
	}

	defer prepared.Close()

	if prepared.Plan().Address != exampleHostIP ||
		!strings.Contains(prepared.Plan().Unit, "IP="+exampleHostIP+"\n") ||
		!strings.Contains(prepared.Plan().Unit, "Image="+fixture.providerImage+"\n") {
		t.Fatalf("unexpected plan: %+v", prepared.Plan())
	}

	prepAssertNoEffects(t, fixture)
	prepAssertTreeUnchanged(t, fixture.cacheRoot, cacheBefore)
	prepRequireMissing(t, filepath.Join(fixture.cacheRoot, ".populate.lock"))

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	report, err := prepared.Install(ctx)
	if err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(markers)
	if err != nil || len(entries) != 0 {
		t.Fatalf("external tools ran: entries=%v err=%v", entries, err)
	}

	entries, err = os.ReadDir(fakeHome)
	if err != nil || len(entries) != 0 {
		t.Fatalf("environment host paths changed: entries=%v err=%v", entries, err)
	}

	prepAssertReport(t, fixture, prepared.Plan(), report)
	prepAssertInstalledTree(t, fixture, ctx, report)
}

func prepAssertReport(
	t *testing.T,
	fixture *prepFixture,
	plan InstallPlan,
	report InstallReport,
) {
	t.Helper()

	wantUnitPath := filepath.Join(fixture.unitDir, prepareUnitFileName)
	wantSettingsPath := filepath.Join(fixture.root, settingsFileName)
	wantSSHKeyPath := filepath.Join(fixture.root, prepareSSHDirectory, prepareSSHPublicFile)

	if report.Address != exampleHostIP || report.Image != fixture.providerImage ||
		report.ReleaseProxyImage != fixture.proxyImage || report.Cache != fixture.generation ||
		report.SocketRoot != fixture.socketRoot {
		t.Fatalf("unexpected report: %+v", report)
	}

	if report.UnitPath != wantUnitPath || report.SettingsPath != wantSettingsPath ||
		report.SSHPublicKeyPath != wantSSHKeyPath || report.Staged != preparedPaths(fixture.root) {
		t.Fatalf("unexpected report paths: %+v", report)
	}

	if report.Manifest.Firmware.SHA256 != prepSHA256([]byte("firmware-bytes")) || len(report.Manifest.Images) != 2 {
		t.Fatalf("unexpected staged manifest: %+v", report.Manifest)
	}

	unit, err := os.ReadFile(wantUnitPath)
	if err != nil || string(unit) != plan.Unit {
		t.Fatalf("unit file differs: err=%v", err)
	}

	for _, expected := range []string{
		"Pull=never\n",
		"Image=" + fixture.providerImage + "\n",
		"IP=" + exampleHostIP + "\n",
		filepath.Join(fixture.runtimeDir, "bus"),
		"--unit-dir=" + fixture.vmUnitDir,
		"Volume=" + fixture.vmUnitDir + ":" + fixture.vmUnitDir + ":rw\n",
		"--cloud-hypervisor=" + prepCloudHypervisor,
		"Volume=" + fixture.socketRoot + ":" + DefaultSocketRoot + ":rw\n",
	} {
		if !strings.Contains(string(unit), expected) {
			t.Fatalf("unit missing %q:\n%s", expected, unit)
		}
	}
}

func prepAssertInstalledTree(
	t *testing.T,
	fixture *prepFixture,
	ctx context.Context,
	report InstallReport,
) {
	t.Helper()

	prepRequireMode(t, report.UnitPath, 0o600)
	prepRequireMode(t, report.SettingsPath, 0o600)

	rawSettings, err := os.ReadFile(report.SettingsPath)
	if err != nil {
		t.Fatal(err)
	}

	wantSettings := AgentSettings{
		AgentAddress:      exampleHostIP,
		ServerName:        agent.HostAgentServerName,
		ManagerIdentity:   agent.ManagerIdentity,
		Unit:              report.UnitPath,
		TLSDir:            filepath.Join(fixture.root, prepareTLSDirectory),
		SSHPublicKey:      report.SSHPublicKeyPath,
		ReleaseProxyImage: fixture.proxyImage,
		SocketRoot:        fixture.socketRoot,
	}

	parsed, err := ParseAgentSettings(rawSettings)
	if err != nil || parsed != wantSettings {
		t.Fatalf("settings = %#v, err = %v", parsed, err)
	}

	if string(rawSettings) != wantSettings.Render() {
		t.Fatalf("settings bytes = %q, want %q", rawSettings, wantSettings.Render())
	}

	for _, key := range []string{
		`"socket_root":`,
		`"release_proxy_image":`,
		`"agent_address":`,
		`"unit":`,
		`"tls_dir":`,
		`"ssh_public_key":`,
	} {
		if !strings.Contains(string(rawSettings), key) {
			t.Fatalf("settings missing key %s: %s", key, rawSettings)
		}
	}

	prepAssertCredentials(t, fixture, report)
	prepAssertStaged(t, fixture, ctx, report)
	prepRequireDirMode(t, fixture.socketRoot, 0o750)

	if err := CheckSocketRoot(fixture.socketRoot); err != nil {
		t.Fatalf("socket root check: %v", err)
	}
}

func prepAssertCredentials(t *testing.T, fixture *prepFixture, report InstallReport) {
	t.Helper()

	tlsDir := filepath.Join(fixture.root, prepareTLSDirectory)
	prepRequireDirMode(t, tlsDir, 0o700)

	for _, name := range []string{"ca.crt", "ca.key", "server.crt", "server.key", "manager.crt", "manager.key"} {
		prepRequireMode(t, filepath.Join(tlsDir, name), 0o600)
	}

	certificates := prepReadCertificates(t, tlsDir)
	if err := VerifyCertificates(certificates, exampleHostIP, fixture.now); err != nil {
		t.Fatalf("persisted certificates: %v", err)
	}

	sshDir := filepath.Join(fixture.root, prepareSSHDirectory)
	prepRequireDirMode(t, sshDir, 0o700)

	privatePath := filepath.Join(sshDir, prepareSSHPrivateFile)
	prepRequireMode(t, privatePath, 0o600)
	prepRequireMode(t, report.SSHPublicKeyPath, 0o600)

	privateKey, err := os.ReadFile(privatePath)
	if err != nil {
		t.Fatal(err)
	}

	publicKey, err := os.ReadFile(report.SSHPublicKeyPath)
	if err != nil {
		t.Fatal(err)
	}

	if err := validateSSHKey(privateKey, publicKey); err != nil {
		t.Fatalf("persisted SSH key: %v", err)
	}

	if !bytes.HasPrefix(publicKey, []byte("ssh-ed25519 ")) {
		t.Fatalf("unexpected public key: %s", publicKey)
	}
}

func prepAssertStaged(t *testing.T, fixture *prepFixture, ctx context.Context, report InstallReport) {
	t.Helper()

	prepRequireDirMode(t, report.Staged.State, 0o700)
	prepRequireDirMode(t, report.Staged.Images, 0o700)
	prepRequireDirMode(t, report.Staged.Firmware, 0o700)
	prepRequireDirMode(t, report.Staged.VMs, 0o700)
	prepRequireMode(t, report.Staged.Manifest, 0o600)
	prepRequireMode(t, filepath.Join(report.Staged.Images, k8labsBaseQcow2File), 0o600)
	prepRequireMode(t, filepath.Join(report.Staged.Images, prepCustomQcow), 0o600)
	prepRequireMode(t, filepath.Join(report.Staged.Firmware, prepareFirmwareFileName), 0o600)

	if err := agent.VerifyStaged(ctx, report.Staged.State); err != nil {
		t.Fatalf("VerifyStaged: %v", err)
	}

	for _, name := range []string{k8labsBaseQcow2File, prepCustomQcow} {
		if _, ok := report.Manifest.Images["/host-state/images/"+name]; !ok {
			t.Fatalf("manifest missing image %s: %+v", name, report.Manifest)
		}
	}

	if _, ok := report.Manifest.Images["/host-state/images/"+prepareExcludedBuildImage]; ok {
		t.Fatal("excluded image staged")
	}

	if _, err := os.Stat(filepath.Join(report.Staged.Images, prepareExcludedBuildImage)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("excluded image present in state")
	}

	if _, err := os.Stat(filepath.Join(report.Staged.Images, "notes.txt")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("non-qcow2 file staged")
	}

	if report.Manifest.Firmware.Path != filepath.Join(fixture.root, "state", "firmware", prepareFirmwareFileName) {
		t.Fatalf("firmware path = %q", report.Manifest.Firmware.Path)
	}
}

func TestPrepareInstallUsesLockPathAndPreGeneratedCredentials(t *testing.T) {
	fixture := newPrepFixture(t)

	const overrideAddress = "192.0.2.77"

	certificates, err := NewCertificates(overrideAddress, fixture.now)
	if err != nil {
		t.Fatal(err)
	}

	privateKey, publicKey, err := NewSSHKey()
	if err != nil {
		t.Fatal(err)
	}

	options := fixture.options()
	options.Lock = nil
	options.LockPath = fixture.lockPath
	options.AddressOverride = overrideAddress
	options.Certificates = certificates
	options.SSHPrivate = privateKey
	options.SSHPublic = publicKey

	prepared, err := PrepareInstall(options)
	if err != nil {
		t.Fatal(err)
	}

	defer prepared.Close()

	if prepared.Plan().Address != overrideAddress {
		t.Fatalf("address = %q, want %q", prepared.Plan().Address, overrideAddress)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	report, err := prepared.Install(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if report.Address != overrideAddress || report.Cache != fixture.generation {
		t.Fatalf("unexpected report: %+v", report)
	}

	tlsDir := filepath.Join(fixture.root, prepareTLSDirectory)
	persisted := prepReadCertificates(t, tlsDir)

	if !bytes.Equal(persisted.CACert, certificates.CACert) ||
		!bytes.Equal(persisted.CAKey, certificates.CAKey) ||
		!bytes.Equal(persisted.ServerCert, certificates.ServerCert) ||
		!bytes.Equal(persisted.ServerKey, certificates.ServerKey) ||
		!bytes.Equal(persisted.ManagerCert, certificates.ManagerCert) ||
		!bytes.Equal(persisted.ManagerKey, certificates.ManagerKey) {
		t.Fatal("pre-generated certificates were not published")
	}

	persistedPrivate, err := os.ReadFile(filepath.Join(fixture.root, prepareSSHDirectory, prepareSSHPrivateFile))
	if err != nil {
		t.Fatal(err)
	}

	persistedPublic, err := os.ReadFile(report.SSHPublicKeyPath)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(persistedPrivate, privateKey) || !bytes.Equal(persistedPublic, publicKey) {
		t.Fatal("pre-generated SSH key was not published")
	}

	settings, err := ReadAgentSettings(fixture.root)
	if err != nil {
		t.Fatal(err)
	}

	if settings.AgentAddress != overrideAddress || !strings.Contains(prepared.Plan().Unit, "IP="+overrideAddress+"\n") {
		t.Fatalf("override settings = %+v", settings)
	}
}

func TestPrepareInstallRejectsMissingAndInvalidInputs(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*testing.T, *prepFixture, *InstallOptions)
		want   string
	}{
		{
			"zero options",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { *options = InstallOptions{} },
			"clock required",
		},
		{
			"missing clock",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.Clock = nil },
			"clock required",
		},
		{
			"missing guard",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.Guard = nil },
			"owned-unit guard required",
		},
		{
			"missing lock",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) {
				options.Lock = nil
				options.LockPath = ""
			},
			"lock bytes or lock path required",
		},
		{
			"invalid lock",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) {
				options.Lock = []byte("not: [valid")
				options.LockPath = ""
			},
			"invalid lock",
		},
		{
			"missing lock path",
			func(t *testing.T, fixture *prepFixture, options *InstallOptions) {
				options.Lock = nil
				options.LockPath = filepath.Join(fixture.base, "missing.lock")
			},
			"read lock file",
		},
		{
			"conflicting lock path",
			func(t *testing.T, fixture *prepFixture, options *InstallOptions) {
				other := filepath.Join(fixture.base, "other.lock")
				prepWriteFile(t, other, []byte("different bytes"))
				options.LockPath = other
			},
			"lock bytes differ from lock path",
		},
		{
			"relative cache root",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.CacheRoot = "relative/cache" },
			"invalid cache root",
		},
		{
			"missing root",
			func(t *testing.T, fixture *prepFixture, options *InstallOptions) {
				options.Root = filepath.Join(fixture.base, "missing-root")
			},
			"agent root",
		},
		{
			"empty root",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.Root = "" },
			"invalid agent root",
		},
		{
			"missing unit directory",
			func(t *testing.T, fixture *prepFixture, options *InstallOptions) {
				options.UnitDir = filepath.Join(fixture.base, "missing-units")
			},
			"unit directory",
		},
		{
			"shared VM and Quadlet directory",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) {
				options.VMUnitDir = options.UnitDir
			},
			"quadlet and VM unit directories must be distinct",
		},
		{
			"empty socket root",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.SocketRoot = "" },
			"invalid socket root",
		},
		{
			"empty network observation",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.Network = nil },
			"network inspection required",
		},
		{
			"invalid network observation",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.Network = []byte("not-json") },
			"invalid Kind network inspection",
		},
		{
			"invalid address override",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) {
				options.AddressOverride = "192.0.2.255"
			},
			"non-gateway",
		},
		{
			"missing runtime directory",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.RuntimeDir = "" },
			"runtime directory",
		},
		{
			"missing cloud hypervisor",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.CloudHypervisor = "" },
			"runtime directory",
		},
		{
			"invalid runtime path",
			func(_ *testing.T, _ *prepFixture, options *InstallOptions) { options.RuntimeDir = "relative/run" },
			"invalid quadlet path",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newPrepFixture(t)
			options := fixture.options()
			test.mutate(t, fixture, &options)

			prepared, err := PrepareInstall(options)
			if prepared != nil {
				prepared.Close()
			}

			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("error = %v, want %q", err, test.want)
			}

			prepAssertNoEffects(t, fixture)
		})
	}
}

func prepCheckCacheFailure(
	t *testing.T,
	fixture *prepFixture,
	options InstallOptions,
	want string,
) {
	t.Helper()

	before := prepTreeState(t, fixture.cacheRoot)

	prepared, err := PrepareInstall(options)
	if prepared != nil {
		prepared.Close()
	}

	if err == nil || !strings.Contains(err.Error(), prepCacheErrPrefix) || !strings.Contains(err.Error(), want) {
		t.Fatalf("error = %v, want prefix %q and %q", err, prepCacheErrPrefix, want)
	}

	prepAssertTreeUnchanged(t, fixture.cacheRoot, before)
	prepRequireMissing(t, filepath.Join(fixture.cacheRoot, ".populate.lock"))
	prepAssertNoEffects(t, fixture)
}

func TestPrepareInstallVerifiesCacheReadOnly(t *testing.T) {
	t.Run("missing cache root", func(t *testing.T) {
		fixture := newPrepFixture(t)
		options := fixture.options()
		options.CacheRoot = filepath.Join(fixture.base, "missing-cache")

		prepCheckCacheFailure(t, fixture, options, "cache directory is missing")
		prepRequireMissing(t, options.CacheRoot)
	})

	t.Run("missing generation", func(t *testing.T) {
		fixture := newPrepFixture(t)
		if err := os.RemoveAll(fixture.generation); err != nil {
			t.Fatal(err)
		}

		prepCheckCacheFailure(t, fixture, fixture.options(), "cache directory is missing")
		prepRequireMissing(t, fixture.generation)
	})

	t.Run("corrupt artifact", func(t *testing.T) {
		fixture := newPrepFixture(t)
		target := filepath.Join(fixture.generation, filepath.FromSlash(prepArtifactPath))
		prepWriteFile(t, target, []byte("tampered"))

		prepCheckCacheFailure(t, fixture, fixture.options(), "checksum mismatch: fixture-artifact")
	})

	t.Run("missing metadata", func(t *testing.T) {
		fixture := newPrepFixture(t)
		if err := os.Remove(filepath.Join(fixture.generation, "complete.json")); err != nil {
			t.Fatal(err)
		}

		prepCheckCacheFailure(t, fixture, fixture.options(), "missing cache metadata: complete.json")
	})

	t.Run("modified lock metadata", func(t *testing.T) {
		fixture := newPrepFixture(t)
		lockPath := filepath.Join(fixture.generation, "lock.json")

		raw, err := os.ReadFile(lockPath)
		if err != nil {
			t.Fatal(err)
		}

		prepWriteFile(t, lockPath, append(raw, '\n'))

		prepCheckCacheFailure(t, fixture, fixture.options(), "lock digest mismatch")
	})

	t.Run("valid lock without matching generation", func(t *testing.T) {
		fixture := newPrepFixture(t)

		otherLock := []byte(strings.Replace(string(fixture.lock), prepArtifactID, prepArtifactID+"-other", 1))
		if err := lockfile.Validate(otherLock); err != nil {
			t.Fatalf("mutated lock invalid: %v", err)
		}

		options := fixture.options()
		options.Lock = otherLock
		prepCheckCacheFailure(t, fixture, options, "cache directory is missing")
	})
}

func TestPrepareInstallRejectsProviderImageMismatch(t *testing.T) {
	fixture := newPrepFixture(t)
	otherImage := "example.invalid/other@sha256:" + strings.Repeat("a", 64)
	mismatched := []byte(strings.Replace(string(fixture.lock), fixture.providerImage, otherImage, 1))

	if err := lockfile.Validate(mismatched); err != nil {
		t.Fatalf("mismatched fixture lock invalid: %v", err)
	}

	options := fixture.options()
	options.Lock = mismatched

	prepared, err := PrepareInstall(options)
	if prepared != nil {
		prepared.Close()
	}

	if err == nil || !strings.Contains(err.Error(), "provider image differs from lock provider reference") {
		t.Fatalf("error = %v", err)
	}

	prepAssertNoEffects(t, fixture)
}

func TestScanBuildArtifacts(t *testing.T) {
	t.Run("nested build directory", func(t *testing.T) {
		fixture := newPrepFixture(t)

		input, err := ScanBuildArtifacts(fixture.buildRoot)
		if err != nil {
			t.Fatal(err)
		}

		prepAssertScannedBuildInputs(t, filepath.Join(fixture.buildRoot, prepareBuildDirectoryName), input)
	})

	t.Run("direct build directory", func(t *testing.T) {
		directory := t.TempDir()
		prepWriteQCOW(t, filepath.Join(directory, k8labsBaseQcow2File), []byte("base-image-bytes"))
		prepWriteFile(t, filepath.Join(directory, prepareFirmwareFileName), []byte("firmware-bytes"))

		input, err := ScanBuildArtifacts(directory)
		if err != nil {
			t.Fatal(err)
		}

		if len(input.Images) != 1 || input.Images[0].Name != k8labsBaseQcow2File ||
			input.FirmwareSource != filepath.Join(directory, prepareFirmwareFileName) ||
			input.FirmwareSHA256 != prepSHA256([]byte("firmware-bytes")) {
			t.Fatalf("unexpected scan: %+v", input)
		}
	})

	tests := []struct {
		name  string
		setup func(*testing.T) string
		want  string
	}{
		{
			"missing directory",
			func(t *testing.T) string { return filepath.Join(t.TempDir(), "missing") },
			prepNoImagesError,
		},
		{
			"empty directory",
			func(t *testing.T) string {
				directory := t.TempDir()
				prepWriteFile(t, filepath.Join(directory, prepareFirmwareFileName), []byte("firmware"))

				return directory
			},
			prepNoImagesError,
		},
		{
			"excluded image only",
			func(t *testing.T) string {
				directory := t.TempDir()
				prepWriteQCOW(t, filepath.Join(directory, prepareExcludedBuildImage), []byte("excluded"))
				prepWriteFile(t, filepath.Join(directory, prepareFirmwareFileName), []byte("firmware"))

				return directory
			},
			prepNoImagesError,
		},
		{
			"missing firmware",
			func(t *testing.T) string {
				directory := t.TempDir()
				prepWriteQCOW(t, filepath.Join(directory, k8labsBaseQcow2File), []byte("base"))

				return directory
			},
			"firmware is not a regular file",
		},
		{
			"symlink firmware",
			func(t *testing.T) string {
				directory := t.TempDir()
				prepWriteQCOW(t, filepath.Join(directory, k8labsBaseQcow2File), []byte("base"))
				target := filepath.Join(t.TempDir(), prepareFirmwareFileName)
				prepWriteFile(t, target, []byte("firmware"))

				if err := os.Symlink(target, filepath.Join(directory, prepareFirmwareFileName)); err != nil {
					t.Fatal(err)
				}

				return directory
			},
			"firmware is not a regular file",
		},
		{
			"symlink image",
			func(t *testing.T) string {
				directory := t.TempDir()
				target := filepath.Join(t.TempDir(), k8labsBaseQcow2File)
				prepWriteQCOW(t, target, []byte("base"))

				if err := os.Symlink(target, filepath.Join(directory, k8labsBaseQcow2File)); err != nil {
					t.Fatal(err)
				}

				prepWriteFile(t, filepath.Join(directory, prepareFirmwareFileName), []byte("firmware"))

				return directory
			},
			"baked base image is not a regular file",
		},
		{
			"directory image",
			func(t *testing.T) string {
				directory := t.TempDir()
				prepMkdir(t, filepath.Join(directory, k8labsBaseQcow2File))
				prepWriteFile(t, filepath.Join(directory, prepareFirmwareFileName), []byte("firmware"))

				return directory
			},
			"baked base image is not a regular file",
		},
		{
			"empty image",
			func(t *testing.T) string {
				directory := t.TempDir()
				prepWriteFile(t, filepath.Join(directory, k8labsBaseQcow2File), nil)
				prepWriteFile(t, filepath.Join(directory, prepareFirmwareFileName), []byte("firmware"))

				return directory
			},
			"baked base image is empty",
		},
		{
			"hardlinked image",
			func(t *testing.T) string {
				directory := t.TempDir()
				source := filepath.Join(directory, k8labsBaseQcow2File)
				prepWriteQCOW(t, source, []byte("base"))

				if err := os.Link(source, filepath.Join(directory, prepCustomQcow)); err != nil {
					t.Fatal(err)
				}

				prepWriteFile(t, filepath.Join(directory, prepareFirmwareFileName), []byte("firmware"))

				return directory
			},
			"single-link regular file",
		},
		{
			"symlink build directory",
			func(t *testing.T) string {
				root := t.TempDir()

				target := t.TempDir()
				if err := os.Symlink(target, filepath.Join(root, prepareBuildDirectoryName)); err != nil {
					t.Fatal(err)
				}

				return root
			},
			"build directory must not be a symlink",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			directory := test.setup(t)

			input, err := ScanBuildArtifacts(directory)
			if err == nil || !strings.Contains(err.Error(), test.want) {
				t.Fatalf("input = %+v, error = %v, want %q", input, err, test.want)
			}
		})
	}
}

func prepAssertScannedBuildInputs(t *testing.T, directory string, input Input) {
	t.Helper()

	if len(input.Images) != 2 ||
		input.Images[0].Name != k8labsBaseQcow2File ||
		input.Images[1].Name != prepCustomQcow ||
		input.Images[0].Source != filepath.Join(directory, k8labsBaseQcow2File) ||
		input.Images[1].Source != filepath.Join(directory, prepCustomQcow) {
		t.Fatalf("unexpected images: %+v", input.Images)
	}

	for _, image := range input.Images {
		raw, err := os.ReadFile(image.Source)
		if err != nil {
			t.Fatal(err)
		}

		if image.SHA256 != prepSHA256(raw) {
			t.Fatalf("digest for %s = %s", image.Name, image.SHA256)
		}
	}

	if input.FirmwareSource != filepath.Join(directory, prepareFirmwareFileName) ||
		input.FirmwareSHA256 != prepSHA256([]byte("firmware-bytes")) {
		t.Fatalf("unexpected firmware: %+v", input)
	}
}

func TestPrepareInstallRejectsBadCredentialsAndClock(t *testing.T) {
	t.Run("zero clock", func(t *testing.T) {
		fixture := newPrepFixture(t)
		options := fixture.options()
		options.Clock = func() time.Time { return time.Time{} }

		prepared, err := PrepareInstall(options)
		if prepared != nil {
			prepared.Close()
		}

		if err == nil || !strings.Contains(err.Error(), "invalid HostAgent certificate address or time") {
			t.Fatalf("error = %v", err)
		}

		prepAssertNoEffects(t, fixture)
	})

	t.Run("incomplete certificate bundle", func(t *testing.T) {
		fixture := newPrepFixture(t)

		certificates, err := NewCertificates(exampleHostIP, fixture.now)
		if err != nil {
			t.Fatal(err)
		}

		certificates.ManagerKey = nil
		options := fixture.options()
		options.Certificates = certificates

		prepared, err := PrepareInstall(options)
		if prepared != nil {
			prepared.Close()
		}

		if err == nil || !strings.Contains(err.Error(), "pre-generated certificate bundle is incomplete") {
			t.Fatalf("error = %v", err)
		}

		prepAssertNoEffects(t, fixture)
	})

	t.Run("wrong certificate address", func(t *testing.T) {
		fixture := newPrepFixture(t)

		certificates, err := NewCertificates("192.0.2.3", fixture.now)
		if err != nil {
			t.Fatal(err)
		}

		options := fixture.options()
		options.Certificates = certificates

		prepared, err := PrepareInstall(options)
		if prepared != nil {
			prepared.Close()
		}

		if err == nil || !strings.Contains(err.Error(), "pre-generated certificates") {
			t.Fatalf("error = %v", err)
		}

		prepAssertNoEffects(t, fixture)
	})

	t.Run("incomplete ssh key", func(t *testing.T) {
		fixture := newPrepFixture(t)
		options := fixture.options()
		options.SSHPrivate = []byte("private")

		prepared, err := PrepareInstall(options)
		if prepared != nil {
			prepared.Close()
		}

		if err == nil || !strings.Contains(err.Error(), "pre-generated SSH key pair is incomplete") {
			t.Fatalf("error = %v", err)
		}

		prepAssertNoEffects(t, fixture)
	})

	t.Run("mismatched ssh key", func(t *testing.T) {
		fixture := newPrepFixture(t)

		privateKey, _, err := NewSSHKey()
		if err != nil {
			t.Fatal(err)
		}

		_, otherPublic, err := NewSSHKey()
		if err != nil {
			t.Fatal(err)
		}

		options := fixture.options()
		options.SSHPrivate = privateKey
		options.SSHPublic = otherPublic

		prepared, err := PrepareInstall(options)
		if prepared != nil {
			prepared.Close()
		}

		if err == nil || !strings.Contains(err.Error(), "SSH key pair mismatch") {
			t.Fatalf("error = %v", err)
		}

		prepAssertNoEffects(t, fixture)
	})
}

func TestPreparedInstallRequiresGuardFenceAndContext(t *testing.T) {
	t.Run("host fence lost before socket creation", func(t *testing.T) {
		fixture := newPrepFixture(t)
		failure := errors.New("host lease lost")
		options := fixture.options()
		options.Fence = &fakeFence{err: failure}

		prepared, err := PrepareInstall(options)
		if err != nil {
			t.Fatal(err)
		}
		defer prepared.Close()

		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()

		if _, err := prepared.Install(ctx); !errors.Is(err, failure) {
			t.Fatalf("error = %v", err)
		}

		if fixture.guard.calls != 0 {
			t.Fatalf("guard calls = %d", fixture.guard.calls)
		}

		prepAssertNoEffects(t, fixture)
	})

	t.Run("failing guard precondition", func(t *testing.T) {
		fixture := newPrepFixture(t)
		fixture.guard.failAt = 1

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		_, err = prepared.Install(ctx)
		if err == nil || !strings.Contains(err.Error(), "credentials precondition") ||
			!strings.Contains(err.Error(), "fence lost") {
			t.Fatalf("error = %v", err)
		}

		if fixture.guard.calls != 1 {
			t.Fatalf("guard calls = %d", fixture.guard.calls)
		}

		prepRequireEmptyDir(t, fixture.root)
		prepRequireEmptyDir(t, fixture.unitDir)
		prepRequireDirMode(t, fixture.socketRoot, 0o750)
	})

	t.Run("fence lost before first install step", func(t *testing.T) {
		fixture := newPrepFixture(t)
		fixture.guard.failAt = 2

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()

		_, err = prepared.Install(ctx)
		if err == nil || !strings.Contains(err.Error(), "fence lost") {
			t.Fatalf("error = %v", err)
		}

		prepRequireEmptyDir(t, fixture.root)
		prepRequireEmptyDir(t, fixture.unitDir)
		prepRequireDirMode(t, fixture.socketRoot, 0o750)
	})

	t.Run("cancelled context", func(t *testing.T) {
		fixture := newPrepFixture(t)

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		parent, cancelParent := context.WithTimeout(context.Background(), time.Minute)
		defer cancelParent()

		ctx, cancel := context.WithCancel(parent)
		cancel()

		_, err = prepared.Install(ctx)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v", err)
		}

		if fixture.guard.calls != 0 {
			t.Fatalf("guard calls = %d", fixture.guard.calls)
		}

		prepAssertNoEffects(t, fixture)
	})

	t.Run("missing deadline", func(t *testing.T) {
		fixture := newPrepFixture(t)

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		_, err = prepared.Install(context.Background())
		if err == nil || !strings.Contains(err.Error(), "future deadline") {
			t.Fatalf("error = %v", err)
		}

		if fixture.guard.calls != 0 {
			t.Fatalf("guard calls = %d", fixture.guard.calls)
		}

		prepAssertNoEffects(t, fixture)
	})
}

func TestObservePreparedInstall(t *testing.T) {
	fixture := newPrepFixture(t)

	prepared, err := PrepareInstall(fixture.options())
	if err != nil {
		t.Fatal(err)
	}
	defer prepared.Close()

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	if present, err := prepared.ObserveInstall(ctx); err != nil || present {
		t.Fatalf("absent installation: %v, %v", present, err)
	}

	report, err := prepared.Install(ctx)
	if err != nil {
		t.Fatal(err)
	}

	if present, err := prepared.ObserveInstall(ctx); err != nil || !present {
		t.Fatalf("published installation: %v, %v", present, err)
	}

	if err := os.WriteFile(report.UnitPath, []byte("modified"), 0o600); err != nil {
		t.Fatal(err)
	}

	if present, err := prepared.ObserveInstall(ctx); err == nil || present {
		t.Fatalf("changed installation: %v, %v", present, err)
	}

	if err := os.Remove(report.UnitPath); err != nil {
		t.Fatal(err)
	}

	if present, err := prepared.ObserveInstall(ctx); err == nil || present {
		t.Fatalf("partial installation: %v, %v", present, err)
	}
}

func TestPreparedInstallPreservesPublicationAndRejectsReplay(t *testing.T) {
	t.Run("existing settings target", func(t *testing.T) {
		fixture := newPrepFixture(t)
		settingsPath := filepath.Join(fixture.root, settingsFileName)
		prepWriteFile(t, settingsPath, []byte("existing settings"))

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		_, err = prepared.Install(ctx)
		if err == nil || !strings.Contains(err.Error(), "publication target must be absent") {
			t.Fatalf("error = %v", err)
		}

		raw, readErr := os.ReadFile(settingsPath)
		if readErr != nil || string(raw) != "existing settings" {
			t.Fatalf("settings overwritten: %q %v", raw, readErr)
		}

		prepRequireMissing(t, filepath.Join(fixture.unitDir, prepareUnitFileName))
	})

	t.Run("existing unit target", func(t *testing.T) {
		fixture := newPrepFixture(t)
		unitPath := filepath.Join(fixture.unitDir, prepareUnitFileName)
		prepWriteFile(t, unitPath, []byte("existing unit"))

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		_, err = prepared.Install(ctx)
		if err == nil || !strings.Contains(err.Error(), "publication target must be absent") {
			t.Fatalf("error = %v", err)
		}

		raw, readErr := os.ReadFile(unitPath)
		if readErr != nil || string(raw) != "existing unit" {
			t.Fatalf("unit overwritten: %q %v", raw, readErr)
		}

		prepRequireMissing(t, filepath.Join(fixture.root, settingsFileName))
	})

	t.Run("replay", func(t *testing.T) {
		fixture := newPrepFixture(t)

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		if _, err := prepared.Install(ctx); err != nil {
			t.Fatal(err)
		}

		rootBefore := prepTreeState(t, fixture.root)
		unitBefore := prepTreeState(t, fixture.unitDir)

		_, err = prepared.Install(ctx)
		if err == nil {
			t.Fatal("replayed install accepted")
		}

		prepAssertTreeUnchanged(t, fixture.root, rootBefore)
		prepAssertTreeUnchanged(t, fixture.unitDir, unitBefore)
	})

	t.Run("socket root is a file", func(t *testing.T) {
		fixture := newPrepFixture(t)
		prepWriteFile(t, fixture.socketRoot, []byte("not a directory"))

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		_, err = prepared.Install(ctx)
		if err == nil || !strings.Contains(err.Error(), "not an owned directory") {
			t.Fatalf("error = %v", err)
		}

		raw, readErr := os.ReadFile(fixture.socketRoot)
		if readErr != nil || string(raw) != "not a directory" {
			t.Fatalf("socket root file changed: %q %v", raw, readErr)
		}

		prepRequireEmptyDir(t, fixture.root)
		prepRequireEmptyDir(t, fixture.unitDir)
	})

	t.Run("socket root is a symlink", func(t *testing.T) {
		fixture := newPrepFixture(t)
		target := filepath.Join(fixture.base, "socket-target")
		prepMkdir(t, target)
		prepMkdir(t, filepath.Dir(fixture.socketRoot))

		if err := os.Symlink(target, fixture.socketRoot); err != nil {
			t.Fatal(err)
		}

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		_, err = prepared.Install(ctx)
		if err == nil || !strings.Contains(err.Error(), "not an owned directory") {
			t.Fatalf("error = %v", err)
		}

		prepRequireEmptyDir(t, fixture.root)
		prepRequireEmptyDir(t, fixture.unitDir)
		prepRequireMissing(t, filepath.Join(target, "child"))
	})
}

func TestPreparedInstallRejectsInvalidAndChangedBuildInputs(t *testing.T) {
	t.Run("invalid qcow2", func(t *testing.T) {
		fixture := newPrepFixture(t)
		prepWriteFile(
			t,
			filepath.Join(fixture.buildRoot, prepareBuildDirectoryName, k8labsBaseQcow2File),
			[]byte("not a qcow2"),
		)

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		_, err = prepared.Install(ctx)
		if err == nil || !strings.Contains(err.Error(), "truncated qcow2 header") {
			t.Fatalf("error = %v", err)
		}

		prepRequireMissing(t, fixture.StagedState())
		prepRequireMissing(t, filepath.Join(fixture.unitDir, prepareUnitFileName))
		prepRequireMissing(t, filepath.Join(fixture.root, settingsFileName))
	})

	t.Run("changed source after preparation", func(t *testing.T) {
		fixture := newPrepFixture(t)

		prepared, err := PrepareInstall(fixture.options())
		if err != nil {
			t.Fatal(err)
		}

		defer prepared.Close()

		prepWriteQCOW(
			t,
			filepath.Join(fixture.buildRoot, prepareBuildDirectoryName, k8labsBaseQcow2File),
			[]byte("different-base-image-bytes"),
		)

		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		_, err = prepared.Install(ctx)
		if err == nil || !strings.Contains(err.Error(), "approved artifact digest mismatch") {
			t.Fatalf("error = %v", err)
		}

		prepRequireMissing(t, fixture.StagedState())
		prepRequireMissing(t, filepath.Join(fixture.unitDir, prepareUnitFileName))
		prepRequireMissing(t, filepath.Join(fixture.root, settingsFileName))
	})
}

func (f *prepFixture) StagedState() string {
	return filepath.Join(f.root, "state")
}
