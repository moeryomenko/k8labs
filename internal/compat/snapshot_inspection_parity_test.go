package compat

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

const (
	snapTestKeyPaths        = "paths"
	snapTestKeyFile         = "file"
	snapTestKeySize         = "size"
	snapTestKeySHA256       = "sha256"
	snapTestKeyMachine      = "machine"
	snapTestKeyOverlay      = "overlay"
	snapTestKeySnapshot     = "snapshot"
	snapTestKeyKindPKI      = "kind_pki"
	snapTestKeyKindCluster  = "kind_cluster"
	snapTestKeyRestorePath  = "restore_path"
	snapTestKeyDependencies = "dependencies"
	snapTestKeyVMDisks      = "vm_disks"
	snapTestKeySource       = "source"
	snapTestKeyCopyMode     = "copy_mode"
	snapTestKeyName         = "name"
	snapTestKeyCompression  = "compression"
	snapTestKeyNodeIP       = "node_ip"
	snapTestPKIFile         = "kind-pki.tar"
	snapTestOverlayMD1      = "overlay/md-1.qcow2"
)

func snapshotOverlayV2Fixture(backing string) []byte {
	content := make([]byte, 512)
	copy(content, "QFI\xfb")
	binary.BigEndian.PutUint32(content[4:8], 2)
	copy(content[8:], backing)
	content[8+len(backing)] = 0

	return content
}

func snapshotOverlayV3Fixture(backing string) []byte {
	content := make([]byte, 104+len(backing))
	copy(content, "QFI\xfb")
	binary.BigEndian.PutUint32(content[4:8], 3)
	binary.BigEndian.PutUint64(content[8:16], 104)
	binary.BigEndian.PutUint32(content[16:20], uint32(len(backing)))
	copy(content[104:], backing)

	return content
}

func TestSnapshotListAndVerifyAgesSizesAndOrdering(t *testing.T) {
	for _, tc := range []struct {
		seconds uint64
		want    string
	}{
		{0, "0s"}, {59, "59s"}, {90, "1m 30s"}, {3600, "1h 0m"}, {4*86400 + 5*3600, "4d 5h"},
	} {
		if got := formatAge(tc.seconds); got != tc.want {
			t.Errorf("formatAge(%d) = %q, want %q", tc.seconds, got, tc.want)
		}
	}

	for _, tc := range []struct {
		bytes uint64
		want  string
	}{
		{0, "0 B"}, {999, "999 B"}, {1536, "1.5 KiB"}, {3 * 1024 * 1024, "3.0 MiB"}, {2 << 30, "2.0 GiB"},
	} {
		if got := formatBytes(tc.bytes); got != tc.want {
			t.Errorf("formatBytes(%d) = %q, want %q", tc.bytes, got, tc.want)
		}
	}

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	older := snapshotIDOne
	newer := snapshotIDMissing

	writeCompatPublishedSnapshot(t, store, labName, older, 200)
	writeCompatPublishedSnapshot(t, store, labName, newer, 100)

	clusterDir := filepath.Join(store, labName)
	if err := os.Symlink("snapshots/"+newer, filepath.Join(clusterDir, "current")); err != nil {
		t.Fatal(err)
	}

	stdout, _, err := executeCompatCLI(
		quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
	)

	var report snapshotListReport
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 2 {
		t.Fatalf("list stdout=%q err=%v", stdout, err)
	}

	if report.Current == nil || *report.Current != newer ||
		report.Entries[0].ID != newer || report.Entries[1].ID != older ||
		!report.Entries[0].Current || report.Entries[1].Current ||
		report.Entries[0].Created != 100 || report.Entries[1].Created != 200 ||
		!report.Entries[0].Verified || !report.Entries[1].Verified {
		t.Fatalf("report=%+v", report)
	}

	for index, summary := range report.Snapshots {
		if summary.ID != report.Entries[index].ID || summary.Size != report.Entries[index].Size {
			t.Fatalf("summary/entry mismatch: %+v vs %+v", summary, report.Entries[index])
		}
	}

	text, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, commandList)
	if err != nil || strings.Index(text, newer) > strings.Index(text, older) ||
		!strings.Contains(text, "complete") || !strings.Contains(text, "current") {
		t.Fatalf("text=%q err=%v", text, err)
	}
}

