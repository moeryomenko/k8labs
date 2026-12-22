package restore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

func TestKindRecreateInstallsArchivedPKIBeforeRestoringEtcd(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Applied || report.Path != RestorePathKindRecreate.Display() || !report.Verified {
		t.Fatalf("report = %+v", report)
	}

	original, err := create.ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	assertKindRecreateLifecycle(t, probe, directory)
	assertKindRecreateScripts(t, probe)

	if _, err := os.Stat(filepath.Join(directory, ".restore-member")); !os.IsNotExist(err) {
		t.Fatalf("restore workspace not removed: %v", err)
	}

	requireLineContains(t, report.Lines, "installed the archived PKI")
	requireLineContains(t, report.Lines, "trust the restored apiserver")
	requireLineExact(t, report.Lines, PostRestoreKindRecreateNote)
	requireLineContains(t, report.Lines, "etcd after the restore: "+testHealthOutput)

	kubeconfig, err := os.ReadFile(filepath.Join(directory, KindKubeconfigFile))
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(string(kubeconfig), testServerLine) {
		t.Fatalf("host kubeconfig = %q", kubeconfig)
	}

	metadata, err := create.ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	if len(metadata.Restores) != 1 ||
		metadata.Restores[0].Mode != RestorePathKindRecreate.Display() ||
		!metadata.Restores[0].Succeeded || metadata.KindPKI == nil {
		t.Fatalf("metadata after restore = %+v", metadata.Restores)
	}

	if original.KindPKI == nil || metadata.KindPKI.SHA256 != original.KindPKI.SHA256 {
		t.Fatalf("archive record changed: %+v -> %+v", original.KindPKI, metadata.KindPKI)
	}
}

func assertKindRecreateLifecycle(t *testing.T, probe *probeRunner, directory string) {
	t.Helper()

	lifecycle := []string{
		"addr show eth0",
		testSystemctlStop,
		testNode + ":" + KindRecreateArchivePath,
		"tar -xf /tmp/k8labs-kind-pki.tar -C /tmp/k8labs-kind-pki",
		"sed -i 's/" + testArchivedIP + "/" + testRecreatedIP + "/g'",
		"kubeadm init phase kubeconfig kubelet",
		"snapshot restore /snapshot/etcd.db",
		"cp -a " + RestoreStagingDir + "/member /var/lib/etcd/member",
		testSystemctlStart,
		testHealthz,
	}

	previous := -1

	for _, needle := range lifecycle {
		position := invocationIndex(t, probe, needle)
		if position < previous {
			t.Fatalf("%q ran before the previous step: %#v", needle, probe.lines())
		}

		previous = position
	}

	archiveCopy := requireInvocation(t, probe, testNode+":"+KindRecreateArchivePath)
	if !strings.Contains(archiveCopy, filepath.Join(directory, testKindPKI)) {
		t.Fatalf("archive copy does not name snapshot archive: %s", archiveCopy)
	}

	requireOrder(t, probe, testSystemctlStop, testNode+":"+KindRecreateArchivePath)
	requireOrder(t, probe, testNode+":"+KindRecreateArchivePath, "tar -xf /tmp/k8labs-kind-pki.tar")
	requireOrder(t, probe, "tar -xf /tmp/k8labs-kind-pki.tar", "sed -i")
	requireOrder(t, probe, "snapshot restore /snapshot/etcd.db", "cp -a "+RestoreStagingDir+"/member")
	requireOrder(
		t,
		probe,
		testNode+":/var/lib/etcd/k8labs-restore/member",
		"cp -a "+RestoreStagingDir+"/member /var/lib/etcd/member",
	)
	requireOrder(t, probe, "cp -a "+RestoreStagingDir+"/member", testSystemctlStart)
}

