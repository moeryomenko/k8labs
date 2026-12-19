package create

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
	"github.com/moeryomenko/k8labs/internal/snapshot"
)

const (
	testID                     = "2026-01-02T03-04-05Z"
	testSecondID               = "2026-01-02T03-05-05Z"
	testNow             uint64 = 1767325445
	testCluster                = "k8labs"
	testKindCluster            = "k8labs-mgmt"
	testContextName            = "kind-k8labs-mgmt"
	testNodeName               = "k8labs-mgmt-control-plane"
	testPodman                 = "podman"
	testKubectl                = "kubectl"
	testKind                   = "kind"
	testMachineCP              = "k8labs-k8labs-control-plane-0"
	testMachineWorker          = "k8labs-md-0-abc123"
	testEtcdContainerID        = "7a143e0404355"
	testServerVersion          = "3.7.0"
	testNodeIP                 = "10.89.0.3"
	testReasonNoSpace          = "no space left on device"
	testPeerURL                = "https://10.89.0.3:2380"
	testContainerNode          = "node"
	testNameFlag               = "--name"
)

const (
	testStatusTable = "\u250c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u252c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u252c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u252c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u252c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2510\n" +
		"\u2502   HASH   \u2502 REVISION \u2502 TOTAL KEYS \u2502 TOTAL SIZE \u2502 VERSION \u2502\n" +
		"\u251c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u253c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u253c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u253c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u253c\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2524\n" +
		"\u2502 dd436834 \u2502      520 \u2502        361 \u2502     1.1 MB \u2502   3.7.0 \u2502\n" +
		"\u2514\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2534\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2534\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2534\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2534\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2500\u2518\n"

	testNodeIPOutput = "2: eth0@if25: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 65520 qdisc noqueue state UP group default qlen 1000\n" +
		"    inet 10.89.0.3/24 brd 10.89.0.255 scope global eth0\n"
	testEtcdManifest = "  - --name=k8labs-mgmt-control-plane\n" +
		"  - --initial-advertise-peer-urls=https://10.89.0.3:2380\n"
	testCAPIList    = "apiVersion: v1\nkind: List\nitems:\n  - metadata:\n      name: k8labs\n"
	testMachineList = "apiVersion: v1\nkind: List\nitems:\n  - metadata:\n" +
		"      name: k8labs-md-0-abc123\n"
	testSaveOutput  = "Snapshot saved at /var/lib/etcd/k8labs-snapshot.db\nServer version 3.7.0\n"
	testPKIContent  = "tar stream bytes"
	testEtcdContent = "etcd snapshot bytes"
)

const (
	pkiCaptureNeedle = "tar -C / -cf /tmp/k8labs-kind-pki.tar etc/kubernetes"
	pkiCopyNeedle    = ":/tmp/k8labs-kind-pki.tar "
	ipProbeNeedle    = "ip -4 -o addr show eth0"
	podmanCopyNeedle = "podman cp "
	kindPKINeedle    = "kind-pki"
	reflinkNeedle    = "cp --reflink=auto"
	testIPYAML       = "    inet 10.89.0.3/24 brd 10.89.0.255 scope global eth0\n"
	testEchoPath     = "kind: Cluster\nname: k8labs-mgmt\n"
	testEchoCAPI     = "kind: List\n"
)

func buildContext(t *testing.T) context.Context {
	t.Helper()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	t.Cleanup(cancel)

	return ctx
}

type testLab struct {
	root       string
	kindConfig string
	hostState  string
	layout     SnapshotLayout
}

func newTestLab(t *testing.T) testLab {
	t.Helper()

	root := t.TempDir()
	kindConfig := filepath.Join(root, "kind.yaml")

	if err := os.WriteFile(kindConfig, []byte(testEchoPath), 0o600); err != nil {
		t.Fatal(err)
	}

	hostState := filepath.Join(root, "host-agent")
	vms := filepath.Join(hostState, "vms")

	if err := os.MkdirAll(vms, 0o700); err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, filepath.Join(vms, testMachineCP+"-root.qcow2"), "control-plane disk")
	writeTestFile(t, filepath.Join(vms, testMachineWorker+"-root.qcow2"), "worker disk")

	return testLab{
		root:       root,
		kindConfig: kindConfig,
		hostState:  hostState,
		layout:     NewSnapshotLayout(filepath.Join(root, "snapshots"), testCluster),
	}
}

