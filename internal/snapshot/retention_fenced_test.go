package snapshot

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/ownership"
)

func writeRetentionSnapshot(t *testing.T, store, cluster, id string, dependencies []map[string]any) string {
	t.Helper()

	dir := filepath.Join(store, cluster, "snapshots", id)
	journal := `{"schema_version":1,"snapshot":"` + id + `","cluster":"` + cluster +
		`","pid":1,"started_at":1,"updated_at":2,"phase":"complete","last_completed":"completed","current":"completed","steps":{},"error":null}`
	files := []struct{ name, content string }{
		{testEtcdFile, "example"}, {testKindFile, "kind: Cluster\n"}, {testCAPIFile, "{}"}, {testJournalFile, journal},
	}

	records := make([]map[string]any, 0, len(files))
	for _, file := range files {
		writeSnapshotTestFile(t, filepath.Join(dir, file.name), []byte(file.content))
		sum := sha256.Sum256([]byte(file.content))
		records = append(records, map[string]any{
			nameKey: file.name, sizeKey: len(file.content), sha256Key: hex.EncodeToString(sum[:]),
		})
	}

	metadata := map[string]any{
		testKeySchema: 2, testKeyID: id, testKeyCluster: cluster, testKeyKindCluster: fieldKind,
		testKeyCreatedAt: 1, testKeyStatus: statusComplete, testKeyToolVersion: testValueTest,
		testKeyPaths: map[string]string{
			etcdKey: testEtcdFile, testKeyKindConfig: testKindFile,
			testKeyCAPIState: testCAPIFile, journalName: testJournalFile,
		},
		etcdKey: map[string]any{
			fileKey: testEtcdFile, testKeyMember: "m", testKeyPeerURL: "p", testKeyEndpoint: "e",
			testKeyRevision: 1, testKeyKeys: 1, sizeKey: 1, testKeyServerVersion: "v",
		},
		fieldKind: map[string]any{
			nameKey: fieldKind, testKeyNode: testKeyNode, testKeyConfigFile: testKindFile, testKeyConfigSHA: "x",
		},
		testKeyFiles: records,
	}
	if dependencies != nil {
		metadata[testKeyDependencies] = dependencies
	}

	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}

	writeSnapshotTestFile(t, filepath.Join(dir, "metadata.json"), encoded)

	return dir
}

func retentionRequestFor(store, cluster string) (RetentionRequest, ownership.Identity) {
	owner := ownership.Identity{Installation: "i", Network: "n", ClusterUID: "c", OwnerUID: "o", Generation: 1}

	return RetentionRequest{
		Store:        store,
		LeaseDir:     filepath.Join(store, "locks"),
		Cluster:      cluster,
		Keep:         1,
		Owner:        owner,
		ObserveOwner: func(context.Context) (ownership.Identity, error) { return owner, nil },
		Fence:        func(context.Context) error { return nil },
		ObservePinned: func(context.Context) ([]string, error) {
			return nil, nil
		},
	}, owner
}

func TestRetentionProtectsCurrentPinnedAndDependencies(t *testing.T) {
	store := t.TempDir()
	cluster := "c"

	if err := os.MkdirAll(filepath.Join(store, "locks"), 0o700); err != nil {
		t.Fatal(err)
	}

	oldID, midID, newID := fixtureSnapshotID, testSnapshotIDNext, "2026-10-15T12-00-02Z"
	writeRetentionSnapshot(t, store, cluster, oldID, nil)
	writeRetentionSnapshot(t, store, cluster, midID, nil)
	writeRetentionSnapshot(t, store, cluster, newID, nil)
	req, _ := retentionRequestFor(store, cluster)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	candidates, err := PlanRetention(ctx, req)
	if err != nil || len(candidates) != 2 || candidates[0] != midID || candidates[1] != oldID {
		t.Fatalf("candidates=%v err=%v", candidates, err)
	}

	writeRetentionSnapshot(t, store, cluster, midID, []map[string]any{
		{testKeyMachine: "md-1", testKeyOverlay: "overlay/md-1.qcow2", testKeySnapshot: oldID},
	})

	candidates, err = PlanRetention(ctx, req)
	if err != nil || len(candidates) != 1 || candidates[0] != midID {
		t.Fatalf("dependency protection candidates=%v err=%v", candidates, err)
	}

	if err = os.Symlink("snapshots/"+oldID, filepath.Join(store, cluster, "current")); err != nil {
		t.Fatal(err)
	}

	candidates, err = PlanRetention(ctx, req)
	if err != nil || len(candidates) != 1 || candidates[0] != midID {
		t.Fatalf("current protection candidates=%v err=%v", candidates, err)
	}

	req.ObservePinned = func(context.Context) ([]string, error) { return []string{oldID}, nil }

	candidates, err = PlanRetention(ctx, req)
	if err != nil || len(candidates) != 1 || candidates[0] != midID {
		t.Fatalf("dependency/pin protection candidates=%v err=%v", candidates, err)
	}

	req.ObservePinned = func(context.Context) ([]string, error) { return []string{"missing-snapshot"}, nil }
	if _, err = PlanRetention(ctx, req); err == nil {
		t.Fatal("unknown pinned snapshot accepted")
	}

	for _, id := range []string{oldID, midID, newID} {
		if _, err = os.Stat(filepath.Join(store, cluster, "snapshots", id)); err != nil {
			t.Fatalf("planner mutated snapshot %s: %v", id, err)
		}
	}
}

