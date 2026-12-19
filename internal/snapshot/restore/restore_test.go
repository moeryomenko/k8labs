package restore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

func TestCheckVerifiesWithoutChangingHost(t *testing.T) {
	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testID, true)
	linkCurrent(t, fixture.layout, testID)

	probe := newProbe()

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathCheck},
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Verified || report.Applied ||
		report.Path != RestorePathCheck.Display() || report.Snapshot != testID {
		t.Fatalf("report = %+v", report)
	}

	requireLineContains(t, report.Lines, "revision 520")
	requireLineExact(t, report.Lines, "snapshot "+testID+" verified: 5 file(s)")
	requireLineExact(
		t,
		report.Lines,
		"the Kind control-plane PKI archive "+testKindPKI+
			" (11 bytes, taken on "+testArchivedIP+") restores the identity the keyspace was written with",
	)

	if len(probe.lines()) != 0 {
		t.Fatalf("check ran commands: %#v", probe.lines())
	}

	if report.Problems == nil || len(report.Problems) != 0 {
		t.Fatalf("problems = %#v", report.Problems)
	}
}

func TestCheckWorksWithoutDiscoveredNode(t *testing.T) {
	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	tools := testTools().WithNode("")

	report, err := fixture.manager().Restore(
		context.Background(),
		testID,
		RestoreOptions{Path: RestorePathCheck},
		probe,
		tools,
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Verified || report.Applied {
		t.Fatalf("report = %+v", report)
	}
}

func TestCheckWarnsAboutSnapshotWithoutPKIArchive(t *testing.T) {
	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testID, false)

	probe := newProbe()

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathCheck},
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	requireLineExact(t, report.Lines, KindRecreateLimitation)

	if len(probe.lines()) != 0 {
		t.Fatalf("check ran commands: %#v", probe.lines())
	}
}

func TestDamagedSnapshotRejectedBeforeAnythingIsTouched(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)
	writeTestFile(t, filepath.Join(directory, testEtcdDB), "worm food")

	probe := newProbe()
	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	requireErrorContains(t, err, testFailedVerification, testEtcdDB)
	requireLineContains(t, report.Problems, "SHA-256 does not match metadata")

	if len(probe.lines()) != 0 {
		t.Fatalf("damaged snapshot ran commands: %#v", probe.lines())
	}
}

func TestDamagedPKIArchiveRejectedBeforeAnythingIsTouched(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)
	writeTestFile(t, filepath.Join(directory, testKindPKI), "truncated")

	probe := newProbe()
	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathKindRecreate},
		probe,
		testTools(),
	)
	requireErrorContains(t, err, testFailedVerification, testKindPKI)

	if len(probe.lines()) != 0 {
		t.Fatalf("damaged archive ran commands: %#v", probe.lines())
	}
}

func TestDamagedPKIArchiveRejectedForEtcdPath(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)
	writeTestFile(t, filepath.Join(directory, testKindPKI), "truncated")

	probe := newProbe()
	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	requireErrorContains(t, err, testFailedVerification, testKindPKI)

	if len(probe.lines()) != 0 {
		t.Fatalf("damaged archive ran commands: %#v", probe.lines())
	}
}

func TestVerifyReportsEverySnapshot(t *testing.T) {
	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testID, true)

	reports, err := fixture.manager().Verify("")
	if err != nil {
		t.Fatal(err)
	}

	if len(reports) != 1 || !reports[0].Verified || reports[0].Snapshot != testID ||
		reports[0].Path != "check" {
		t.Fatalf("reports = %+v", reports)
	}

	requireLineExact(t, reports[0].Lines, "complete: 5 file(s), verified")

	reports, err = fixture.manager().Verify(testID)
	if err != nil || len(reports) != 1 || reports[0].Snapshot != testID {
		t.Fatalf("Verify(id) = %+v, %v", reports, err)
	}
}