func TestSnapshotListCurrentLinkSafetyAndPreservation(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	clusterDir := filepath.Join(store, labName)
	link := filepath.Join(clusterDir, "current")

	for _, tc := range []struct {
		name    string
		target  string
		want    string
		current bool
	}{
		{"missing published", "snapshots/" + snapshotIDMissing, "is not published under", false},
		{"not an id", "snapshots/not-an-id", `"not-an-id" is not a snapshot id`, false},
		{"outside directory", "../../../outside/" + snapshotIDOne, "is not published under", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.RemoveAll(link); err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}

			if err := os.Symlink(tc.target, link); err != nil {
				t.Fatal(err)
			}

			before := compatTreeState(t, store)
			stdout, _, err := executeCompatCLI(
				quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
			)

			var report snapshotListReport
			if err != nil || json.Unmarshal([]byte(stdout), &report) != nil ||
				report.Current != nil || !strings.Contains(report.CurrentLink, tc.want) || len(report.Entries) != 1 ||
				report.Entries[0].Current {
				t.Fatalf("stdout=%q err=%v", stdout, err)
			}

			if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
				t.Fatal("inspection mutated store")
			}

			if got, readErr := os.Readlink(link); readErr != nil || got != tc.target {
				t.Fatalf("current target = %q %v", got, readErr)
			}
		})
	}

	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}

	writeCompatFile(t, link, "snapshots/"+snapshotIDOne)
	before := compatTreeState(t, store)
	stdout, _, err := executeCompatCLI(
		quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
	)

	var report snapshotListReport
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil ||
		report.Current != nil || !strings.Contains(report.CurrentLink, "exists but is not a symlink") {
		t.Fatalf("non-link current stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("non-link current was mutated")
	}
}

func writeCompatJournalForTest(t *testing.T, snap, body string, metadata map[string]any) {
	t.Helper()

	content := []byte(body)
	if err := os.WriteFile(filepath.Join(snap, snapshotJournal), content, 0o600); err != nil {
		t.Fatal(err)
	}

	if metadata != nil {
		recordSnapshotFile(t, metadata, snapshotJournal, content)
	}
}