func TestRetentionRejectsIncompleteJournalMarkerAndDamagedSnapshot(t *testing.T) {
	store := t.TempDir()
	cluster := "c"

	if err := os.MkdirAll(filepath.Join(store, "locks"), 0o700); err != nil {
		t.Fatal(err)
	}

	id := fixtureSnapshotID
	dir := writeRetentionSnapshot(t, store, cluster, id, nil)
	req, _ := retentionRequestFor(store, cluster)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := rewriteRetentionJournal(t, dir, "complete", "metadata"); err != nil {
		t.Fatal(err)
	}

	if _, err := PlanRetention(ctx, req); err == nil {
		t.Fatal("journal without completed marker accepted")
	}

	if _, err := os.Stat(dir); err != nil {
		t.Fatalf("failed plan removed snapshot: %v", err)
	}

	if err := rewriteRetentionJournal(t, dir, "running", testValueCompleted); err != nil {
		t.Fatal(err)
	}

	if _, err := PlanRetention(ctx, req); err == nil {
		t.Fatal("running journal accepted")
	}

	if err := os.WriteFile(filepath.Join(dir, testEtcdFile), []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := PlanRetention(ctx, req); err == nil {
		t.Fatal("tampered snapshot accepted")
	}

	req.Fence = func(context.Context) error { return errors.New("fence failed") }
	if _, err := PlanRetention(ctx, req); err == nil {
		t.Fatal("failed fence accepted")
	}
}

func TestPruneRetentionRemovesOnlyUnreferencedSnapshot(t *testing.T) {
	store := t.TempDir()
	cluster := "c"

	req, _ := retentionRequestFor(store, cluster)
	if err := os.Mkdir(req.LeaseDir, 0o700); err != nil {
		t.Fatal(err)
	}

	older := writeRetentionSnapshot(t, store, cluster, fixtureSnapshotID, nil)
	writeRetentionSnapshot(t, store, cluster, testSnapshotIDNext, nil)

	link := filepath.Join(store, cluster, "current")
	if err := os.Symlink(filepath.Join("snapshots", testSnapshotIDNext), link); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()

	removed, err := PruneRetention(ctx, req)
	if err != nil || len(removed) != 1 || removed[0] != fixtureSnapshotID {
		t.Fatalf("pruned=%v err=%v", removed, err)
	}

	if _, err := os.Lstat(older); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("pruned snapshot remains: %v", err)
	}

	if err := VerifySnapshot(store, cluster, testSnapshotIDNext); err != nil {
		t.Fatal(err)
	}
}

func rewriteRetentionJournal(t *testing.T, dir, phase, lastCompleted string) error {
	t.Helper()

	journalPath := filepath.Join(dir, testJournalFile)

	data, err := os.ReadFile(journalPath)
	if err != nil {
		return err
	}

	var journal map[string]any
	if err := json.Unmarshal(data, &journal); err != nil {
		return err
	}

	journal["phase"] = phase
	journal["last_completed"] = lastCompleted

	data, err = json.Marshal(journal)
	if err != nil {
		return err
	}

	if err := os.WriteFile(journalPath, data, 0o600); err != nil {
		return err
	}

	metadataPath := filepath.Join(dir, "metadata.json")

	metadataData, err := os.ReadFile(metadataPath)
	if err != nil {
		return err
	}

	var metadata map[string]any
	if err := json.Unmarshal(metadataData, &metadata); err != nil {
		return err
	}

	records, ok := metadata[testKeyFiles].([]any)
	if !ok {
		return errors.New("metadata files missing")
	}

	sum := sha256.Sum256(data)

	for _, item := range records {
		record, ok := item.(map[string]any)
		if !ok || record[nameKey] != testJournalFile {
			continue
		}

		record[sizeKey] = len(data)
		record[sha256Key] = hex.EncodeToString(sum[:])

		metadataData, err = json.Marshal(metadata)
		if err != nil {
			return err
		}

		return os.WriteFile(metadataPath, metadataData, 0o600)
	}

	return errors.New("journal record missing")
}

func TestRetentionRejectsConflictingOrMissingDirectories(t *testing.T) {
	store := t.TempDir()
	cluster := "c"

	if err := os.MkdirAll(filepath.Join(store, "locks"), 0o700); err != nil {
		t.Fatal(err)
	}

	writeRetentionSnapshot(t, store, cluster, fixtureSnapshotID, nil)
	req, _ := retentionRequestFor(store, cluster)

	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()

	if err := os.Symlink("snapshots", filepath.Join(store, cluster, "snapshots-link")); err != nil {
		t.Fatal(err)
	}

	req.Cluster = "."
	if _, err := PlanRetention(ctx, req); err == nil || !strings.Contains(err.Error(), "invalid cluster") {
		t.Fatalf("invalid cluster accepted: %v", err)
	}
}