func TestVerifyDamagedSnapshotReportsProblems(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)
	writeTestFile(t, filepath.Join(directory, testEtcdDB), "worm food")

	reports, err := fixture.manager().Verify(testID)
	if err != nil {
		t.Fatal(err)
	}

	if len(reports) != 1 || reports[0].Verified {
		t.Fatalf("reports = %+v", reports)
	}

	requireLineContains(t, reports[0].Problems, testEtcdDB)
	requireLineExact(t, reports[0].Lines, "complete: 5 file(s), damaged")
}

func TestVerifyReportsAllSnapshotsIncludingDamagedAndMalformed(t *testing.T) {
	fixture := newTestFixture(t)
	damaged, _ := writeSnapshot(t, fixture.layout, testID, true)
	writeTestFile(t, filepath.Join(damaged, testEtcdDB), "worm food")
	malformed, _ := writeSnapshot(t, fixture.layout, testSecondID, true)
	replaceMetadata(t, malformed, `"schema_version": 2`, `"schema_version": 99`)

	reports, err := fixture.manager().Verify("")
	if err != nil {
		t.Fatal(err)
	}

	if len(reports) != 2 {
		t.Fatalf("reports = %+v", reports)
	}

	if reports[0].Snapshot != testID || reports[0].Verified {
		t.Fatalf("damaged report = %+v", reports[0])
	}

	requireLineContains(t, reports[0].Problems, testEtcdDB)

	if reports[1].Snapshot != testSecondID || reports[1].Verified {
		t.Fatalf("malformed report = %+v", reports[1])
	}

	requireLineContains(t, reports[1].Problems, "invalid snapshot metadata")
	requireLineContains(t, reports[1].Problems, "schema_version 99")
}

func TestVerifyMissingSnapshotAndInvalidID(t *testing.T) {
	fixture := newTestFixture(t)

	_, err := fixture.manager().Verify(testID)
	requireErrorContains(t, err, "does not exist")

	_, err = fixture.manager().Verify("../escape")
	requireErrorContains(t, err, "is not a snapshot id")
}

func TestRestoreIntoRunningPlaneRunsDocumentedSteps(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)
	linkCurrent(t, fixture.layout, testID)

	probe := newProbe()

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Applied || report.Path != RestorePathEtcd.Display() || !report.Verified {
		t.Fatalf("report = %+v", report)
	}

	assertEtcdCommands(t, probe, directory)
	requireLineExact(t, report.Lines, PostRestoreEtcdNote)
	requireLineContains(t, report.Lines, "member.previous")
}

func assertEtcdCommands(t *testing.T, probe *probeRunner, directory string) {
	t.Helper()

	container := requireInvocation(t, probe, "crictl ps -q --name etcd")
	if !strings.HasPrefix(container, testPodman+" exec "+testNode+" crictl ps") {
		t.Fatalf("container lookup = %q", container)
	}

	requireOrder(t, probe, "crictl ps -q --name etcd", "crictl inspect "+testEtcdContainer)

	copyLine := requireInvocation(t, probe, RestoreSnapshotPath)
	if !strings.Contains(copyLine, "podman cp ") || !strings.HasSuffix(copyLine, ">/dev/null") {
		t.Fatalf("snapshot copy line = %q", copyLine)
	}

	if !strings.Contains(copyLine, filepath.Join(directory, testEtcdDB)) {
		t.Fatalf("snapshot copy source missing from %q", copyLine)
	}

	restore := requireInvocation(t, probe, "/usr/local/bin/etcdutl snapshot restore")

	for _, expected := range []string{
		"--data-dir " + RestoreStagingDir,
		"--name " + testMember,
		"--initial-cluster " + testMember + "=" + testPeerURL,
		"--initial-advertise-peer-urls " + testPeerURL,
		"--initial-cluster-token " + RestoreClusterToken,
		"test -f " + RestoreStagingDir + "/member/snap/db",
	} {
		if !strings.Contains(restore, expected) {
			t.Fatalf("restore script %q lacks %q", restore, expected)
		}
	}

	swap := requireInvocation(t, probe, "pkill -9 -x etcd")
	if !strings.Contains(swap, "mv /var/lib/etcd/member "+PreviousMember) {
		t.Fatalf("swap script = %q", swap)
	}

	if !strings.Contains(swap, "cp -a "+RestoreStagingDir+"/member /var/lib/etcd/member") {
		t.Fatalf("swap script does not install restored member: %q", swap)
	}

	requireOrder(t, probe, "snapshot restore", "pkill -9 -x etcd")

	for _, manifest := range ControlPlaneManifests() {
		if !strings.Contains(
			requireInvocation(t, probe, "rm -f /etc/kubernetes/manifests/"+manifest),
			"mv /tmp/"+manifest+".k8labs /etc/kubernetes/manifests/"+manifest,
		) {
			t.Fatalf("restart script for %s improperly formed", manifest)
		}

		requireOrder(t, probe, "pkill -9 -x etcd", "rm -f /etc/kubernetes/manifests/"+manifest)
	}
}