func (l testLab) request(id string, now uint64) SnapshotRequest {
	return NewSnapshotRequest(testCluster, testKindCluster, l.kindConfig, l.hostState).
		WithMachines(testMachineCP, testMachineWorker).
		WithSnapshotID(id).
		WithNow(now)
}

func (l testLab) tools() SnapshotTools {
	return NewSnapshotTools(testPodman, testKubectl, testKind, testContextName).WithNode(testNodeName)
}

func (l testLab) staging(id string) StagingArea {
	return NewStagingArea(l.layout, id)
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

func scriptedRunner() *RecordingRunner {
	return NewRecordingRunner().
		WithStdout("crictl ps -q --name etcd", testEtcdContainerID+"\n").
		WithStdout("crictl inspect", "{\"info\":{\"pid\":1},\"pid\":695}\n").
		WithStdout("etcdutl snapshot status", testStatusTable).
		WithStdout("cat /etc/kubernetes/manifests/etcd.yaml", testEtcdManifest).
		WithStdout("snapshot save /var/lib/etcd", testSaveOutput).
		WithStdout("get clusters.cluster.x-k8s.io", testCAPIList).
		WithStdout("ip -4 -o addr show eth0", testNodeIPOutput).
		WithStdout("get hypervisormachines", testMachineList)
}

type labRunner struct {
	inner    *RecordingRunner
	etcdPath string
}

func newLabRunner(inner *RecordingRunner, staging StagingArea) *labRunner {
	return &labRunner{inner: inner, etcdPath: staging.Path(EtcdFile)}
}

func (r *labRunner) Run(
	ctx context.Context,
	spec CommandSpec,
	options ExecOptions,
) (string, error) {
	line := spec.String()

	if strings.Contains(line, pkiCaptureNeedle) {
		if _, err := r.inner.Run(ctx, spec, options); err != nil {
			return "", err
		}

		return "", nil
	}

	if strings.Contains(line, ipProbeNeedle) {
		if _, err := r.inner.Run(ctx, spec, options); err != nil {
			return "", err
		}

		return testIPYAML, nil
	}

	if strings.Contains(line, pkiCopyNeedle) {
		if _, err := r.inner.Run(ctx, spec, options); err != nil {
			return "", err
		}

		if destination := pkiCopyDestination(line); destination != "" {
			if err := os.WriteFile(destination, []byte(testPKIContent), 0o600); err != nil {
				return "", err
			}
		}

		return "", nil
	}

	document, err := r.inner.Run(ctx, spec, options)
	if err != nil {
		return "", err
	}

	if strings.Contains(line, podmanCopyNeedle) && !strings.Contains(line, kindPKINeedle) {
		if err := os.WriteFile(r.etcdPath, []byte(testEtcdContent), 0o600); err != nil {
			return "", err
		}
	}

	return document, nil
}

func (r *labRunner) CopyReflink(
	ctx context.Context,
	source, destination string,
) (CopyMode, error) {
	return r.inner.CopyReflink(ctx, source, destination)
}

func pkiCopyDestination(line string) string {
	_, rest, found := strings.Cut(line, pkiCopyNeedle)
	if !found {
		return ""
	}

	rest = strings.TrimSuffix(rest, " >/dev/null")
	rest = strings.TrimSpace(rest)

	if unquoted, err := strconv.Unquote(rest); err == nil {
		return unquoted
	}

	return strings.Trim(rest, "'")
}

func newTestPublisher(t *testing.T) FencedPublisher {
	t.Helper()

	base := t.TempDir()
	leaseDir := filepath.Join(base, "locks")

	if err := os.MkdirAll(leaseDir, 0o700); err != nil {
		t.Fatal(err)
	}

	owner := ownership.Identity{
		Installation: "installation",
		Network:      "network",
		ClusterUID:   "cluster-uid",
		OwnerUID:     "owner-uid",
		Generation:   1,
	}

	return FencedPublisher{
		LeaseDir:            leaseDir,
		PublishJournalPath:  filepath.Join(base, "publish.json"),
		CurrentJournalPath:  filepath.Join(base, "current.json"),
		PlanSHA256:          strings.Repeat("a", 64),
		PublishOperationKey: "snapshot-publish-op",
		CurrentOperationKey: "snapshot-current-op",
		Owner:               owner,
		ObserveOwner: func(context.Context) (ownership.Identity, error) {
			return owner, nil
		},
		VerifyInventory: func(context.Context, snapshot.Metadata) error {
			return nil
		},
		VerifyCurrentInventory: func(context.Context, string) error {
			return nil
		},
		Fence: func(context.Context) error {
			return nil
		},
	}
}

func buildSnapshot(
	t *testing.T,
	lab testLab,
	staging StagingArea,
	inputs SnapshotInputs,
	runner CommandRunner,
	publisher Publisher,
) (string, error) {
	t.Helper()

	tools := lab.tools()

	return Build(buildContext(t), BuildRequest{
		Layout:    lab.layout,
		Staging:   staging,
		Inputs:    inputs,
		Runner:    runner,
		Tools:     tools,
		Publisher: publisher,
		Now:       func() uint64 { return testNow },
	})
}

func resolveTestInputs(t *testing.T, request SnapshotRequest) SnapshotInputs {
	t.Helper()

	inputs, err := request.Resolve()
	if err != nil {
		t.Fatal(err)
	}

	return inputs
}

func writePreparedTree(t *testing.T, layout SnapshotLayout, kindConfig, id string) StagingArea {
	t.Helper()

	staging := StagingArea{Directory: layout.StagingSnapshotDir(id)}
	writeTestFile(t, staging.Path(EtcdFile), "prepared")

	configBytes, err := os.ReadFile(kindConfig)
	if err != nil {
		t.Fatal(err)
	}

	writeTestFile(t, staging.Path(KindConfigFile), string(configBytes))
	writeTestFile(t, staging.Path(CAPIStateFile), testEchoCAPI)

	journal := NewJournal(testCluster, id, testNow)
	journal.CompleteStep(StepCompleted, StepCompleted, testNow)

	if err = journal.Write(staging.Directory); err != nil {
		t.Fatal(err)
	}

	files := make([]SnapshotFile, 0, 4)

	for _, name := range []string{EtcdFile, KindConfigFile, CAPIStateFile, JournalFile} {
		record, recordErr := RecordFile(staging.Directory, name)
		if recordErr != nil {
			t.Fatal(recordErr)
		}

		files = append(files, record)
	}

	metadata := Metadata{
		SchemaVersion: SnapshotSchemaVersion,
		ID:            id,
		Cluster:       testCluster,
		KindCluster:   testKindCluster,
		CreatedAt:     testNow,
		Status:        StatusComplete,
		ToolVersion:   "0.1.0",
		Paths:         DefaultMetadataPaths(),
		Etcd: EtcdSnapshot{
			File:          EtcdFile,
			Member:        testNodeName,
			PeerURL:       testPeerURL,
			Endpoint:      "https://127.0.0.1:2379",
			Revision:      5,
			Keys:          5,
			Size:          8,
			ServerVersion: testServerVersion,
		},
		Kind: KindClusterIdentity{
			Name:         testKindCluster,
			Node:         testNodeName,
			ConfigFile:   KindConfigFile,
			ConfigSHA256: files[1].SHA256,
		},
		RestorePath:  RestorePathEtcd,
		Files:        files,
		VMDisks:      []DiskCopy{},
		Dependencies: []DependencyRecord{},
		Restores:     []RestoreRecord{},
	}

	if err = metadata.Validate(); err != nil {
		t.Fatal(err)
	}

	if err = metadata.Write(staging.Directory); err != nil {
		t.Fatal(err)
	}

	return staging
}

func containsLine(argv [][]string, needle string) int {
	for index, parts := range argv {
		if strings.Contains(strings.Join(parts, " "), needle) {
			return index
		}
	}

	return -1
}

func requireErrorContains(t *testing.T, err error, needles ...string) {
	t.Helper()

	if err == nil {
		t.Fatal("expected error")
	}

	for _, needle := range needles {
		if !strings.Contains(err.Error(), needle) {
			t.Fatalf("error %q does not contain %q", err, needle)
		}
	}
}

func readCurrentTarget(t *testing.T, layout SnapshotLayout) string {
	t.Helper()

	target, err := os.Readlink(layout.CurrentLink())
	if err != nil {
		t.Fatal(err)
	}

	return target
}