func TestSnapshotJournalValidationScenarios(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	snap := writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	journalBody := func(phase, last, current, schema string) string {
		return `{"schema_version":` + schema + `,"snapshot":"` + snapshotIDOne + `","cluster":"` + labName +
			`","pid":1,"started_at":100,"updated_at":101,"phase":"` + phase + `","last_completed":"` + last +
			`","current":"` + current + `","steps":{},"error":null}`
	}
	writeCompatJournalForTest(t, snap, journalBody("running", "etcd", "kind_config", "1"), nil)
	rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
		content, err := os.ReadFile(filepath.Join(snap, snapshotJournal))
		if err != nil {
			t.Fatal(err)
		}

		recordSnapshotFile(t, metadata, snapshotJournal, content)
	})

	stdout, _, err := executeCompatCLI(
		quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
	)

	var report snapshotListReport
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 1 {
		t.Fatalf("list stdout=%q err=%v", stdout, err)
	}

	entry := report.Entries[0]
	if entry.JournalComplete || entry.JournalPhase == nil || *entry.JournalPhase != "running" || !entry.Verified ||
		len(entry.Problems) != 1 ||
		entry.Problems[0] != "journal: phase Running at the kind-config step, so the snapshot was never completed" {
		t.Fatalf("entry=%+v", entry)
	}

	if stdout, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand); err != nil ||
		stdout != snapshotIDOne+": verified\n" {
		t.Fatalf("verify stdout=%q err=%v", stdout, err)
	}

	writeCompatJournalForTest(t, snap, journalBody("weird", "etcd", "kind_config", "1"), nil)
	rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
		content, err := os.ReadFile(filepath.Join(snap, snapshotJournal))
		if err != nil {
			t.Fatal(err)
		}

		recordSnapshotFile(t, metadata, snapshotJournal, content)
	})

	stdout, _, err = executeCompatCLI(
		quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
	)

	report = snapshotListReport{}
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 1 ||
		report.Entries[0].JournalPhase != nil || len(report.Entries[0].Problems) != 1 ||
		!strings.HasPrefix(report.Entries[0].Problems[0], "journal: snapshot error: invalid journal ") ||
		!strings.Contains(report.Entries[0].Problems[0], "unknown variant `weird`") {
		t.Fatalf("invalid journal stdout=%q err=%v", stdout, err)
	}

	writeCompatJournalForTest(t, snap, journalBody("complete", "completed", "completed", "2"), nil)
	rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
		content, err := os.ReadFile(filepath.Join(snap, snapshotJournal))
		if err != nil {
			t.Fatal(err)
		}

		recordSnapshotFile(t, metadata, snapshotJournal, content)
	})

	stdout, _, err = executeCompatCLI(
		quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
	)

	report = snapshotListReport{}
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 1 ||
		len(report.Entries[0].Problems) != 1 ||
		!strings.Contains(report.Entries[0].Problems[0], "has schema_version 2; this build requires 1") {
		t.Fatalf("schema 2 journal stdout=%q err=%v", stdout, err)
	}

	writeCompatJournalForTest(t, snap, journalBody("complete", "completed", "completed", "1"), nil)
	rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
		content, err := os.ReadFile(filepath.Join(snap, snapshotJournal))
		if err != nil {
			t.Fatal(err)
		}

		recordSnapshotFile(t, metadata, snapshotJournal, content)
		metadata[snapTestKeyDependencies] = []map[string]any{
			{snapTestKeyMachine: "md-1", snapTestKeyOverlay: snapTestOverlayMD1, snapTestKeySnapshot: snapshotIDOne},
		}
	})
	before := compatTreeState(t, store)
	stdout, _, err = executeCompatCLI(
		quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
	)

	report = snapshotListReport{}
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 1 ||
		!report.Entries[0].JournalComplete || len(report.Entries[0].Problems) != 0 ||
		len(report.Entries[0].PinnedBy) != 1 ||
		!strings.HasSuffix(report.Entries[0].PinnedBy[0], filepath.Join(snapTestKeyOverlay, "md-1.qcow2")) {
		t.Fatalf("metadata dependency stdout=%q err=%v", stdout, err)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("journal list mutated store")
	}
}

func snapshotMetadataProblem(t *testing.T, change func(map[string]any)) (listProblem, verifyOut, verifyErrText string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	snap := writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	rewriteSnapshotMetadata(t, snap, change)

	stdout, _, err := executeCompatCLI(
		quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
	)
	if err != nil {
		t.Fatalf("list err=%v stdout=%q", err, stdout)
	}

	var report snapshotListReport
	if err = json.Unmarshal([]byte(stdout), &report); err != nil || len(report.Entries) != 1 {
		t.Fatalf("list stdout=%q err=%v", stdout, err)
	}

	listProblem = strings.Join(report.Entries[0].Problems, "\n")

	verifyOut, _, verifyErr := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand)
	if verifyErr != nil {
		verifyErrText = verifyErr.Error()
	}

	return listProblem, verifyOut, verifyErrText
}