func requireOrder(t *testing.T, probe *probeRunner, first, second string) {
	t.Helper()

	if invocationIndex(t, probe, first) >= invocationIndex(t, probe, second) {
		t.Fatalf("%q did not run before %q: %#v", first, second, probe.lines())
	}
}

func TestRestoreRecordsRestoreInMetadata(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	if _, err := fixture.manager().Restore(
		context.Background(),
		testID,
		DefaultOptions(),
		probe,
		testTools(),
	); err != nil {
		t.Fatal(err)
	}

	metadata, err := create.ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	if len(metadata.Restores) != 1 {
		t.Fatalf("restores = %+v", metadata.Restores)
	}

	record := metadata.Restores[0]
	if record.Mode != "etcd" || !record.Succeeded || record.RestoredAt == 0 {
		t.Fatalf("record = %+v", record)
	}

	if !strings.Contains(record.Detail, "verified: 5 file(s)") ||
		!strings.Contains(record.Detail, PostRestoreEtcdNote) {
		t.Fatalf("detail = %q", record.Detail)
	}

	if metadata.KindPKI == nil || metadata.KindPKI.SHA256 == "" {
		t.Fatalf("restore rewrite lost PKI record: %+v", metadata.KindPKI)
	}

	reports, err := fixture.manager().Verify(testID)
	if err != nil || len(reports) != 1 || !reports[0].Verified {
		t.Fatalf("verify after restore = %+v, %v", reports, err)
	}
}

func TestFailingEtcdRestoreDoesNotSwapMember(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = testEtcdMember

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	requireErrorContains(t, err, testRestorePath)
	requireNoInvocation(t, probe, "pkill -9 -x etcd")
	requireNoInvocation(t, probe, "rm -f /etc/kubernetes/manifests/")

	if report.Applied {
		t.Fatalf("failed restore reported applied: %+v", report)
	}

	assertNoRestoreRecord(t, directory)
}

func TestMissingEtcdContainerIsReported(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.etcdContainer = ""

	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "no etcd container", "management plane must exist")
	requireNoInvocation(t, probe, "crictl inspect")
	assertNoRestoreRecord(t, directory)
}

func TestMissingEtcdPIDIsReported(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.etcdInspect = "no pid here"

	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "could not read the etcd host pid")
	requireNoInvocation(t, probe, RestoreSnapshotPath)
	requireNoInvocation(t, probe, testEtcdMember)
	assertNoRestoreRecord(t, directory)
}

func TestCopyFailureStopsBeforeRestoreAndSwap(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "podman cp "

	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "podman cp")
	requireNoInvocation(t, probe, testEtcdMember)
	requireNoInvocation(t, probe, "pkill -9 -x etcd")
	assertNoRestoreRecord(t, directory)
}

func TestSwapFailureStopsBeforeRestart(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "pkill -9 -x etcd"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "pkill -9 -x etcd")
	requireNoInvocation(t, probe, "rm -f /etc/kubernetes/manifests/")

	swapIndex := invocationIndex(t, probe, "pkill -9 -x etcd")
	if len(probe.lines()) != swapIndex+1 {
		t.Fatalf("commands ran after failed swap: %#v", probe.lines())
	}

	if report.Applied {
		t.Fatalf("failed swap reported applied: %+v", report)
	}

	assertNoRestoreRecord(t, directory)
}

