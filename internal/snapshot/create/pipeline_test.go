package create

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/snapshot"
)

func TestCreateWritesEveryRequiredFile(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	runner := newLabRunner(scriptedRunner(), staging)

	path, err := buildSnapshot(t, lab, staging, inputs, runner, newTestPublisher(t))
	if err != nil {
		t.Fatal(err)
	}

	if path != lab.layout.SnapshotDir(testID) {
		t.Fatalf("published path = %q, want %q", path, lab.layout.SnapshotDir(testID))
	}

	for _, name := range []string{
		EtcdFile,
		KindConfigFile,
		CAPIStateFile,
		KindPKIFile,
		VMFileName(testMachineCP),
		VMFileName(testMachineWorker),
		JournalFile,
		MetadataFile,
	} {
		if _, err = os.Stat(filepath.Join(path, name)); err != nil {
			t.Errorf("%s is missing: %v", name, err)
		}
	}

	metadata, err := ReadMetadata(path)
	if err != nil {
		t.Fatal(err)
	}

	if metadata.ID != testID || metadata.Etcd.Revision != 520 || metadata.Etcd.Keys != 361 ||
		metadata.Etcd.ServerVersion != testServerVersion || len(metadata.VMDisks) != 2 {
		t.Fatalf("metadata = %+v", metadata)
	}

	if metadata.KindPKI == nil {
		t.Fatal("PKI archive is not recorded")
	}

	if metadata.KindPKI.File != KindPKIFile || metadata.KindPKI.NodeIP != testNodeIP ||
		metadata.KindPKI.Size != uint64(len(testPKIContent)) {
		t.Fatalf("PKI metadata = %+v", metadata.KindPKI)
	}

	if err = snapshot.VerifySnapshot(lab.layout.Root, testCluster, testID); err != nil {
		t.Fatalf("parent verification failed: %v", err)
	}

	journal, err := ReadJournal(path)
	if err != nil {
		t.Fatal(err)
	}

	if !journal.IsComplete() {
		t.Fatalf("journal incomplete: %+v", journal)
	}

	if len(journal.Steps) != 8 {
		t.Fatalf("journal steps = %v", journal.Steps)
	}

	for _, key := range []string{"etcd", "kind-config", "capi-state", "kind-pki", "vm-disks", "metadata", "sync", "completed"} {
		if _, ok := journal.Steps[key]; !ok {
			t.Errorf("journal steps missing %q: %v", key, journal.Steps)
		}
	}
}

func TestCreateHashesEveryFileItWrote(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	runner := newLabRunner(scriptedRunner(), staging)

	path, err := buildSnapshot(t, lab, staging, inputs, runner, newTestPublisher(t))
	if err != nil {
		t.Fatal(err)
	}

	metadata, err := ReadMetadata(path)
	if err != nil {
		t.Fatal(err)
	}

	entries, err := os.ReadDir(path)
	if err != nil {
		t.Fatal(err)
	}

	var onDisk []string

	for _, entry := range entries {
		if entry.Name() != MetadataFile {
			onDisk = append(onDisk, entry.Name())
		}
	}

	slices.Sort(onDisk)

	recorded := make([]string, 0, len(metadata.Files))
	for _, file := range metadata.Files {
		recorded = append(recorded, file.Name)
	}

	slices.Sort(recorded)

	if !slices.Equal(recorded, onDisk) {
		t.Fatalf("recorded files = %v, on disk = %v", recorded, onDisk)
	}

	for _, file := range metadata.Files {
		if len(file.SHA256) != 64 {
			t.Errorf("%s digest length = %d", file.Name, len(file.SHA256))
		}

		digest, digestErr := FileSHA256(filepath.Join(path, file.Name))
		if digestErr != nil || digest != file.SHA256 {
			t.Errorf("%s digest = %q, %v, want %q", file.Name, digest, digestErr, file.SHA256)
		}

		info, statErr := os.Stat(filepath.Join(path, file.Name))
		if statErr != nil || uint64(info.Size()) != file.Size {
			t.Errorf("%s size = %d, %v, want %d", file.Name, info.Size(), statErr, file.Size)
		}
	}
}