func TestSnapshotMetadataValidationScenarios(t *testing.T) {
	sha := func(value string) string {
		sum := sha256.Sum256([]byte(value))
		return hex.EncodeToString(sum[:])
	}
	validDigest := sha(snapTestPKIFile)

	cases := []struct {
		name   string
		change func(map[string]any)
		want   string
		verify bool
		once   bool
	}{
		{
			"restore path", func(m map[string]any) { m[snapTestKeyRestorePath] = "bogus" },
			"unknown variant `bogus`", true, false,
		},
		{
			"duplicate records", func(m map[string]any) {
				files := m["files"].([]any)
				m["files"] = append(files, files[0])
			},
			"etcd.db is recorded more than once", true, false,
		},
		{
			"malformed digest", func(m map[string]any) {
				m["files"].([]any)[0].(map[string]any)[snapTestKeySHA256] = "abc"
			},
			"etcd.db has a malformed SHA-256", true, false,
		},
		{
			"missing kind cluster", func(m map[string]any) { delete(m, snapTestKeyKindCluster) },
			"missing field `kind_cluster`", true, false,
		},
		{
			"pki mismatch", func(m map[string]any) {
				m[snapTestKeyPaths].(map[string]any)[snapTestKeyKindPKI] = snapTestPKIFile
				m[snapTestKeyKindPKI] = map[string]any{
					snapTestKeyFile: "other.tar", snapTestKeyNodeIP: "10.0.0.1", snapTestKeyPaths: []any{"etc/kubernetes"},
					snapTestKeySize: 1, snapTestKeySHA256: validDigest, snapTestKeyCompression: "none",
				}
			},
			"kind_pki.file must name the archive paths.kind_pki records", true, false,
		},
		{
			"pki unrecorded", func(m map[string]any) {
				m[snapTestKeyPaths].(map[string]any)[snapTestKeyKindPKI] = snapTestPKIFile
				m[snapTestKeyKindPKI] = map[string]any{
					snapTestKeyFile: snapTestPKIFile, snapTestKeyNodeIP: "10.0.0.1", snapTestKeyPaths: []any{"etc/kubernetes"},
					snapTestKeySize: 1, snapTestKeySHA256: validDigest, snapTestKeyCompression: "none",
				}
			},
			"kind-pki.tar: required input is not recorded", true, true,
		},
		{
			"traversal record", func(m map[string]any) {
				m["files"] = append(m["files"].([]any), map[string]any{
					snapTestKeyName: "../escape", snapTestKeySize: 1, snapTestKeySHA256: validDigest,
				})
			},
			"../escape: recorded but unreadable", true, false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			listProblem, verifyOut, verifyErr := snapshotMetadataProblem(t, tc.change)
			if !strings.Contains(listProblem, tc.want) {
				t.Fatalf("list problem=%q want %q", listProblem, tc.want)
			}

			if tc.verify {
				if verifyErr == "" || !strings.Contains(verifyOut, tc.want) {
					t.Fatalf("verify out=%q err=%q want %q", verifyOut, verifyErr, tc.want)
				}
			}

			if tc.once && strings.Count(listProblem, tc.want) != 1 {
				t.Fatalf("duplicate problem: %q", listProblem)
			}
		})
	}
}

func TestSnapshotVerifyJSONKeepsLiteralProblemCharacters(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	snap := writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
		metadata[snapTestKeyVMDisks] = []map[string]any{{
			snapTestKeyMachine: "md-0", snapTestKeySource: "/src", snapTestKeyFile: "disk.qcow2",
			snapTestKeyCopyMode: "reflink", snapTestKeySize: 1, snapTestKeySHA256: strings.Repeat("0", 64),
		}}
	})

	stdout, _, err := executeCompatCLI(
		quietFlag, jsonFlag, configFlag, cfg, commandSnapshot, verifyCommand,
	)

	var lines []verifyLine
	if err == nil || !strings.Contains(err.Error(), "damaged snapshot") ||
		json.Unmarshal([]byte(stdout), &lines) != nil || len(lines) != 1 ||
		!strings.Contains(strings.Join(lines[0].Problems, "\n"), "VM disk names must be vm-<machine>.qcow2") {
		t.Fatalf("stdout=%q err=%v", stdout, err)
	}

	if !strings.Contains(stdout, "vm-<machine>.qcow2") || strings.Contains(stdout, `\u003c`) {
		t.Fatalf("JSON escaped problem text: %q", stdout)
	}
}