func TestRestartFailureIsWarningAndContinues(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "rm -f /etc/kubernetes/manifests/kube-apiserver.yaml"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Applied {
		t.Fatalf("report = %+v", report)
	}

	requireLineContains(t, report.Lines, "warning: restarting kube-apiserver.yaml failed")
	assertOneRestoreRecord(t, directory, RestorePathEtcd.Display())
}

func TestHealthWarningDoesNotAbortRestore(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	probe.failOn = "sh -c nsenter"

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Applied {
		t.Fatalf("report = %+v", report)
	}

	requireLineContains(t, report.Lines, "warning: the restored etcd did not report healthy")
	assertOneRestoreRecord(t, directory, RestorePathEtcd.Display())
}

func TestRestoreEtcdWithoutPKIArchiveStillWorks(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, false)

	probe := newProbe()

	report, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools(),
	)
	if err != nil {
		t.Fatal(err)
	}

	if !report.Applied || report.Path != RestorePathEtcd.Display() {
		t.Fatalf("report = %+v", report)
	}

	assertOneRestoreRecord(t, directory, RestorePathEtcd.Display())
}

func TestRestoreRequiresDiscoveredNode(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	probe := newProbe()
	_, err := fixture.manager().Restore(
		context.Background(),
		"",
		DefaultOptions(),
		probe,
		testTools().WithNode(""),
	)
	requireErrorContains(t, err, "has not been discovered", "DiscoverNode")

	if len(probe.lines()) != 0 {
		t.Fatalf("missing node ran commands: %#v", probe.lines())
	}

	assertNoRestoreRecord(t, directory)
}

func TestRestoreCancellationStopsBeforeEffects(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	probe := newProbe()

	_, err := fixture.manager().Restore(ctx, "", DefaultOptions(), probe, testTools())
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation error = %v", err)
	}

	if len(probe.lines()) != 0 {
		t.Fatalf("canceled restore ran commands: %#v", probe.lines())
	}

	assertNoRestoreRecord(t, directory)
}

func TestRestoreRejectsMalformedMetadata(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, directory string)
		want   []string
	}{
		{
			name: "unknown field",
			mutate: func(t *testing.T, directory string) {
				replaceMetadata(t, directory, `"schema_version": 2,`, `"schema_version": 2, "unexpected": true,`)
			},
			want: []string{"invalid snapshot metadata", "unexpected"},
		},
		{
			name: "unsupported schema",
			mutate: func(t *testing.T, directory string) {
				replaceMetadata(t, directory, `"schema_version": 2`, `"schema_version": 99`)
			},
			want: []string{"invalid snapshot metadata", "schema_version 99"},
		},
		{
			name: "trailing JSON",
			mutate: func(t *testing.T, directory string) {
				path := filepath.Join(directory, create.MetadataFile)

				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}

				writeTestFile(t, path, string(data)+"{}\n")
			},
			want: []string{"trailing JSON"},
		},
		{
			name: "failed status",
			mutate: func(t *testing.T, directory string) {
				replaceMetadata(t, directory, `"status": "complete"`, `"status": "failed"`)
			},
			want: []string{"marked failed and cannot be restored"},
		},
		{
			name: "missing metadata",
			mutate: func(t *testing.T, directory string) {
				if err := os.Remove(filepath.Join(directory, create.MetadataFile)); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"metadata.json"},
		},
		{
			name: "metadata is a directory",
			mutate: func(t *testing.T, directory string) {
				path := filepath.Join(directory, create.MetadataFile)
				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}

				if err := os.Mkdir(path, 0o700); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"not a regular file"},
		},
		{
			name: "metadata symlink",
			mutate: func(t *testing.T, directory string) {
				path := filepath.Join(directory, create.MetadataFile)

				content, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}

				outside := filepath.Join(t.TempDir(), "metadata.json")
				writeTestFile(t, outside, string(content))

				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{"symlink"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTestFixture(t)
			directory, _ := writeSnapshot(t, fixture.layout, testID, true)
			test.mutate(t, directory)

			probe := newProbe()
			_, err := fixture.manager().Restore(
				context.Background(),
				testID,
				DefaultOptions(),
				probe,
				testTools(),
			)
			requireErrorContains(t, err, test.want...)

			if len(probe.lines()) != 0 {
				t.Fatalf("malformed metadata ran commands: %#v", probe.lines())
			}
		})
	}
}

