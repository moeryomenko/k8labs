package operational

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

const (
	legacyLabCluster         = "k8labs"
	legacyKindCluster        = "k8labs-mgmt"
	legacyComplete           = "complete"
	legacyEtcdLabel          = "etcd"
	legacyCompleted          = "completed"
	legacyEtcdFile           = "etcd.db"
	legacyKindConfigFile     = "kind-config.yaml"
	legacyCapiStateFile      = "capi-state.yaml"
	legacyJournalFile        = "journal.json"
	legacyMetadataFile       = "metadata.json"
	legacySnapshotsDir       = "snapshots"
	legacyCurrentLink        = "current"
	legacyOlderID            = "2026-11-02T17-30-06Z"
	legacyMiddleID           = "2026-11-02T17-31-21Z"
	legacyThirdID            = "2026-11-02T20-27-17Z"
	legacyNewerID            = "2026-11-02T21-12-29Z"
	legacySnapshotCommand    = "snapshot"
	legacyPruneCommand       = "prune"
	legacyDeleteCommand      = "delete"
	legacyVerifyCommand      = "verify"
	legacyListCommand        = "list"
	legacyDryRunFlag         = "--dry-run"
	legacyKeepFlag           = "--keep"
	legacyQuietFlag          = "--quiet"
	legacyConfigFlag         = "--config"
	legacyInventoryNote      = "Inventory was not inspected; no changes made."
	legacyPruneAdapterError  = "snapshot prune requires a qualified lifecycle adapter"
	legacyDeleteAdapterError = "snapshot delete requires a qualified lifecycle adapter"
	legacyShaProblem         = "etcd.db: SHA-256 does not match metadata"
)

type legacySnapshotJournal struct {
	SchemaVersion int               `json:"schema_version"`
	Snapshot      string            `json:"snapshot"`
	Cluster       string            `json:"cluster"`
	PID           int               `json:"pid"`
	StartedAt     uint64            `json:"started_at"`
	UpdatedAt     uint64            `json:"updated_at"`
	Phase         string            `json:"phase"`
	LastCompleted string            `json:"last_completed"`
	Current       string            `json:"current"`
	Steps         map[string]uint64 `json:"steps"`
	Error         *string           `json:"error"`
}

type legacySnapshotFile struct {
	Name   string `json:"name"`
	Size   int    `json:"size"`
	SHA256 string `json:"sha256"`
}

type legacySnapshotLab struct {
	binary string
	root   string
	home   string
	config string
	store  string
}

func buildLegacySnapshotBinary(t *testing.T) string {
	t.Helper()

	binary := filepath.Join(t.TempDir(), legacyLabCluster)
	build := exec.Command("go", "build", "-o", binary, "./cmd/k8labs")
	build.Dir = repositoryRoot(t)

	build.Env = append(os.Environ(), "GOMAXPROCS=2")

	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build k8labs: %v: %s", err, out)
	}

	return binary
}