func assertKindRecreateScripts(t *testing.T, probe *probeRunner) {
	t.Helper()

	stop := requireInvocation(t, probe, testSystemctlStop)
	for _, process := range []string{
		"pkill -9 -x etcd",
		"pkill -9 -x kube-apiserver",
		"pkill -9 -x kube-controller",
		"pkill -9 -x kube-scheduler",
	} {
		if !strings.Contains(stop, process) {
			t.Fatalf("stop script %q lacks %q", stop, process)
		}
	}

	repin := requireInvocation(t, probe, "sed -i 's/")
	if !strings.Contains(repin, "s/"+testArchivedIP+"/"+testRecreatedIP+"/g") {
		t.Fatalf("repin script = %q", repin)
	}

	for _, path := range []string{
		"/etc/kubernetes/manifests/etcd.yaml",
		"/etc/kubernetes/manifests/kube-apiserver.yaml",
		"/etc/kubernetes/admin.conf",
		"/etc/kubernetes/kubelet.conf",
	} {
		if !strings.Contains(repin, path) {
			t.Fatalf("repin script %q lacks %q", repin, path)
		}
	}

	kubelet := requireInvocation(t, probe, "kubeadm init phase kubeconfig kubelet")
	for _, needle := range []string{
		"rm -f /etc/kubernetes/kubelet.conf /var/lib/kubelet/pki/kubelet-client-*",
		"/etc/kubernetes/super-admin.conf",
	} {
		if !strings.Contains(kubelet, needle) {
			t.Fatalf("kubelet script %q lacks %q", kubelet, needle)
		}
	}

	etcd := requireInvocation(t, probe, "snapshot restore /snapshot/etcd.db")
	for _, needle := range []string{
		"--initial-advertise-peer-urls " + RecreatedPeerURL(testRecreatedIP),
		"--initial-cluster " + testMember + "=" + RecreatedPeerURL(testRecreatedIP),
		"--data-dir " + ContainerDataDir,
		"snapshot/etcd.db",
	} {
		if !strings.Contains(etcd, needle) {
			t.Fatalf("etcd restore %q lacks %q", etcd, needle)
		}
	}

	ready := requireInvocation(t, probe, testHealthz)
	if !strings.Contains(ready, "while") || !strings.Contains(ready, `-lt 60`) {
		t.Fatalf("readiness probe does not wait with default timeout: %q", ready)
	}
}

func TestKindRecreateStopsBeforeRestoringEtcdWhenPKIInstallFails(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "tar -xf /tmp/k8labs-kind-pki.tar"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, testKindPKI)
	requireNoInvocation(t, probe, "snapshot restore /snapshot/etcd.db")
	requireNoInvocation(t, probe, testSystemctlStart)

	if report.Applied {
		t.Fatalf("failed install reported applied: %+v", report)
	}

	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateArchiveCopyFailureStopsBeforeInstall(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "podman cp "

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "podman cp")
	requireNoInvocation(t, probe, "tar -xf")
	requireNoInvocation(t, probe, "snapshot restore /snapshot/etcd.db")
	requireNoInvocation(t, probe, testSystemctlStart)

	if report.Applied {
		t.Fatalf("failed archive copy reported applied: %+v", report)
	}

	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateRepinFailureStopsBeforeKubeletAndEtcd(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "sed -i"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "sed -i")
	requireNoInvocation(t, probe, "kubeadm init phase kubeconfig")
	requireNoInvocation(t, probe, "snapshot restore /snapshot/etcd.db")
	requireNoInvocation(t, probe, testSystemctlStart)

	if report.Applied {
		t.Fatalf("failed repin reported applied: %+v", report)
	}

	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateKubeletCredentialFailureStopsBeforeEtcd(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "kubeadm init phase kubeconfig kubelet"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "kubeadm init phase")
	requireNoInvocation(t, probe, testPodmanRunNeedle)
	requireNoInvocation(t, probe, testSystemctlStart)

	if report.Applied {
		t.Fatalf("failed kubelet credential reported applied: %+v", report)
	}

	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateStopFailureStopsBeforeInstall(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = testSystemctlStop

	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, testSystemctlStop)
	requireNoInvocation(t, probe, testNode+":"+KindRecreateArchivePath)
	requireNoInvocation(t, probe, "tar -xf")
	requireNoInvocation(t, probe, "snapshot restore /snapshot/etcd.db")
	requireNoInvocation(t, probe, testSystemctlStart)
	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateMissingNodeAddressFailsBeforeStop(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.nodeIP = ""

	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "could not read the IPv4 address", "archive cannot be re-pointed")
	requireNoInvocation(t, probe, testSystemctlStop)
	requireNoInvocation(t, probe, "tar -xf")
	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateKeepsAddressWhenNodeHasNotMoved(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.nodeIP = testArchivedIP

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Applied {
		t.Fatalf("report = %+v", report)
	}

	requireNoInvocation(t, probe, "sed -i")
	requireLineExact(t, report.Lines, "the node kept its address "+testArchivedIP)

	etcd := requireInvocation(t, probe, "snapshot restore /snapshot/etcd.db")
	if !strings.Contains(etcd, RecreatedPeerURL(testArchivedIP)) {
		t.Fatalf("etcd restore = %q", etcd)
	}

	if !strings.Contains(
		create.RepinScript(testArchivedIP, testArchivedIP),
		"s/"+testArchivedIP+"/"+testArchivedIP+"/g",
	) {
		t.Fatal("identical-address repin script lost its sed rewrite")
	}

	metadata, err := create.ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	if len(metadata.Restores) != 1 ||
		metadata.Restores[0].Mode != RestorePathKindRecreate.Display() {
		t.Fatalf("restores = %+v", metadata.Restores)
	}
}

