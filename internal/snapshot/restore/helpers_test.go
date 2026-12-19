package restore

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

const (
	testID                         = "2026-01-02T03-04-05Z"
	testSecondID                   = "2026-01-02T03-05-05Z"
	testNow                 uint64 = 1767325445
	testCluster                    = "k8labs"
	testKindCluster                = "k8labs-mgmt"
	testContext                    = "kind-k8labs-mgmt"
	testNode                       = "k8labs-mgmt-control-plane"
	testPodman                     = "podman"
	testKubectl                    = "kubectl"
	testKind                       = "kind"
	testMember                     = "k8labs-mgmt-control-plane"
	testArchivedIP                 = "10.89.0.3"
	testRecreatedIP                = "10.89.0.42"
	testPeerURL                    = "https://10.89.0.3:2380"
	testEtcdContent                = "etcd bytes"
	testPKIContent                 = "tar-archive"
	testEtcdContainer              = "7a143e0404355"
	testInspectOutput              = "{\"info\":{\"pid\":1},\"pid\":695}\n"
	testHealthOutput               = "https://127.0.0.1:2379 is healthy: committed"
	testReadyOutput                = "ok"
	testJournalContent             = "{}\n"
	testCAPIState                  = "clusters: |\n  items: []\n"
	testKindConfig                 = "kind: Cluster\n"
	testKubeconfigDoc              = "apiVersion: v1\nclusters:\n- cluster:\n    server: https://10.89.0.3:6443\n"
	testServerLine                 = "server: https://10.89.0.42:6443"
	testPodmanRunNeedle            = "podman run"
	testEtcdMember                 = "etcdutl snapshot restore"
	testPKIArchiveFile             = "kind-pki.tar"
	testRestorePath                = "snapshot restore"
	testSystemctlStop              = "systemctl stop kubelet"
	testSystemctlStart             = "systemctl start kubelet"
	testHealthProbe                = "endpoint health"
	testHealthz                    = "get --raw /healthz"
	testEtcdDB                     = "etcd.db"
	testKindPKI                    = "kind-pki.tar"
	testCAPIStateFile              = "capi-state.yaml"
	testKindConfigFile             = "kind-config.yaml"
	testKubeconfigFile             = "kubeconfig"
	testJournalFile                = "journal.json"
	testFailedVerification         = "failed verification"
	testRecordedUnreadable         = "recorded but unreadable"
	testRequiredNotRecorded        = "required input is not recorded"
	testEtcdutlVerb                = "etcdutl"
	testSnapshotVerb               = "snapshot"
	testRestoreVerb                = "restore"
	testInitialClusterFlag         = "--initial-cluster"
	testPeerURLsFlag               = "--initial-advertise-peer-urls"
)

type testFixture struct {
	root   string
	layout create.SnapshotLayout
}

func newTestFixture(t *testing.T) testFixture {
	t.Helper()

	root := t.TempDir()

	layout := create.NewSnapshotLayout(root, testCluster)
	if err := layout.Ensure(); err != nil {
		t.Fatal(err)
	}

	return testFixture{root: root, layout: layout}
}

func (f testFixture) manager() Manager {
	return NewManager(f.root, testCluster)
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeSnapshot(
	t *testing.T,
	layout create.SnapshotLayout,
	id string,
	withPKI bool,
) (string, create.Metadata) {
	t.Helper()

	directory := layout.SnapshotDir(id)
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(directory, testEtcdDB), testEtcdContent)
	writeTestFile(t, filepath.Join(directory, testKindConfigFile), testKindConfig)
	writeTestFile(t, filepath.Join(directory, testCAPIStateFile), testCAPIState)
	writeTestFile(t, filepath.Join(directory, testJournalFile), testJournalContent)

	names := []string{
		testEtcdDB,
		testKindConfigFile,
		testCAPIStateFile,
		testJournalFile,
	}

	if withPKI {
		writeTestFile(t, filepath.Join(directory, testPKIArchiveFile), testPKIContent)
		names = append(names, testPKIArchiveFile)
	}

	files := make([]create.SnapshotFile, 0, len(names))

	for _, name := range names {
		record, err := create.RecordFile(directory, name)
		if err != nil {
			t.Fatal(err)
		}

		files = append(files, record)
	}

	paths := create.DefaultMetadataPaths()

	var (
		kindPKI     *create.KindPKIArchive
		restorePath = create.RestorePathEtcd
	)

	if withPKI {
		pkiFile := testPKIArchiveFile
		paths.KindPKI = &pkiFile
		archive := files[len(files)-1]
		kindPKI = &create.KindPKIArchive{
			File:        archive.Name,
			NodeIP:      testArchivedIP,
			Paths:       create.ArchivedPaths(),
			Size:        archive.Size,
			SHA256:      archive.SHA256,
			Compression: create.KindPKICompression,
		}
		restorePath = create.RestorePathKindRecreate
	}

	metadata := create.Metadata{
		SchemaVersion: create.SnapshotSchemaVersion,
		ID:            id,
		Cluster:       testCluster,
		KindCluster:   testKindCluster,
		CreatedAt:     testNow,
		Status:        create.StatusComplete,
		ToolVersion:   "0.1.0",
		Paths:         paths,
		Etcd: create.EtcdSnapshot{
			File:          testEtcdDB,
			Member:        testMember,
			PeerURL:       testPeerURL,
			Endpoint:      "https://127.0.0.1:2379",
			Revision:      520,
			Keys:          361,
			Size:          uint64(len(testEtcdContent)),
			ServerVersion: "3.7.0",
		},
		Kind: create.KindClusterIdentity{
			Name:         testKindCluster,
			Node:         testNode,
			ConfigFile:   testKindConfigFile,
			ConfigSHA256: files[1].SHA256,
		},
		KindPKI:      kindPKI,
		RestorePath:  restorePath,
		Files:        files,
		VMDisks:      []create.DiskCopy{},
		Dependencies: []create.DependencyRecord{},
		Restores:     []create.RestoreRecord{},
	}

	if err := metadata.Validate(); err != nil {
		t.Fatal(err)
	}

	if err := metadata.Write(directory); err != nil {
		t.Fatal(err)
	}

	return directory, metadata
}