func newLegacySnapshotLab(t *testing.T, binary, globalKeep, clusterKeep string) *legacySnapshotLab {
	t.Helper()

	root := t.TempDir()

	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}

	store := filepath.Join(root, legacySnapshotsDir)
	repo := repositoryRoot(t)

	raw, err := os.ReadFile(filepath.Join(repo, "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	body := string(raw)
	for _, replacement := range [][2]string{
		{"snapshot_dir: ~/.local/state/k8labs/snapshots", "snapshot_dir: " + store},
		{"agent_config_dir: ~/.config/k8labs/host-agent", "agent_config_dir: " + filepath.Join(home, "host-agent")},
		{"lock_dir: ~/.local/state/k8labs/locks", "lock_dir: " + filepath.Join(root, "locks")},
		{"manifest: capi/cluster.yaml", "manifest: " + filepath.Join(repo, "capi", "cluster.yaml")},
		{"lock_file: versions.lock.yaml", "lock_file: " + filepath.Join(repo, "versions.lock.yaml")},
	} {
		body = legacyReplace(t, body, replacement[0], replacement[1])
	}

	if globalKeep != "" {
		body = legacyReplace(
			t,
			body,
			"snapshots:\n  retention:\n    keep: 3",
			"snapshots:\n  retention:\n    keep: "+globalKeep,
		)
	}

	if clusterKeep != "" {
		body = legacyReplace(
			t,
			body,
			"    retention:\n      keep: 3",
			"    retention:\n      keep: "+clusterKeep,
		)
	}

	config := filepath.Join(root, "k8labs.yaml")
	if err = os.WriteFile(config, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}

	return &legacySnapshotLab{
		binary: binary,
		root:   root,
		home:   home,
		config: config,
		store:  store,
	}
}

func legacyReplace(t *testing.T, body, old, replacement string) string {
	t.Helper()

	if !strings.Contains(body, old) {
		t.Fatalf("fixture configuration missing %q", old)
	}

	return strings.Replace(body, old, replacement, 1)
}

func legacySnapshotEnv(home string) []string {
	shadowed := map[string]bool{
		legacyEnvHome:      true,
		legacyEnvXDGConfig: true,
		legacyEnvXDGCache:  true,
		legacyEnvXDGState:  true,
		legacyEnvCacheRoot: true,
	}
	env := make([]string, 0, len(os.Environ())+4)

	for _, entry := range os.Environ() {
		key, _, found := strings.Cut(entry, "=")
		if found && shadowed[key] {
			continue
		}

		env = append(env, entry)
	}

	return append(
		env,
		"HOME="+home,
		"XDG_CONFIG_HOME="+filepath.Join(home, "config"),
		"XDG_CACHE_HOME="+filepath.Join(home, "cache"),
		"XDG_STATE_HOME="+filepath.Join(home, "state"),
	)
}

func (l *legacySnapshotLab) run(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()

	argv := append([]string{legacyQuietFlag, legacyConfigFlag, l.config}, args...)
	command := exec.Command(l.binary, argv...)
	command.Dir = l.root
	command.Env = legacySnapshotEnv(l.home)

	var out, errOut bytes.Buffer

	command.Stdout = &out
	command.Stderr = &errOut

	err := command.Run()
	if err == nil {
		return out.String(), errOut.String(), 0
	}

	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) {
		t.Fatalf("run %v: %v", args, err)
	}

	return out.String(), errOut.String(), exitErr.ExitCode()
}

func mustLegacySuccess(t *testing.T, lab *legacySnapshotLab, args ...string) string {
	t.Helper()

	stdout, stderr, code := lab.run(t, args...)
	if code != 0 || stderr != "" {
		t.Fatalf("args=%v code=%d stderr=%q stdout=%q", args, code, stderr, stdout)
	}

	return stdout
}

func mustLegacyFailure(t *testing.T, lab *legacySnapshotLab, args ...string) (stdout, stderr string) {
	t.Helper()

	gotStdout, gotStderr, code := lab.run(t, args...)
	if code != 1 {
		t.Fatalf("args=%v code=%d stdout=%q stderr=%q", args, code, gotStdout, gotStderr)
	}

	return gotStdout, gotStderr
}

func requireLegacyContains(t *testing.T, label, text string, wants ...string) {
	t.Helper()

	for _, want := range wants {
		if !strings.Contains(text, want) {
			t.Fatalf("%s missing %q:\n%s", label, want, text)
		}
	}
}

func requireLegacyNotContains(t *testing.T, label, text string, unwanted ...string) {
	t.Helper()

	for _, value := range unwanted {
		if strings.Contains(text, value) {
			t.Fatalf("%s unexpectedly contains %q:\n%s", label, value, text)
		}
	}
}

func (l *legacySnapshotLab) snapshotDir(id string) string {
	return filepath.Join(l.store, legacyLabCluster, legacySnapshotsDir, id)
}

func (l *legacySnapshotLab) clusterDir() string {
	return filepath.Join(l.store, legacyLabCluster)
}