func TestCreateRecordsCopyModeUsed(t *testing.T) {
	for _, mode := range []CopyMode{CopyModeReflink, CopyModeFull} {
		t.Run(string(mode), func(t *testing.T) {
			lab := newTestLab(t)
			inputs := resolveTestInputs(t, lab.request(testID, testNow))
			staging := lab.staging(testID)
			inner := scriptedRunner().WithCopyMode(mode)
			runner := newLabRunner(inner, staging)

			path, err := buildSnapshot(t, lab, staging, inputs, runner, newTestPublisher(t))
			if err != nil {
				t.Fatal(err)
			}

			metadata, err := ReadMetadata(path)
			if err != nil {
				t.Fatal(err)
			}

			if len(metadata.VMDisks) != 2 {
				t.Fatalf("vm disks = %+v", metadata.VMDisks)
			}

			for _, disk := range metadata.VMDisks {
				if disk.CopyMode != mode {
					t.Errorf("copy mode = %q, want %q", disk.CopyMode, mode)
				}

				if !strings.Contains(disk.Source, "-root.qcow2") {
					t.Errorf("source = %q", disk.Source)
				}
			}

			if metadata.VMDisks[0].File != VMFileName(testMachineCP) {
				t.Fatalf("first disk file = %q", metadata.VMDisks[0].File)
			}
		})
	}
}

func TestCaptureRecordsPKIArchiveAndNodeAddress(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	inner := scriptedRunner()
	runner := newLabRunner(inner, staging)

	path, err := buildSnapshot(t, lab, staging, inputs, runner, newTestPublisher(t))
	if err != nil {
		t.Fatal(err)
	}

	argv := inner.Argv()
	capture := containsLine(argv, pkiCaptureNeedle)
	address := containsLine(argv, ipProbeNeedle)
	copyOut := containsLine(argv, pkiCopyNeedle)

	if capture < 0 || copyOut < 0 || address < 0 {
		t.Fatalf("missing PKI commands: capture=%d copy=%d address=%d argv=%v", capture, copyOut, address, argv)
	}

	if capture >= copyOut || copyOut >= address {
		t.Fatalf("PKI order capture=%d copy=%d address=%d", capture, copyOut, address)
	}

	metadata, err := ReadMetadata(path)
	if err != nil {
		t.Fatal(err)
	}

	if metadata.KindPKI == nil {
		t.Fatal("PKI archive is not recorded")
	}

	if metadata.KindPKI.NodeIP != testNodeIP {
		t.Fatalf("node ip = %q", metadata.KindPKI.NodeIP)
	}

	if !slices.Equal(metadata.KindPKI.Paths, ArchivedPaths()) {
		t.Fatalf("archived paths = %v", metadata.KindPKI.Paths)
	}

	if metadata.KindPKI.Compression != KindPKICompression {
		t.Fatalf("compression = %q", metadata.KindPKI.Compression)
	}

	if metadata.RestorePath.Display() != "kind-recreate" {
		t.Fatalf("restore path = %q", metadata.RestorePath)
	}

	if metadata.Paths.KindPKI == nil || *metadata.Paths.KindPKI != KindPKIFile {
		t.Fatalf("paths.kind_pki = %v", metadata.Paths.KindPKI)
	}

	digest, err := FileSHA256(filepath.Join(path, KindPKIFile))
	if err != nil || digest != metadata.KindPKI.SHA256 {
		t.Fatalf("archive digest = %q, %v, want %q", digest, err, metadata.KindPKI.SHA256)
	}
}