func linkCurrent(t *testing.T, layout create.SnapshotLayout, id string) {
	t.Helper()

	_ = os.Remove(layout.CurrentLink())

	if err := os.Symlink(filepath.Join(create.SnapshotsDir, id), layout.CurrentLink()); err != nil {
		t.Fatal(err)
	}
}

func testTools() create.SnapshotTools {
	return create.NewSnapshotTools(testPodman, testKubectl, testKind, testContext).WithNode(testNode)
}

type probeRunner struct {
	etcdContainer string
	etcdInspect   string
	nodeIP        string
	healthOutput  string
	readyOutput   string
	kubeconfig    string
	failOn        string
	failErr       error
	skipMember    bool

	recorded [][]string
	options  []create.ExecOptions
}

func newProbe() *probeRunner {
	return &probeRunner{
		etcdContainer: testEtcdContainer,
		etcdInspect:   testInspectOutput,
		nodeIP:        testRecreatedIP,
		healthOutput:  testHealthOutput,
		readyOutput:   testReadyOutput,
		kubeconfig:    testKubeconfigDoc,
	}
}

func (r *probeRunner) Run(
	ctx context.Context,
	spec create.CommandSpec,
	options create.ExecOptions,
) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	r.recorded = append(r.recorded, spec.Argv())
	r.options = append(r.options, options)

	line := spec.String()
	if r.failOn != "" && strings.Contains(line, r.failOn) {
		if r.failErr != nil {
			return "", r.failErr
		}

		return "", fmt.Errorf("command %q failed with exit code 1", line)
	}

	return r.respond(spec, line)
}

func (r *probeRunner) respond(spec create.CommandSpec, line string) (string, error) {
	switch {
	case strings.Contains(line, "crictl ps -q --name etcd"):
		return r.etcdContainer + "\n", nil
	case strings.Contains(line, "crictl inspect"):
		return r.etcdInspect, nil
	case strings.Contains(line, testHealthProbe):
		return r.healthOutput + "\n", nil
	case strings.Contains(line, "addr show eth0"):
		return "    inet " + r.nodeIP + "/24 brd 10.89.0.255 scope global eth0\n", nil
	case strings.Contains(line, testHealthz):
		return r.readyOutput, nil
	case strings.Contains(line, "cat /etc/kubernetes/super-admin.conf"):
		return r.kubeconfig, nil
	case strings.Contains(line, testPodmanRunNeedle) && strings.Contains(line, "snapshot restore /snapshot/etcd.db"):
		return "", r.fakeMemberRestore(spec)
	default:
		return "", nil
	}
}

func (r *probeRunner) fakeMemberRestore(spec create.CommandSpec) error {
	if r.skipMember {
		return nil
	}

	for _, argument := range spec.Args {
		data, found := strings.CutSuffix(argument, ":"+ContainerDataDir)
		if !found {
			continue
		}

		member := filepath.Join(data, "member")
		if err := os.MkdirAll(filepath.Join(member, "snap"), 0o700); err != nil {
			return err
		}

		if err := os.MkdirAll(filepath.Join(member, "wal"), 0o700); err != nil {
			return err
		}

		return os.WriteFile(filepath.Join(member, "snap", "db"), []byte("restored"), 0o600)
	}

	return nil
}

func (r *probeRunner) CopyReflink(
	ctx context.Context,
	_, _ string,
) (create.CopyMode, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	return create.CopyModeFull, nil
}

func (r *probeRunner) lines() []string {
	lines := make([]string, 0, len(r.recorded))

	for _, argv := range r.recorded {
		lines = append(lines, strings.Join(argv, " "))
	}

	return lines
}

func requireInvocation(t *testing.T, runner *probeRunner, needle string) string {
	t.Helper()

	index := invocationIndex(t, runner, needle)

	return runner.lines()[index]
}

func invocationIndex(t *testing.T, runner *probeRunner, needle string) int {
	t.Helper()

	for index, line := range runner.lines() {
		if strings.Contains(line, needle) {
			return index
		}
	}

	t.Fatalf("no invocation containing %q in %#v", needle, runner.lines())

	return -1
}

func requireErrorContains(t *testing.T, err error, needles ...string) {
	t.Helper()

	if err == nil {
		t.Fatalf("expected error containing %v", needles)
	}

	for _, needle := range needles {
		if !strings.Contains(err.Error(), needle) {
			t.Fatalf("error %q does not contain %q", err, needle)
		}
	}
}

func requireLineExact(t *testing.T, lines []string, want string) {
	t.Helper()

	for _, line := range lines {
		if line == want {
			return
		}
	}

	t.Fatalf("lines %#v do not contain exact %q", lines, want)
}

func requireLineContains(t *testing.T, lines []string, needle string) string {
	t.Helper()

	for _, line := range lines {
		if strings.Contains(line, needle) {
			return line
		}
	}

	t.Fatalf("lines %#v do not contain %q", lines, needle)

	return ""
}

func requireNoInvocation(t *testing.T, runner *probeRunner, needle string) {
	t.Helper()

	for _, line := range runner.lines() {
		if strings.Contains(line, needle) {
			t.Fatalf("unexpected invocation containing %q: %s", needle, line)
		}
	}
}
