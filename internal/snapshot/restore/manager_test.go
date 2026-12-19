package restore

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

func TestRemoveAllRemovesEverySnapshotAndCurrentLink(t *testing.T) {
	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testID, true)
	linkCurrent(t, fixture.layout, testID)

	manager := fixture.manager()

	removed, err := manager.RemoveAll()
	if err != nil {
		t.Fatal(err)
	}

	if !equalStrings(removed, []string{testID}) {
		t.Fatalf("removed = %#v", removed)
	}

	ids, err := manager.IDs()
	if err != nil || len(ids) != 0 {
		t.Fatalf("IDs after removal = %#v, %v", ids, err)
	}

	if current, ok := manager.CurrentID(); ok || current != "" {
		t.Fatalf("CurrentID after removal = %q, %v", current, ok)
	}

	if _, statErr := os.Lstat(fixture.layout.CurrentLink()); !os.IsNotExist(statErr) {
		t.Fatalf("current link still exists: %v", statErr)
	}

	if _, statErr := os.Stat(fixture.layout.SnapshotDir(testID)); !os.IsNotExist(statErr) {
		t.Fatalf("snapshot directory still exists: %v", statErr)
	}

	removed, err = manager.RemoveAll()
	if err != nil || len(removed) != 0 || removed == nil {
		t.Fatalf("second RemoveAll = %#v, %v", removed, err)
	}
}

func TestRemoveAllReturnsSortedSnapshotIDs(t *testing.T) {
	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testSecondID, true)
	writeSnapshot(t, fixture.layout, testID, true)
	linkCurrent(t, fixture.layout, testSecondID)

	removed, err := fixture.manager().RemoveAll()
	if err != nil {
		t.Fatal(err)
	}

	if !equalStrings(removed, []string{testID, testSecondID}) {
		t.Fatalf("removed = %#v", removed)
	}
}

func TestIDsSkipInvalidEntriesAndMissingDirectoryIsEmpty(t *testing.T) {
	emptyLayout := create.NewSnapshotLayout(t.TempDir(), testCluster)

	ids, err := ListIDs(emptyLayout)
	if err != nil || len(ids) != 0 || ids == nil {
		t.Fatalf("ListIDs(empty) = %#v, %v", ids, err)
	}

	if current, ok := CurrentSnapshotID(emptyLayout); ok || current != "" {
		t.Fatalf("CurrentSnapshotID(empty) = %q, %v", current, ok)
	}

	if removed, removeErr := RemoveAll(emptyLayout); removeErr != nil ||
		len(removed) != 0 || removed == nil {
		t.Fatalf("RemoveAll(empty) = %#v, %v", removed, removeErr)
	}

	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testID, true)
	writeTestFile(t, filepath.Join(fixture.layout.SnapshotsDir(), testSecondID), "not a directory")
	writeTestFile(t, filepath.Join(fixture.layout.SnapshotsDir(), "not-a-snapshot"), "stray")

	ids, err = fixture.manager().IDs()
	if err != nil || !equalStrings(ids, []string{testID}) {
		t.Fatalf("IDs = %#v, %v", ids, err)
	}
}

func TestRemoveAllDoesNotFollowSnapshotSymlink(t *testing.T) {
	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testID, true)

	outside := t.TempDir()
	marker := filepath.Join(outside, "marker")
	writeTestFile(t, marker, "keep")

	if err := os.Symlink(outside, fixture.layout.SnapshotDir(testSecondID)); err != nil {
		t.Fatal(err)
	}

	removed, err := fixture.manager().RemoveAll()
	if err != nil {
		t.Fatal(err)
	}

	if !equalStrings(removed, []string{testID}) {
		t.Fatalf("removed = %#v", removed)
	}

	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("symlink target was touched: %v", err)
	}
}