func TestCreateRunsDocumentedCommandSequence(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	inner := scriptedRunner()
	runner := newLabRunner(inner, staging)

	if _, err := buildSnapshot(t, lab, staging, inputs, runner, newTestPublisher(t)); err != nil {
		t.Fatal(err)
	}

	lines := make([]string, 0, len(inner.Argv()))
	for _, argv := range inner.Argv() {
		lines = append(lines, strings.Join(argv, " "))
	}

	requireOrdered(t, lines,
		"crictl ps -q --name etcd",
		"crictl inspect "+testEtcdContainerID,
		"nsenter -t 695 -m -- etcdctl",
		"podman cp "+testNodeName+":",
		"etcdutl snapshot status",
		"cat /etc/kubernetes/manifests/etcd.yaml",
		"--context "+testContextName+" get clusters.cluster.x-k8s.io",
	)

	save := lines[findLine(lines, "snapshot save")]
	if !strings.Contains(save, "--cacert /etc/kubernetes/pki/etcd/ca.crt") ||
		!strings.Contains(save, "--cert /etc/kubernetes/pki/etcd/server.crt") ||
		!strings.Contains(save, "--key /etc/kubernetes/pki/etcd/server.key") {
		t.Fatalf("snapshot save auth flags = %q", save)
	}

	if !strings.HasPrefix(lines[findLine(lines, "crictl ps -q --name etcd")],
		"podman exec "+testNodeName+" crictl ps") {
		t.Fatalf("container discovery line = %q", lines[findLine(lines, "crictl ps -q --name etcd")])
	}

	copies := 0

	for _, line := range lines {
		if strings.HasPrefix(line, reflinkNeedle+" ") {
			copies++
		}
	}

	if copies != 2 {
		t.Fatalf("reflink copies = %d, want 2: %v", copies, lines)
	}
}

func TestPublishedSnapshotIsCurrentAndReadable(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	runner := newLabRunner(scriptedRunner(), staging)

	path, err := buildSnapshot(t, lab, staging, inputs, runner, newTestPublisher(t))
	if err != nil {
		t.Fatal(err)
	}

	if got := readCurrentTarget(t, lab.layout); got != SnapshotsDir+"/"+testID {
		t.Fatalf("current target = %q", got)
	}

	metadata, journal, err := snapshot.ReadPublished(lab.layout.Root, testCluster, testID)
	if err != nil {
		t.Fatal(err)
	}

	if metadata.ID != testID || metadata.Status != StatusComplete || journal.Snapshot != testID ||
		journal.Phase != StatusComplete {
		t.Fatalf("published metadata=%+v journal=%+v", metadata, journal)
	}

	if err = snapshot.VerifySnapshot(lab.layout.Root, testCluster, testID); err != nil {
		t.Fatal(err)
	}

	if info, statErr := os.Stat(path); statErr != nil || !info.IsDir() {
		t.Fatalf("published directory unavailable: %v", statErr)
	}
}