func TestKindRecreateRefusesOldSnapshotWithMeasuredReason(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, false)

	probe := newProbe()
	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, testKindPKI, "etcd-restore-procedure.md")

	if len(probe.lines()) != 0 {
		t.Fatalf("refused recreate ran commands: %#v", probe.lines())
	}

	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateEtcdutlFailureLeavesNoInstallOrRecord(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "snapshot restore /snapshot/etcd.db"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "snapshot restore")
	requireNoInvocation(t, probe, "cp -a "+RestoreStagingDir+"/member")
	requireNoInvocation(t, probe, testSystemctlStart)

	if report.Applied {
		t.Fatalf("failed member restore reported applied: %+v", report)
	}

	if _, statErr := os.Stat(filepath.Join(directory, ".restore-member")); !os.IsNotExist(statErr) {
		t.Fatalf("restore workspace remained after failure: %v", statErr)
	}

	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateMemberInstallFailureStopsBeforeStart(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "cp -a " + RestoreStagingDir + "/member /var/lib/etcd/member"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "cp -a")
	requireNoInvocation(t, probe, testSystemctlStart)
	requireNoInvocation(t, probe, testHealthz)

	if report.Applied {
		t.Fatalf("failed member install reported applied: %+v", report)
	}

	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateLeavesNoMemberWhenEtcdutlWritesNothing(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.skipMember = true

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "left no member")
	requireNoInvocation(t, probe, "cp -a "+RestoreStagingDir+"/member")
	requireNoInvocation(t, probe, testSystemctlStart)

	if report.Applied {
		t.Fatalf("missing member restore reported applied: %+v", report)
	}

	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateKubeconfigFailureIsWarning(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "cat /etc/kubernetes/super-admin.conf"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Applied {
		t.Fatalf("report = %+v", report)
	}

	requireLineContains(t, report.Lines, "warning: could not write")
	requireLineContains(t, report.Lines, KindKubeconfigFile)

	if _, statErr := os.Stat(filepath.Join(directory, KindKubeconfigFile)); !os.IsNotExist(statErr) {
		t.Fatalf("kubeconfig written despite failure: %v", statErr)
	}

	assertOneRestoreRecord(t, directory, RestorePathKindRecreate.Display())
}

func TestKindRecreateAPIFailureReturnsErrorAfterApplied(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = testHealthz

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, testHealthz)

	if !report.Applied {
		t.Fatalf("report after wait failure = %+v", report)
	}

	requireNoInvocation(t, probe, "cat /etc/kubernetes/super-admin.conf")
	assertNoRestoreRecord(t, directory)
}

func TestKindRecreateHealthFailureIsWarning(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "sh -c nsenter"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	requireLineContains(t, report.Lines, "warning: the restored etcd did not report healthy yet")
	assertOneRestoreRecord(t, directory, RestorePathKindRecreate.Display())
}

func TestWriteKubeconfigRejectsSymlinkDestination(t *testing.T) {
	probe := newProbe()
	outside := filepath.Join(t.TempDir(), "outside")
	writeTestFile(t, outside, "keep")
	destination := filepath.Join(t.TempDir(), KindKubeconfigFile)

	if err := os.Symlink(outside, destination); err != nil {
		t.Fatal(err)
	}

	err := WriteKubeconfig(
		context.Background(),
		testNode,
		testRecreatedIP,
		destination,
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "symlink")

	content, err := os.ReadFile(outside)
	if err != nil || string(content) != "keep" {
		t.Fatalf("symlink target changed: %q, %v", content, err)
	}
}

func TestWaitForAPIUsesTimeoutPlusGraceAndTrimsOutput(t *testing.T) {
	probe := newProbe()
	probe.readyOutput = "ok\n"
	tools := testTools().WithTimeout(time.Second)

	output, err := WaitForAPI(context.Background(), probe, tools, 30)
	if err != nil {
		t.Fatal(err)
	}

	if output != "ok" {
		t.Fatalf("WaitForAPI output = %q", output)
	}

	if len(probe.options) != 1 || probe.options[0].Timeout != 90*time.Second {
		t.Fatalf("WaitForAPI options = %+v", probe.options)
	}

	requireInvocation(t, probe, `while [ "$i" -lt 6 ]`)
}

func TestWaitForAPIReportsRunnerFailureAndMissingRunner(t *testing.T) {
	probe := newProbe()
	probe.failOn = testHealthz
	tools := testTools()

	_, err := WaitForAPI(context.Background(), probe, tools, 30)
	requireErrorContains(t, err, testHealthz)

	_, err = WaitForAPI(context.Background(), nil, tools, 30)
	requireErrorContains(t, err, "missing command runner")
}
