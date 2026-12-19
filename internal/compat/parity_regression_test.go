package compat

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/cache"
)

func TestCacheCLIReportsLegacyLockErrors(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	missing := filepath.Join(dir, "missing.yaml")
	cfg := writeCompatConfig(
		t,
		dir,
		"missing-config.yaml",
		strings.Replace(
			compatBaseConfig(t),
			"lock_file: versions.lock.yaml",
			"lock_file: "+missing,
			1,
		),
	)

	stdout, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
	if err == nil || err.Error() != "lock file error: failed to read "+missing || stdout != "" {
		t.Fatalf("missing lock: stdout=%q err=%v", stdout, err)
	}

	lockPath := filepath.Join(dir, "bad.yaml")
	if err = os.WriteFile(lockPath, []byte("schema_version: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cfg = writeCompatConfig(
		t,
		dir,
		"bad-config.yaml",
		strings.Replace(
			compatBaseConfig(t),
			"lock_file: versions.lock.yaml",
			"lock_file: "+lockPath,
			1,
		),
	)
	if _, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand); err == nil ||
		err.Error() != "lock file error: failed to parse "+lockPath {
		t.Fatalf("malformed lock error = %v", err)
	}

	invalid := strings.Replace(
		string(compatLockYAML("a", "files/a", []byte("artifact"))),
		"schema_version: 2",
		"schema_version: 1",
		1,
	)
	if err = os.WriteFile(lockPath, []byte(invalid), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand); err == nil ||
		!strings.HasPrefix(err.Error(), "lock file error: invalid "+lockPath+"\n  - ") {
		t.Fatalf("invalid lock error = %v", err)
	}
}

func TestCacheCLIVerifyArtifactProblemsMatchLegacy(t *testing.T) {
	fixture := newCompatCacheFixture(t, "a")
	cfg := fixture.config(t, "verify.yaml", fixture.root)

	inv, err := cache.ReadInventory(fixture.lock)
	if err != nil {
		t.Fatal(err)
	}

	if _, err = cache.PopulateContext(context.Background(), fixture.root, fixture.mirror, fixture.lock); err != nil {
		t.Fatal(err)
	}

	generation := inv.Directory(fixture.root)

	artifact := filepath.Join(generation, "files", "a")
	if err = os.Remove(artifact); err != nil {
		t.Fatal(err)
	}

	_, stderr, err := executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
	if err == nil || !strings.Contains(stderr, "ERROR: missing artifact: a (files/a)\n") ||
		!strings.Contains(err.Error(), generation) {
		t.Fatalf("missing artifact: stderr=%q err=%v", stderr, err)
	}

	if err = os.WriteFile(artifact, []byte("tampered"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, stderr, err = executeCompatCLI(quietFlag, configFlag, cfg, commandCache, verifyCommand)
	if err == nil || !strings.Contains(stderr, "ERROR: checksum mismatch: a (files/a)\n") {
		t.Fatalf("corrupt artifact: stderr=%q err=%v", stderr, err)
	}
}

func paritySnapshotConfig(t *testing.T, dir, store string) string {
	t.Helper()
	text := strings.Replace(
		compatBaseConfig(t),
		"snapshot_dir: ~/.local/state/k8labs/snapshots",
		"snapshot_dir: "+store,
		1,
	)

	return writeCompatConfig(t, dir, "snapshot-config.yaml", text)
}

func rewriteSnapshotMetadata(t *testing.T, dir string, change func(map[string]any)) {
	t.Helper()

	path := filepath.Join(dir, snapshotMetadata)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	var metadata map[string]any
	if err = json.Unmarshal(data, &metadata); err != nil {
		t.Fatal(err)
	}

	change(metadata)

	data, err = json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func recordSnapshotFile(t *testing.T, metadata map[string]any, name string, content []byte) {
	t.Helper()

	records, ok := metadata["files"].([]any)
	if !ok {
		t.Fatal("snapshot metadata files missing")
	}

	sum := sha256.Sum256(content)

	for _, item := range records {
		record, ok := item.(map[string]any)
		if !ok || record["name"] != name {
			continue
		}

		record["size"] = len(content)
		record["sha256"] = hex.EncodeToString(sum[:])

		return
	}

	t.Fatalf("snapshot record %s missing", name)
}

func TestSnapshotVerifyProblemsMatchLegacy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)

	snap := writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	if err := os.WriteFile(filepath.Join(snap, snapshotEtcdFile), []byte("corrupt"), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand)

	want := snapshotIDOne + ": DAMAGED\n  - etcd.db: SHA-256 does not match metadata\n"
	if err == nil || stdout != want || err.Error() != "snapshot error: 1 damaged snapshot(s): "+snapshotIDOne {
		t.Fatalf("damaged stdout=%q err=%v", stdout, err)
	}

	if err = os.Remove(filepath.Join(snap, snapshotCAPIFile)); err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(snap, snapshotEtcdFile), []byte("example"), 0o600); err != nil {
		t.Fatal(err)
	}

	stdout, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand)

	want = snapshotIDOne + ": DAMAGED\n  - capi.json: recorded but unreadable\n"
	if err == nil || stdout != want {
		t.Fatalf("missing file stdout=%q err=%v", stdout, err)
	}

	if err = os.Remove(filepath.Join(snap, snapshotMetadata)); err != nil {
		t.Fatal(err)
	}

	stdout, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand)

	wantProblem := "failed to read " + filepath.Join(snap, snapshotMetadata) +
		"\n  caused by: No such file or directory (os error 2)"
	if err == nil || stdout != snapshotIDOne+": DAMAGED\n  - "+wantProblem+"\n" {
		t.Fatalf("missing metadata stdout=%q err=%v", stdout, err)
	}
}