func TestFailedSnapshotRemovesStagingAndKeepsPrevious(t *testing.T) {
	lab := newTestLab(t)
	firstInputs := resolveTestInputs(t, lab.request(testID, testNow))
	firstStaging := lab.staging(testID)

	previous, err := buildSnapshot(
		t,
		lab,
		firstStaging,
		firstInputs,
		newLabRunner(scriptedRunner(), firstStaging),
		newTestPublisher(t),
	)
	if err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(filepath.Join(previous, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	secondInputs := resolveTestInputs(t, lab.request(testSecondID, testNow+60))
	secondStaging := lab.staging(testSecondID)
	inner := scriptedRunner().Failing("snapshot save", "etcd is unreachable")
	runner := newLabRunner(inner, secondStaging)

	_, err = buildSnapshot(t, lab, secondStaging, secondInputs, runner, newTestPublisher(t))
	requireErrorContains(t, err, "snapshot save", "etcd is unreachable")

	requireRolledBack(t, lab, secondStaging.Directory, previous, before, testID)
}

func TestFailedPKIArchiveRollsBack(t *testing.T) {
	lab := newTestLab(t)
	firstInputs := resolveTestInputs(t, lab.request(testID, testNow))
	firstStaging := lab.staging(testID)

	previous, err := buildSnapshot(
		t,
		lab,
		firstStaging,
		firstInputs,
		newLabRunner(scriptedRunner(), firstStaging),
		newTestPublisher(t),
	)
	if err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(filepath.Join(previous, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	secondInputs := resolveTestInputs(t, lab.request(testSecondID, testNow+60))
	secondStaging := lab.staging(testSecondID)
	inner := scriptedRunner().Failing(kindPKINeedle, testReasonNoSpace)
	runner := newLabRunner(inner, secondStaging)

	_, err = buildSnapshot(t, lab, secondStaging, secondInputs, runner, newTestPublisher(t))
	requireErrorContains(t, err, testReasonNoSpace)

	requireRolledBack(t, lab, secondStaging.Directory, previous, before, testID)
}

func TestFailedVMCopyRollsBack(t *testing.T) {
	lab := newTestLab(t)
	firstInputs := resolveTestInputs(t, lab.request(testID, testNow))
	firstStaging := lab.staging(testID)

	previous, err := buildSnapshot(
		t,
		lab,
		firstStaging,
		firstInputs,
		newLabRunner(scriptedRunner(), firstStaging),
		newTestPublisher(t),
	)
	if err != nil {
		t.Fatal(err)
	}

	before, err := os.ReadFile(filepath.Join(previous, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	secondInputs := resolveTestInputs(t, lab.request(testSecondID, testNow+60))
	secondStaging := lab.staging(testSecondID)
	inner := scriptedRunner().Failing(reflinkNeedle, testReasonNoSpace)
	runner := newLabRunner(inner, secondStaging)

	_, err = buildSnapshot(t, lab, secondStaging, secondInputs, runner, newTestPublisher(t))
	requireErrorContains(t, err, testReasonNoSpace)

	requireRolledBack(t, lab, secondStaging.Directory, previous, before, testID)
}

func requireRolledBack(
	t *testing.T,
	lab testLab,
	failedStaging, previous string,
	before []byte,
	currentID string,
) {
	t.Helper()

	if _, err := os.Stat(failedStaging); !os.IsNotExist(err) {
		t.Fatalf("failed staging remains: %v", err)
	}

	if _, err := os.Stat(lab.layout.SnapshotDir(testSecondID)); !os.IsNotExist(err) {
		t.Fatalf("failed snapshot published: %v", err)
	}

	if _, err := os.Stat(previous); err != nil {
		t.Fatalf("previous snapshot missing: %v", err)
	}

	after, err := os.ReadFile(filepath.Join(previous, MetadataFile))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("previous metadata changed: %v", err)
	}

	if got := readCurrentTarget(t, lab.layout); got != SnapshotsDir+"/"+currentID {
		t.Fatalf("current target = %q, want %s/%s", got, SnapshotsDir, currentID)
	}

	entries, err := os.ReadDir(lab.layout.StagingDir())
	if err != nil || len(entries) != 0 {
		t.Fatalf("staging entries = %v, %v", entries, err)
	}

	published, err := os.ReadDir(lab.layout.SnapshotsDir())
	if err != nil || len(published) != 1 || published[0].Name() != currentID {
		t.Fatalf("published snapshots = %v, %v", published, err)
	}
}

func TestPreparedTreeIsPublishedWithoutCapturing(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := writePreparedTree(t, lab.layout, lab.kindConfig, testID)
	probe := NewRecordingRunner()

	path, err := buildSnapshot(t, lab, staging, inputs, probe, newTestPublisher(t))
	if err != nil {
		t.Fatal(err)
	}

	if path != lab.layout.SnapshotDir(testID) {
		t.Fatalf("published path = %q", path)
	}

	if argv := probe.Argv(); len(argv) != 0 {
		t.Fatalf("prepared tree ran tools: %v", argv)
	}

	if got := readCurrentTarget(t, lab.layout); got != SnapshotsDir+"/"+testID {
		t.Fatalf("current target = %q", got)
	}

	if _, err = os.Stat(staging.Directory); !os.IsNotExist(err) {
		t.Fatalf("staging remains after publication: %v", err)
	}

	if err = snapshot.VerifySnapshot(lab.layout.Root, testCluster, testID); err != nil {
		t.Fatal(err)
	}
}

func TestCaptureCAPIHandlesUnavailableLists(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)
	inner := scriptedRunner().
		Failing("get clusters.cluster.x-k8s.io", "no crds").
		Failing("get hypervisormachines", "no crds")
	runner := newLabRunner(inner, staging)

	path, err := buildSnapshot(t, lab, staging, inputs, runner, newTestPublisher(t))
	if err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(path, CAPIStateFile))
	if err != nil {
		t.Fatal(err)
	}

	document := string(data)

	for _, needle := range []string{
		"# Cluster API state captured by k8labs.",
		"clusters: |\n  items: []\n",
		"machines: |\n  items: []\n",
	} {
		if !strings.Contains(document, needle) {
			t.Errorf("CAPI state missing %q: %s", needle, document)
		}
	}
}

func TestFormatCAPIStateIndentsEveryLine(t *testing.T) {
	got := formatCAPIState("apiVersion: v1\nkind: List\n", "items: []\n")
	want := "# Cluster API state captured by k8labs. Restoring from etcd is preferred;\n" +
		"# this document rebuilds the objects when etcd cannot be replayed.\n" +
		"clusters: |\n  apiVersion: v1\n  kind: List\n" +
		"machines: |\n  items: []\n"

	if got != want {
		t.Fatalf("formatCAPIState = %q, want %q", got, want)
	}

	if got := formatCAPIState("", ""); !strings.Contains(got, "clusters: |\n  \nmachines: |\n  \n") {
		t.Fatalf("empty CAPI state = %q", got)
	}
}

func TestEtcdSnapshotFallbacks(t *testing.T) {
	inputs := SnapshotInputs{KindCluster: testKindCluster}
	tools := NewSnapshotTools(testPodman, testKubectl, testKind, testContextName).WithNode(testNodeName)

	etcd := etcdSnapshotFrom(inputs, tools, "nothing", "nothing", EtcdStatus{Revision: 1, Keys: 2}, 123)
	if etcd.Member != testNodeName || etcd.PeerURL != "" || etcd.ServerVersion != "" ||
		etcd.Size != 123 || etcd.Revision != 1 || etcd.Keys != 2 || etcd.Endpoint != tools.Auth.Endpoint {
		t.Fatalf("fallback etcd metadata = %+v", etcd)
	}

	etcd = etcdSnapshotFrom(inputs, tools, testSaveOutput, testEtcdManifest,
		EtcdStatus{Revision: 520, Keys: 361, Size: 1_100_000}, 123)
	if etcd.Member != testNodeName || etcd.PeerURL != testPeerURL ||
		etcd.ServerVersion != testServerVersion || etcd.Size != 1_100_000 {
		t.Fatalf("manifest etcd metadata = %+v", etcd)
	}
}

func TestBuildRejectsIncompleteRequests(t *testing.T) {
	lab := newTestLab(t)
	inputs := resolveTestInputs(t, lab.request(testID, testNow))
	staging := lab.staging(testID)

	_, err := Build(buildContext(t), BuildRequest{
		Layout:    lab.layout,
		Staging:   staging,
		Inputs:    inputs,
		Runner:    newLabRunner(scriptedRunner(), staging),
		Tools:     lab.tools(),
		Publisher: nil,
	})
	requireErrorContains(t, err, "missing snapshot publisher")

	_, err = Build(buildContext(t), BuildRequest{
		Layout:    lab.layout,
		Staging:   staging,
		Inputs:    inputs,
		Runner:    nil,
		Tools:     lab.tools(),
		Publisher: newTestPublisher(t),
	})
	requireErrorContains(t, err, "missing command runner")

	_, err = Build(buildContext(t), BuildRequest{
		Layout:    NewSnapshotLayout(lab.root, "../escape"),
		Staging:   staging,
		Inputs:    inputs,
		Runner:    newLabRunner(scriptedRunner(), staging),
		Tools:     lab.tools(),
		Publisher: newTestPublisher(t),
	})
	requireErrorContains(t, err, "invalid snapshot cluster")
}

func requireOrdered(t *testing.T, lines []string, needles ...string) {
	t.Helper()

	previous := -1

	for _, needle := range needles {
		index := findLineAfter(lines, needle, previous+1)
		if index < 0 {
			t.Fatalf("no invocation containing %q after %d: %v", needle, previous, lines)
		}

		previous = index
	}
}

func findLineAfter(lines []string, needle string, start int) int {
	for index := start; index < len(lines); index++ {
		if strings.Contains(lines[index], needle) {
			return index
		}
	}

	return -1
}

func findLine(lines []string, needle string) int {
	return findLineAfter(lines, needle, 0)
}