func TestSnapshotOverlayInspectionPinsDanglingAndProblems(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	snap := writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	clusterDir := filepath.Join(store, labName)
	overlayDir := filepath.Join(clusterDir, snapTestKeyOverlay)
	writeCompatFile(
		t,
		filepath.Join(overlayDir, "a.qcow2"),
		string(snapshotOverlayV3Fixture("../snapshots/"+snapshotIDOne+"/vm-node.qcow2")),
	)
	writeCompatFile(
		t,
		filepath.Join(overlayDir, "b.qcow2"),
		string(snapshotOverlayV2Fixture("../snapshots/"+snapshotIDOne+"/vm-node.qcow2")),
	)
	writeCompatFile(
		t,
		filepath.Join(overlayDir, "dangling.qcow2"),
		string(snapshotOverlayV3Fixture("../snapshots/not-an-id/vm-node.qcow2")),
	)
	writeCompatFile(t, filepath.Join(overlayDir, "raw.qcow2"), "not qcow2 at all")
	writeCompatFile(t, filepath.Join(overlayDir, "short.qcow2"), "QFI\xfb\x00\x00\x00\x00")
	hostOverlay := filepath.Join(dir, ".config", "k8labs", "host-agent", "state", "vms", "md-0-root.qcow2")
	writeCompatFile(t, hostOverlay, string(snapshotOverlayV2Fixture("../snapshots/"+snapshotIDOne+"/vm-node.qcow2")))
	rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
		metadata[snapTestKeyDependencies] = []map[string]any{{
			snapTestKeyMachine: "md-1", snapTestKeyOverlay: snapTestOverlayMD1, snapTestKeySnapshot: snapshotIDOne,
		}}
	})
	before := compatTreeState(t, store)
	stdout, _, err := executeCompatCLI(
		quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
	)

	var report snapshotListReport
	if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 1 {
		t.Fatalf("list stdout=%q err=%v", stdout, err)
	}

	wantPins := []string{
		hostOverlay,
		filepath.Join(overlayDir, "a.qcow2"),
		filepath.Join(overlayDir, "b.qcow2"),
		filepath.Join(overlayDir, "md-1.qcow2"),
	}
	sort.Strings(wantPins)

	if !reflect.DeepEqual(report.Entries[0].PinnedBy, wantPins) {
		t.Fatalf("pinned_by=%v want %v", report.Entries[0].PinnedBy, wantPins)
	}

	if len(report.Dangling) != 1 ||
		report.Dangling[0] != filepath.Join(overlayDir, "dangling.qcow2")+
			" -> ../snapshots/not-an-id/vm-node.qcow2 (no published snapshot)" {
		t.Fatalf("dangling=%v", report.Dangling)
	}

	if len(report.OverlayProblems) != 1 ||
		!strings.HasPrefix(report.OverlayProblems[0], filepath.Join(overlayDir, "short.qcow2")+": snapshot error: ") ||
		!strings.Contains(report.OverlayProblems[0], "shorter than a qcow2 header (8 bytes read)") {
		t.Fatalf("overlay problems=%v", report.OverlayProblems)
	}

	text, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, commandList)
	if err != nil || !strings.Contains(text, "pinned by 4 overlay(s)") ||
		!strings.Contains(text, "warning: overlay ") {
		t.Fatalf("text=%q err=%v", text, err)
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("overlay inspection mutated store")
	}
}