func (l *legacySnapshotLab) writeSnapshot(t *testing.T, id string, createdAt uint64) {
	t.Helper()

	dir := l.snapshotDir(id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	etcd := []byte("etcd for " + id)
	kindConfig := []byte("kind: Cluster\n")
	capiState := []byte("items: []\n")
	steps := map[string]uint64{}

	for _, step := range []string{legacyEtcdLabel, "kind-config", "capi-state", "metadata", "sync", legacyCompleted} {
		steps[step] = createdAt
	}

	journal, err := json.Marshal(legacySnapshotJournal{
		SchemaVersion: 1,
		Snapshot:      id,
		Cluster:       legacyLabCluster,
		PID:           1,
		StartedAt:     createdAt,
		UpdatedAt:     createdAt + 5,
		Phase:         legacyComplete,
		LastCompleted: legacyCompleted,
		Current:       legacyCompleted,
		Steps:         steps,
	})
	if err != nil {
		t.Fatal(err)
	}

	files := []struct {
		name string
		data []byte
	}{
		{legacyEtcdFile, etcd},
		{legacyKindConfigFile, kindConfig},
		{legacyCapiStateFile, capiState},
		{legacyJournalFile, journal},
	}
	records := make([]legacySnapshotFile, 0, len(files))

	for _, file := range files {
		if err = os.WriteFile(filepath.Join(dir, file.name), file.data, 0o600); err != nil {
			t.Fatal(err)
		}

		records = append(records, legacySnapshotFile{
			Name:   file.name,
			Size:   len(file.data),
			SHA256: legacySHA256(file.data),
		})
	}

	metadata := map[string]any{
		"schema_version": 2,
		"id":             id,
		"cluster":        legacyLabCluster,
		"kind_cluster":   legacyKindCluster,
		"created_at":     createdAt,
		legacyStatus:     legacyComplete,
		"tool_version":   "0.1.0",
		"paths": map[string]any{
			legacyEtcdLabel: legacyEtcdFile,
			"kind_config":   legacyKindConfigFile,
			"capi_state":    legacyCapiStateFile,
			"journal":       legacyJournalFile,
		},
		legacyEtcdLabel: map[string]any{
			"file":           legacyEtcdFile,
			"member":         "k8labs-mgmt-control-plane",
			"peer_url":       "https://10.89.0.3:2380",
			"endpoint":       "https://127.0.0.1:2379",
			"revision":       1,
			"keys":           1,
			"size":           4,
			"server_version": "3.7.0",
		},
		"kind": map[string]any{
			"name":          legacyKindCluster,
			"node":          "k8labs-mgmt-control-plane",
			"config_file":   legacyKindConfigFile,
			"config_sha256": legacySHA256(kindConfig),
		},
		"restore_path": legacyEtcdLabel,
		"files":        records,
		"vm_disks":     []any{},
		"dependencies": []any{},
		"restores":     []any{},
		"note":         nil,
	}

	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(dir, legacyMetadataFile), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

func legacySHA256(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func (l *legacySnapshotLab) setCurrent(t *testing.T, id string) {
	t.Helper()
	l.setCurrentTarget(t, filepath.Join(legacySnapshotsDir, id))
}

func (l *legacySnapshotLab) setCurrentTarget(t *testing.T, target string) {
	t.Helper()

	if err := os.MkdirAll(l.clusterDir(), 0o700); err != nil {
		t.Fatal(err)
	}

	link := filepath.Join(l.clusterDir(), legacyCurrentLink)
	_ = os.Remove(link)

	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}

func (l *legacySnapshotLab) requireCurrentTarget(t *testing.T, target string) {
	t.Helper()

	link := filepath.Join(l.clusterDir(), legacyCurrentLink)

	info, err := os.Lstat(link)
	if err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("current link: info=%v err=%v", info, err)
	}

	got, err := os.Readlink(link)
	if err != nil || got != target {
		t.Fatalf("current target = %q, want %q (err=%v)", got, target, err)
	}
}

func (l *legacySnapshotLab) requireSnapshotsExist(t *testing.T, ids ...string) {
	t.Helper()

	for _, id := range ids {
		info, err := os.Stat(l.snapshotDir(id))
		if err != nil || !info.IsDir() {
			t.Fatalf("snapshot %s missing: info=%v err=%v", id, info, err)
		}
	}
}

func TestLegacySnapshotRetentionCLI(t *testing.T) {
	binary := buildLegacySnapshotBinary(t)

	t.Run("list shows size age and current marker", func(t *testing.T) {
		lab := newLegacySnapshotLab(t, binary, "3", "3")
		lab.writeSnapshot(t, legacyOlderID, 1_793_640_606)
		lab.writeSnapshot(t, legacyNewerID, 1_793_653_949)
		lab.setCurrent(t, legacyNewerID)

		out := mustLegacySuccess(t, lab, legacySnapshotCommand, legacyListCommand)
		requireLegacyContains(
			t,
			"snapshot list",
			out,
			"2 snapshot(s) for k8labs under "+lab.store,
			"`current` -> snapshots/2026-11-02T21-12-29Z (2026-11-02T21-12-29Z)",
			"* marks the restore point `current` names",
		)

		currentRow := regexp.MustCompile(
			`(?m)^  \* 2026-11-02T21-12-29Z\s+complete\s+405 B\s+(?:\d+d \d+h|\d+h \d+m|\d+m \d+s|\d+s)\s+current`,
		)

		olderRow := regexp.MustCompile(
			`(?m)^    2026-11-02T17-30-06Z\s+complete\s+405 B\s+(?:\d+d \d+h|\d+h \d+m|\d+m \d+s|\d+s)`,
		)
		if !currentRow.MatchString(out) || !olderRow.MatchString(out) {
			t.Fatalf("snapshot rows missing size/age/current marker:\n%s", out)
		}
	})

	t.Run("dangling current is reported and not repaired", func(t *testing.T) {
		// Historical recovery removed a dangling `current` during list; Go
		// inspection is non-repairing so the link and store stay untouched.
		lab := newLegacySnapshotLab(t, binary, "3", "3")
		lab.writeSnapshot(t, legacyOlderID, 1_793_640_606)

		target := "snapshots/2026-01-01T00-00-00Z"
		lab.setCurrentTarget(t, target)

		out := mustLegacySuccess(t, lab, legacySnapshotCommand, legacyListCommand)
		requireLegacyContains(
			t,
			"dangling list",
			out,
			"1 snapshot(s) for k8labs",
			legacyOlderID,
			"`current` is dangling",
			"is not published under",
		)
		lab.requireCurrentTarget(t, target)

		verify := mustLegacySuccess(t, lab, legacySnapshotCommand, legacyVerifyCommand)
		requireLegacyContains(t, legacyVerifyCommand, verify, "2026-11-02T17-30-06Z: verified\n")
		lab.requireCurrentTarget(t, target)
	})

	t.Run("prune dry run reports preview and deletes nothing", func(t *testing.T) {
		// Historical dry-run listed keep/delete bytes and reclaimable space.
		// Go lacks a fenced complete inventory, so the preview reports only
		// the plan and leaves every snapshot in place.
		lab := newLegacySnapshotLab(t, binary, "1", "")

		ids := []string{
			legacyOlderID,
			legacyMiddleID,
			legacyNewerID,
		}
		for index, id := range ids {
			lab.writeSnapshot(t, id, 1_793_640_606+uint64(index))
		}

		lab.setCurrent(t, legacyNewerID)

		out := mustLegacySuccess(t, lab, legacySnapshotCommand, legacyPruneCommand, legacyDryRunFlag)
		requireLegacyContains(
			t,
			"prune dry run",
			out,
			"Plan: snapshot prune",
			"Retention: 1; eligible snapshots unknown until inventory",
			legacyInventoryNote,
		)
		requireLegacyNotContains(t, "prune dry run", out, "would delete", "reclaimable")
		lab.requireSnapshotsExist(t, ids...)
		lab.requireCurrentTarget(t, "snapshots/2026-11-02T21-12-29Z")

		global := mustLegacySuccess(t, lab, legacyDryRunFlag, legacySnapshotCommand, legacyPruneCommand)
		requireLegacyContains(
			t,
			"global dry run",
			global,
			"Retention: 1;",
			legacyInventoryNote,
		)
		lab.requireSnapshotsExist(t, ids...)
		lab.requireCurrentTarget(t, "snapshots/2026-11-02T21-12-29Z")
	})

	t.Run("prune apply is fail closed and keeps every snapshot", func(t *testing.T) {
		// Historical live prune deleted older snapshots and kept current. Go
		// intentionally disables destructive prune without a qualified adapter.
		lab := newLegacySnapshotLab(t, binary, "2", "")

		ids := []string{
			legacyOlderID,
			legacyMiddleID,
			legacyThirdID,
			legacyNewerID,
		}
		for index, id := range ids {
			lab.writeSnapshot(t, id, 1_793_640_606+uint64(index))
		}

		lab.setCurrent(t, legacyNewerID)

		stdout, stderr := mustLegacyFailure(t, lab, legacySnapshotCommand, legacyPruneCommand)
		if stdout != "" {
			t.Fatalf("prune printed stdout=%q", stdout)
		}

		requireLegacyContains(t, "prune failure", stderr, legacyPruneAdapterError)
		lab.requireSnapshotsExist(t, ids...)
		lab.requireCurrentTarget(t, "snapshots/2026-11-02T21-12-29Z")
	})

	t.Run("keep override is visible in preview while live prune stays fail closed", func(t *testing.T) {
		// Historical live prune --keep 1 kept only the newest snapshot. Go
		// expresses the override in the fail-closed preview and deletes nothing.
		lab := newLegacySnapshotLab(t, binary, "3", "3")

		ids := []string{
			legacyOlderID,
			legacyMiddleID,
			legacyThirdID,
		}
		for index, id := range ids {
			lab.writeSnapshot(t, id, 1_793_640_606+uint64(index))
		}

		lab.setCurrent(t, legacyThirdID)

		out := mustLegacySuccess(t, lab, legacySnapshotCommand, legacyPruneCommand, legacyKeepFlag, "1", legacyDryRunFlag)
		requireLegacyContains(
			t,
			"keep override preview",
			out,
			"Retention: 1; eligible snapshots unknown until inventory",
			legacyInventoryNote,
		)
		lab.requireSnapshotsExist(t, ids...)

		stdout, stderr := mustLegacyFailure(t, lab, legacySnapshotCommand, legacyPruneCommand, legacyKeepFlag, "1")
		if stdout != "" {
			t.Fatalf("prune printed stdout=%q", stdout)
		}

		requireLegacyContains(t, "keep override failure", stderr, legacyPruneAdapterError)
		lab.requireSnapshotsExist(t, ids...)
		lab.requireCurrentTarget(t, "snapshots/2026-11-02T20-27-17Z")
	})

	t.Run("prune refuses keep zero", func(t *testing.T) {
		lab := newLegacySnapshotLab(t, binary, "3", "3")
		id := legacyNewerID
		lab.writeSnapshot(t, id, 1_793_653_949)
		lab.setCurrent(t, id)

		want := "error: validation error: --keep must be greater than zero; use `snapshot delete <id>` to remove a specific snapshot\n"

		for _, args := range [][]string{
			{legacySnapshotCommand, legacyPruneCommand, legacyKeepFlag, "0"},
			{legacySnapshotCommand, legacyPruneCommand, legacyKeepFlag, "0", legacyDryRunFlag},
		} {
			stdout, stderr := mustLegacyFailure(t, lab, args...)
			if stdout != "" || stderr != want {
				t.Fatalf("args=%v stdout=%q stderr=%q want=%q", args, stdout, stderr, want)
			}

			lab.requireSnapshotsExist(t, id)
			lab.requireCurrentTarget(t, "snapshots/"+id)
		}
	})

	t.Run("prune refuses dangling current and preserves store", func(t *testing.T) {
		// Historical prune refused with a dangling-current blocker. Go live
		// prune fails closed before inventory, and dry-run never claims deletions.
		lab := newLegacySnapshotLab(t, binary, "1", "")

		ids := []string{legacyOlderID, legacyNewerID}
		for index, id := range ids {
			lab.writeSnapshot(t, id, 1_793_640_606+uint64(index)*1000)
		}

		target := "snapshots/2026-01-01T00-00-00Z"
		lab.setCurrentTarget(t, target)

		stdout, stderr := mustLegacyFailure(t, lab, legacySnapshotCommand, legacyPruneCommand)
		if stdout != "" {
			t.Fatalf("prune printed stdout=%q", stdout)
		}

		requireLegacyContains(t, "dangling prune failure", stderr, legacyPruneAdapterError)
		lab.requireSnapshotsExist(t, ids...)
		lab.requireCurrentTarget(t, target)

		preview := mustLegacySuccess(t, lab, legacySnapshotCommand, legacyPruneCommand, legacyDryRunFlag)
		requireLegacyContains(
			t,
			"dangling dry run",
			preview,
			legacyInventoryNote,
		)
		requireLegacyNotContains(t, "dangling dry run", preview, "would delete", "reclaimable")
		lab.requireSnapshotsExist(t, ids...)
		lab.requireCurrentTarget(t, target)
	})

	t.Run("delete refuses current and all live deletes stay fail closed", func(t *testing.T) {
		// Historical delete refused `current` and deleted a non-current
		// snapshot. Go disables destructive delete until an adapter exists.
		lab := newLegacySnapshotLab(t, binary, "3", "3")
		older := legacyOlderID
		newer := legacyNewerID

		lab.writeSnapshot(t, older, 1_793_640_606)
		lab.writeSnapshot(t, newer, 1_793_653_949)
		lab.setCurrent(t, newer)

		stdout, stderr := mustLegacyFailure(t, lab, legacySnapshotCommand, legacyDeleteCommand, newer)
		if stdout != "" {
			t.Fatalf("delete current printed stdout=%q", stdout)
		}

		requireLegacyContains(t, "delete current failure", stderr, legacyDeleteAdapterError)
		lab.requireSnapshotsExist(t, older, newer)

		stdout, stderr = mustLegacyFailure(t, lab, legacySnapshotCommand, legacyDeleteCommand, older)
		if stdout != "" {
			t.Fatalf("delete older printed stdout=%q", stdout)
		}

		requireLegacyContains(t, "delete older failure", stderr, legacyDeleteAdapterError)
		lab.requireSnapshotsExist(t, older, newer)

		preview := mustLegacySuccess(t, lab, legacyDryRunFlag, legacySnapshotCommand, legacyDeleteCommand, newer)
		requireLegacyContains(
			t,
			"delete preview",
			preview,
			"Plan: snapshot delete",
			"Snapshot: "+newer,
			legacyInventoryNote,
		)
		lab.requireSnapshotsExist(t, older, newer)
		lab.requireCurrentTarget(t, "snapshots/"+newer)
	})

	t.Run("verify reports a damaged snapshot", func(t *testing.T) {
		lab := newLegacySnapshotLab(t, binary, "3", "3")
		id := legacyNewerID
		lab.writeSnapshot(t, id, 1_793_653_949)
		lab.setCurrent(t, id)

		healthy := mustLegacySuccess(t, lab, legacySnapshotCommand, legacyVerifyCommand)
		if healthy != id+": verified\n" {
			t.Fatalf("healthy verify stdout=%q", healthy)
		}

		etcdPath := filepath.Join(lab.snapshotDir(id), legacyEtcdFile)
		if err := os.WriteFile(etcdPath, []byte("tampered"), 0o600); err != nil {
			t.Fatal(err)
		}

		stdout, stderr := mustLegacyFailure(t, lab, legacySnapshotCommand, legacyVerifyCommand)
		wantStdout := id + ": DAMAGED\n  - " + legacyShaProblem + "\n"

		wantStderr := "error: snapshot error: 1 damaged snapshot(s): " + id + "\n"
		if stdout != wantStdout || stderr != wantStderr {
			t.Fatalf("damaged verify stdout=%q stderr=%q", stdout, stderr)
		}

		content, err := os.ReadFile(etcdPath)
		if err != nil || string(content) != "tampered" {
			t.Fatalf("damaged snapshot was modified: %q err=%v", content, err)
		}
	})

	t.Run("prune reports damaged snapshot through inspection and keeps it", func(t *testing.T) {
		// Historical live prune kept the damaged snapshot and reported it as
		// untrusted. Go live prune stays fail closed; read-only list reports
		// the damage without deleting anything.
		lab := newLegacySnapshotLab(t, binary, "1", "")
		older := legacyOlderID
		newer := legacyNewerID

		lab.writeSnapshot(t, older, 1_793_640_606)
		lab.writeSnapshot(t, newer, 1_793_653_949)
		lab.setCurrent(t, newer)

		damaged := filepath.Join(lab.snapshotDir(older), legacyEtcdFile)
		if err := os.WriteFile(damaged, []byte("tampered"), 0o600); err != nil {
			t.Fatal(err)
		}

		stdout, stderr := mustLegacyFailure(t, lab, legacySnapshotCommand, legacyPruneCommand)
		if stdout != "" {
			t.Fatalf("prune printed stdout=%q", stdout)
		}

		requireLegacyContains(t, "damaged prune failure", stderr, legacyPruneAdapterError)
		lab.requireSnapshotsExist(t, older, newer)

		listed := mustLegacySuccess(t, lab, legacySnapshotCommand, legacyListCommand)
		requireLegacyContains(
			t,
			"damaged list",
			listed,
			older,
			"complete (untrusted)",
			legacyShaProblem,
		)
		lab.requireSnapshotsExist(t, older, newer)

		content, err := os.ReadFile(damaged)
		if err != nil || string(content) != "tampered" {
			t.Fatalf("damaged snapshot was modified: %q err=%v", content, err)
		}
	})

	t.Run("retention policy preview follows config and keep overrides", func(t *testing.T) {
		cases := []struct {
			name            string
			global, cluster string
			override        string
			want            string
		}{
			{"global beats default cluster retention", "5", "", "", "Retention: 5;"},
			{"non-default cluster retention beats global", "5", "7", "", "Retention: 7;"},
			{"keep override beats both", "5", "7", "2", "Retention: 2;"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				lab := newLegacySnapshotLab(t, binary, tc.global, tc.cluster)

				args := []string{legacySnapshotCommand, legacyPruneCommand, legacyDryRunFlag}
				if tc.override != "" {
					args = append(args, legacyKeepFlag, tc.override)
				}

				out := mustLegacySuccess(t, lab, args...)
				requireLegacyContains(
					t,
					"retention preview",
					out,
					tc.want,
					legacyInventoryNote,
				)
			})
		}
	})
}