func TestRestoreRefusesSymlinkedSnapshotDirectory(t *testing.T) {
	fixture := newTestFixture(t)
	directory, _ := writeSnapshot(t, fixture.layout, testID, true)

	outside := filepath.Join(t.TempDir(), "snapshot")
	if err := os.Rename(directory, outside); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(outside, directory); err != nil {
		t.Fatal(err)
	}

	probe := newProbe()
	_, err := fixture.manager().Restore(
		context.Background(),
		testID,
		DefaultOptions(),
		probe,
		testTools(),
	)
	requireErrorContains(t, err, "is not a real directory")

	if len(probe.lines()) != 0 {
		t.Fatalf("symlinked snapshot ran commands: %#v", probe.lines())
	}

	if _, err := fixture.manager().Verify(testID); err == nil {
		t.Fatal("Verify accepted symlinked snapshot directory")
	}
}

func TestRestoreRejectsMissingUnrecordedAndSymlinkedFiles(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, directory string)
		want   []string
	}{
		{
			name: "missing recorded file",
			mutate: func(t *testing.T, directory string) {
				if err := os.Remove(filepath.Join(directory, testCAPIStateFile)); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{testFailedVerification, testCAPIStateFile, testRecordedUnreadable},
		},
		{
			name: "unrecorded required input",
			mutate: func(t *testing.T, directory string) {
				metadata, err := create.ReadMetadata(directory)
				if err != nil {
					t.Fatal(err)
				}

				files := make([]create.SnapshotFile, 0, len(metadata.Files))

				for _, file := range metadata.Files {
					if file.Name != testKindConfigFile {
						files = append(files, file)
					}
				}

				metadata.Files = files
				if err := metadata.Write(directory); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{testFailedVerification, testKindConfigFile, testRequiredNotRecorded},
		},
		{
			name: "symlinked file",
			mutate: func(t *testing.T, directory string) {
				path := filepath.Join(directory, testEtcdDB)
				outside := filepath.Join(t.TempDir(), testEtcdDB)
				writeTestFile(t, outside, testEtcdContent)

				if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}

				if err := os.Symlink(outside, path); err != nil {
					t.Fatal(err)
				}
			},
			want: []string{testFailedVerification, testEtcdDB, testRecordedUnreadable},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fixture := newTestFixture(t)
			directory, _ := writeSnapshot(t, fixture.layout, testID, true)
			test.mutate(t, directory)

			probe := newProbe()
			_, err := fixture.manager().Restore(
				context.Background(),
				testID,
				DefaultOptions(),
				probe,
				testTools(),
			)
			requireErrorContains(t, err, test.want...)

			if len(probe.lines()) != 0 {
				t.Fatalf("damaged files ran commands: %#v", probe.lines())
			}
		})
	}
}

func replaceMetadata(t *testing.T, directory, old, replacement string) {
	t.Helper()

	path := filepath.Join(directory, create.MetadataFile)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	mutated := strings.Replace(string(data), old, replacement, 1)
	if mutated == string(data) {
		t.Fatalf("metadata does not contain %q", old)
	}

	writeTestFile(t, path, mutated)
}

func assertNoRestoreRecord(t *testing.T, directory string) {
	t.Helper()

	metadata, err := create.ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	if len(metadata.Restores) != 0 {
		t.Fatalf("restores recorded after failure: %+v", metadata.Restores)
	}
}

func assertOneRestoreRecord(t *testing.T, directory, mode string) {
	t.Helper()

	metadata, err := create.ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	if len(metadata.Restores) != 1 || metadata.Restores[0].Mode != mode ||
		!metadata.Restores[0].Succeeded {
		t.Fatalf("restores = %+v", metadata.Restores)
	}
}