func TestSnapshotInspectionNeverRepairsStagingOrCurrent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	clusterDir := filepath.Join(store, labName)
	stagingID := "2026-10-17T00-00-00Z"
	staging := filepath.Join(clusterDir, "staging", stagingID)
	writeCompatFile(t, filepath.Join(staging, "etcd.db"), "partial")
	writeCompatFile(
		t,
		filepath.Join(staging, snapshotJournal),
		`{"schema_version":1,"snapshot":"`+stagingID+`","cluster":"`+labName+`","pid":1,"started_at":1,"updated_at":2,"phase":"running","last_completed":"etcd","current":"kind_config","steps":{},"error":null}`,
	)

	if err := os.Symlink("snapshots/"+snapshotIDMissing, filepath.Join(clusterDir, "current")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("snapshots/"+snapshotIDOne, filepath.Join(clusterDir, ".current.tmp")); err != nil {
		t.Fatal(err)
	}

	before := compatTreeState(t, store)

	for _, args := range [][]string{
		{commandSnapshot, commandList},
		{commandSnapshot, commandList, outputFlagName, jsonFormat},
		{commandSnapshot, verifyCommand},
	} {
		stdout, _, err := executeCompatCLI(append([]string{quietFlag, configFlag, cfg}, args...)...)
		if err != nil {
			t.Fatalf("%v err=%v", args, err)
		}

		if strings.Contains(stdout, stagingID) {
			t.Fatalf("%v exposed staging: %q", args, stdout)
		}

		if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
			t.Fatalf("%v repaired staging or current", args)
		}
	}
}

func TestSnapshotTimestampSymlinkRejected(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)

	snapDir := filepath.Join(store, labName, "snapshots")
	if err := os.Symlink(snapshotIDOne, filepath.Join(snapDir, snapshotIDMissing)); err != nil {
		t.Fatal(err)
	}

	before := compatTreeState(t, store)

	for _, args := range [][]string{
		{commandSnapshot, commandList},
		{commandSnapshot, verifyCommand},
	} {
		stdout, _, err := executeCompatCLI(append([]string{quietFlag, configFlag, cfg}, args...)...)
		if err == nil || !strings.Contains(err.Error(), "not a real directory") || stdout != "" {
			t.Fatalf("%v stdout=%q err=%v", args, stdout, err)
		}
	}

	if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
		t.Fatal("timestamp symlink rejection mutated store")
	}
}

func TestSnapshotInspectionUnreadableDirectoriesFailClosed(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("permission bits are not enforced for root")
	}

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store := filepath.Join(dir, "store")
	cfg := paritySnapshotConfig(t, dir, store)
	snap := writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)
	clusterDir := filepath.Join(store, labName)

	overlayDir := filepath.Join(clusterDir, "overlay")
	if err := os.MkdirAll(overlayDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.Chmod(snap, 0o000); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(snap, 0o700) })

	stdout, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, commandList)
	if err == nil || stdout != "" || err.Error() != "failed to read "+snap+
		"\n  caused by: Permission denied (os error 13)" {
		t.Fatalf("unreadable snapshot list stdout=%q err=%v", stdout, err)
	}

	stdout, _, err = executeCompatCLI(quietFlag, jsonFlag, configFlag, cfg, commandSnapshot, verifyCommand)
	if err == nil || !strings.Contains(stdout, `"ok": false`) ||
		!strings.Contains(stdout, "Permission denied (os error 13)") {
		t.Fatalf("unreadable snapshot verify stdout=%q err=%v", stdout, err)
	}

	if err = os.Chmod(snap, 0o700); err != nil {
		t.Fatal(err)
	}

	if err = os.Chmod(overlayDir, 0o000); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.Chmod(overlayDir, 0o700) })

	stdout, _, err = executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, commandList)
	if err == nil || stdout != "" || err.Error() != "failed to read "+overlayDir+
		"\n  caused by: Permission denied (os error 13)" {
		t.Fatalf("unreadable overlay list stdout=%q err=%v", stdout, err)
	}
}