func TestRestoreSelectionUsesCurrentThenLatest(t *testing.T) {
	fixture := newTestFixture(t)
	manager := fixture.manager()

	_, err := manager.Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathCheck},
		newProbe(),
		testTools(),
	)
	requireErrorContains(t, err, "there is no snapshot to restore")

	writeSnapshot(t, fixture.layout, testID, true)
	writeSnapshot(t, fixture.layout, testSecondID, true)
	linkCurrent(t, fixture.layout, testID)

	report, err := manager.Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathCheck},
		newProbe(),
		testTools(),
	)
	if err != nil || report.Snapshot != testID {
		t.Fatalf("current restore = %+v, %v", report, err)
	}

	if err := os.Remove(fixture.layout.CurrentLink()); err != nil {
		t.Fatal(err)
	}

	report, err = manager.Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePathCheck},
		newProbe(),
		testTools(),
	)
	if err != nil || report.Snapshot != testSecondID {
		t.Fatalf("latest restore = %+v, %v", report, err)
	}

	report, err = manager.Restore(
		context.Background(),
		testID,
		RestoreOptions{Path: RestorePathCheck},
		newProbe(),
		testTools(),
	)
	if err != nil || report.Snapshot != testID {
		t.Fatalf("explicit restore = %+v, %v", report, err)
	}
}

func TestRestoreRejectsMissingAndInvalidSnapshotIDs(t *testing.T) {
	fixture := newTestFixture(t)
	manager := fixture.manager()

	_, err := manager.Restore(
		context.Background(),
		testID,
		DefaultOptions(),
		newProbe(),
		testTools(),
	)
	requireErrorContains(t, err, "does not exist under", fixture.layout.SnapshotsDir())

	for _, id := range []string{"not-an-id", "../escape"} {
		_, err = manager.Restore(
			context.Background(),
			id,
			DefaultOptions(),
			newProbe(),
			testTools(),
		)
		requireErrorContains(t, err, "is not a snapshot id")
	}

	_, err = manager.Restore(
		context.Background(),
		"",
		RestoreOptions{Path: RestorePath("bogus")},
		newProbe(),
		testTools(),
	)
	requireErrorContains(t, err, "invalid restore path")
}

func TestPrepareRecreateWritesKindConfig(t *testing.T) {
	fixture := newTestFixture(t)
	writeSnapshot(t, fixture.layout, testID, true)

	path, err := fixture.manager().PrepareRecreate(testID)
	if err != nil {
		t.Fatal(err)
	}

	wantPath := filepath.Join(fixture.layout.OverlayDir(), "kind-restore.yaml")
	if path != wantPath {
		t.Fatalf("PrepareRecreate path = %q, want %q", path, wantPath)
	}

	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	work := filepath.Join(fixture.layout.OverlayDir(), "recreate")
	if string(content) != RecreateKindConfig(work) {
		t.Fatalf("kind config = %q, want %q", content, RecreateKindConfig(work))
	}

	info, err := os.Stat(work)
	if err != nil || !info.IsDir() {
		t.Fatalf("recreate workspace = %v, %v", info, err)
	}

	fileInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}

	if fileInfo.Mode().Perm() != 0o600 {
		t.Fatalf("kind config mode = %o, want 600", fileInfo.Mode().Perm())
	}

	if !strings.Contains(string(content), "hostPath: "+work) {
		t.Fatalf("kind config does not bind recreate workspace: %s", content)
	}
}

func TestPrepareRecreateRejectsMissingInvalidAndMalformedSnapshots(t *testing.T) {
	fixture := newTestFixture(t)
	manager := fixture.manager()

	_, err := manager.PrepareRecreate(testID)
	requireErrorContains(t, err, "does not exist")

	_, err = manager.PrepareRecreate("../escape")
	requireErrorContains(t, err, "is not a snapshot id")

	directory, _ := writeSnapshot(t, fixture.layout, testID, true)
	replaceMetadata(t, directory, `"schema_version": 2`, `"schema_version": 99`)

	_, err = manager.PrepareRecreate(testID)
	requireErrorContains(t, err, "invalid snapshot metadata", "schema_version 99")
}