func TestSnapshotListProblemsAndOrderingMatchLegacy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	second := "2026-10-16T00-00-00Z"

	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 200)

	secondDir := writeCompatPublishedSnapshot(t, store, labName, second, 100)
	if err := os.WriteFile(filepath.Join(secondDir, snapshotJournal), []byte(`{"schema_version":1,"snapshot":"`+second+`","cluster":"k8labs","pid":1,"started_at":1,"updated_at":2,"phase":"running","last_completed":"completed","current":"completed","steps":{},"error":null}`), 0o600); err != nil {
		t.Fatal(err)
	}

	rewriteSnapshotMetadata(t, secondDir, func(metadata map[string]any) {
		metadata["status"] = "failed"

		content, err := os.ReadFile(filepath.Join(secondDir, snapshotJournal))
		if err != nil {
			t.Fatal(err)
		}

		recordSnapshotFile(t, metadata, snapshotJournal, content)
	})

	stdout, _, err := executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandSnapshot,
		commandList,
		outputFlagName,
		jsonFormat,
	)

	var report struct {
		Entries []snapshotEntry `json:"entries"`
	}
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil ||
		len(report.Entries) != 2 || report.Entries[0].ID != second || report.Entries[1].ID != snapshotIDOne {
		t.Fatalf("list order stdout=%q err=%v", stdout, err)
	}

	entry := report.Entries[0]

	problems := strings.Join(entry.Problems, "\n")
	if !entry.Verified ||
		!strings.Contains(problems, "journal: phase Running at the completed step, so the snapshot was never completed") ||
		!strings.Contains(problems, "metadata: status is failed, not complete") {
		t.Fatalf("list problems %+v", entry)
	}

	first := filepath.Join(store, labName, "snapshots", snapshotIDOne)
	if err = os.Remove(filepath.Join(first, snapshotMetadata)); err != nil {
		t.Fatal(err)
	}

	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandSnapshot,
		commandList,
		outputFlagName,
		jsonFormat,
	)

	report.Entries = nil
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 2 {
		t.Fatalf("missing metadata list stdout=%q err=%v", stdout, err)
	}

	missing := report.Entries[1]
	if missing.Size == 0 || !missing.JournalComplete || missing.Verified ||
		len(
			missing.Problems,
		) != 1 || !strings.HasPrefix(missing.Problems[0], "failed to read "+filepath.Join(first, snapshotMetadata)) {
		t.Fatalf("missing metadata entry %+v", missing)
	}

	link := filepath.Join(store, labName, "current")

	missingCurrent := "2026-10-17T00-00-00Z"
	if err = os.Symlink("snapshots/"+missingCurrent, link); err != nil {
		t.Fatal(err)
	}

	stdout, _, err = executeCompatCLI(
		quietFlag,
		configFlag,
		cfg,
		commandSnapshot,
		commandList,
		outputFlagName,
		jsonFormat,
	)

	var dangling struct {
		CurrentLink string `json:"current_link"`
	}
	if err != nil || json.Unmarshal([]byte(stdout), &dangling) != nil ||
		dangling.CurrentLink != "`current` is dangling: snapshots/"+missingCurrent+
			" ("+missingCurrent+" is not published under "+filepath.Join(store, labName, "snapshots")+")" {
		t.Fatalf("dangling current link=%q err=%v", dangling.CurrentLink, err)
	}

	if _, err = os.Lstat(link); err != nil {
		t.Fatalf("inspection changed current link: %v", err)
	}
}

func TestImageListMissingDirectoryErrorMatchesLegacy(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	imageDir := filepath.Join(dir, "images")
	cfg := imageConfig(t, dir, imageDir)

	_, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandImage, commandList)
	if err == nil || err.Error() != "failed to read "+imageDir+
		"\n  caused by: No such file or directory (os error 2)" {
		t.Fatalf("image list error = %v", err)
	}
}
