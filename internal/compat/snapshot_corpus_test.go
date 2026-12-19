package compat

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const (
	corpusPKIFile          = "kind-pki.tar"
	corpusVMFile           = "vm-md-0.qcow2"
	corpusInvalidCalendar  = "2026-02-30T00-00-00Z"
	corpusInvalidCalendar2 = "2026-02-31T00-00-00Z"
	corpusPreEpochID       = "0000-01-01T00-00-00Z"
	corpusKeySchema        = "schema_version"
	corpusKeySnapshot      = "snapshot"
	corpusKeyCluster       = "cluster"
	corpusKeyID            = "id"
	corpusKeyFiles         = "files"
	corpusNodeIP           = "10.0.0.1"
	corpusArchivedPath     = "etc/kubernetes"
	corpusCompression      = "none"
	corpusMachine          = "md-1"
	corpusCannotUnmarshal  = "cannot unmarshal"
	corpusMissingKind      = "missing field `kind_cluster`"
	corpusBogusVariant     = "unknown variant `bogus`"
	corpusPKIMismatch      = "kind_pki.file must name the archive paths.kind_pki records"
	corpusDuplicateFile    = "etcd.db is recorded more than once"
)

func newSnapshotCorpusLab(t *testing.T) (cfg, store string) {
	t.Helper()

	dir := t.TempDir()
	t.Setenv("HOME", dir)
	store = filepath.Join(dir, "store")
	cfg = paritySnapshotConfig(t, dir, store)
	writeCompatPublishedSnapshot(t, store, labName, snapshotIDOne, 123)

	return cfg, store
}

func pkiMetadataMap(digest string) map[string]any {
	return map[string]any{
		snapTestKeyFile:        corpusPKIFile,
		snapTestKeyNodeIP:      corpusNodeIP,
		snapTestKeyPaths:       []any{corpusArchivedPath},
		snapTestKeySize:        1,
		snapTestKeySHA256:      digest,
		snapTestKeyCompression: corpusCompression,
	}
}

func TestSnapshotCorpusMetadataMutationMatrix(t *testing.T) {
	zero := strings.Repeat("0", 64)
	disk := func() map[string]any {
		return map[string]any{
			snapTestKeyMachine:  "md-0",
			snapTestKeySource:   "/src",
			snapTestKeyFile:     corpusVMFile,
			snapTestKeyCopyMode: "reflink",
			snapTestKeySize:     1,
			snapTestKeySHA256:   zero,
		}
	}

	cases := []struct {
		name       string
		change     func(map[string]any)
		wantList   string
		wantVerify string
	}{
		{
			"schema v1",
			func(m map[string]any) { m[corpusKeySchema] = 1 },
			"schema_version 1 is not supported; this build requires 2",
			"schema_version 1 is not supported; this build requires 2",
		},
		{
			"schema v3",
			func(m map[string]any) { m[corpusKeySchema] = 3 },
			"schema_version 3 is not supported; this build requires 2",
			"schema_version 3 is not supported; this build requires 2",
		},
		{
			"missing kind cluster",
			func(m map[string]any) { delete(m, snapTestKeyKindCluster) },
			corpusMissingKind,
			"missing field `kind_cluster`",
		},
		{
			"wrong schema type",
			func(m map[string]any) { m[corpusKeySchema] = "2" },
			corpusCannotUnmarshal,
			corpusCannotUnmarshal,
		},
		{
			"restore path bogus",
			func(m map[string]any) { m[snapTestKeyRestorePath] = "bogus" },
			corpusBogusVariant,
			"unknown variant `bogus`",
		},
		{
			"null pki compression",
			func(m map[string]any) {
				m[snapTestKeyPaths].(map[string]any)[snapTestKeyKindPKI] = corpusPKIFile
				pki := pkiMetadataMap(zero)
				pki[snapTestKeyCompression] = nil
				m[snapTestKeyKindPKI] = pki
			},
			"invalid type: null, expected a string",
			"invalid type: null, expected a string",
		},
		{
			"numeric pki compression",
			func(m map[string]any) {
				m[snapTestKeyPaths].(map[string]any)[snapTestKeyKindPKI] = corpusPKIFile
				pki := pkiMetadataMap(zero)
				pki[snapTestKeyCompression] = 5
				m[snapTestKeyKindPKI] = pki
			},
			corpusCannotUnmarshal,
			"cannot unmarshal",
		},
		{
			"pki path mismatch",
			func(m map[string]any) {
				m[snapTestKeyPaths].(map[string]any)[snapTestKeyKindPKI] = corpusPKIFile
				pki := pkiMetadataMap(zero)
				pki[snapTestKeyFile] = "other.tar"
				m[snapTestKeyKindPKI] = pki
			},
			corpusPKIMismatch,
			"kind_pki.file must name the archive paths.kind_pki records",
		},
		{
			"cluster mismatch",
			func(m map[string]any) { m[corpusKeyCluster] = "other" },
			"metadata: cluster other does not match k8labs",
			"invalid snapshot identity or metadata",
		},
		{
			"id mismatch",
			func(m map[string]any) { m[corpusKeyID] = snapshotIDMissing },
			"metadata: id " + snapshotIDMissing + " does not match " + snapshotIDOne,
			"invalid snapshot identity or metadata",
		},
		{
			"duplicate file",
			func(m map[string]any) {
				files := m[corpusKeyFiles].([]any)
				m[corpusKeyFiles] = append(files, files[0])
			},
			corpusDuplicateFile,
			"etcd.db is recorded more than once",
		},
		{
			"zero recorded size",
			func(m map[string]any) {
				m[corpusKeyFiles].([]any)[0].(map[string]any)[snapTestKeySize] = 0
			},
			`invalid snapshot file "etcd.db"`,
			`invalid snapshot file "etcd.db"`,
		},
		{
			"unrecorded vm disk",
			func(m map[string]any) { m[snapTestKeyVMDisks] = []any{disk()} },
			corpusVMFile + ": required input is not recorded",
			corpusVMFile + ": required input is not recorded",
		},
		{
			"bad vm disk name",
			func(m map[string]any) {
				entry := disk()
				entry[snapTestKeyFile] = "disk.qcow2"
				m[snapTestKeyVMDisks] = []any{entry}
			},
			"disk.qcow2: VM disk names must be vm-<machine>.qcow2",
			"disk.qcow2: VM disk names must be vm-<machine>.qcow2",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			listProblem, verifyOut, verifyErr := snapshotMetadataProblem(t, tc.change)
			if !strings.Contains(listProblem, tc.wantList) {
				t.Fatalf("list problem = %q, want %q", listProblem, tc.wantList)
			}

			if verifyErr == "" || !strings.Contains(verifyOut, tc.wantVerify) {
				t.Fatalf("verify out = %q err = %q, want %q", verifyOut, verifyErr, tc.wantVerify)
			}
		})
	}
}

func writeCorpusJournal(t *testing.T, snap, id, body string) {
	t.Helper()

	writeCompatJournalForTest(t, snap, body, nil)
	rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
		content, err := os.ReadFile(filepath.Join(snap, snapshotJournal))
		if err != nil {
			t.Fatal(err)
		}

		recordSnapshotFile(t, metadata, snapshotJournal, content)
	})
}

func journalCorpusBody(id, cluster, phase, last, current, schema string) string {
	return `{"schema_version":` + schema + `,"snapshot":"` + id + `","cluster":"` + cluster +
		`","pid":1,"started_at":100,"updated_at":101,"phase":"` + phase +
		`","last_completed":"` + last + `","current":"` + current + `","steps":{},"error":null}`
}

func TestSnapshotCorpusJournalMutationMatrix(t *testing.T) {
	cases := []struct {
		name     string
		body     func() string
		wantList string
	}{
		{
			"schema v2",
			func() string {
				return journalCorpusBody(snapshotIDOne, labName, statusComplete, "completed", "completed", "2")
			},
			"has schema_version 2; this build requires 1",
		},
		{
			"unknown phase",
			func() string {
				return journalCorpusBody(snapshotIDOne, labName, "weird", "completed", "completed", "1")
			},
			"unknown variant `weird`",
		},
		{
			"missing snapshot",
			func() string {
				return `{"schema_version":1,"cluster":"k8labs"}`
			},
			"missing field `snapshot`",
		},
		{
			"malformed",
			func() string { return "{not json" },
			"invalid journal",
		},
		{
			"running incomplete",
			func() string {
				return journalCorpusBody(snapshotIDOne, labName, "running", "kind_pki", "vm_disks", "1")
			},
			"journal: phase Running at the vm-disks step, so the snapshot was never completed",
		},
		{
			"failed phase",
			func() string {
				return journalCorpusBody(snapshotIDOne, labName, "failed", "etcd", "kind_config", "1")
			},
			"journal: phase Failed at the kind-config step, so the snapshot was never completed",
		},
		{
			"last not completed",
			func() string {
				return journalCorpusBody(snapshotIDOne, labName, statusComplete, "etcd", "completed", "1")
			},
			"journal: phase Complete at the completed step, so the snapshot was never completed",
		},
		{
			"extra field",
			func() string {
				return `{"schema_version":1,"snapshot":"` + snapshotIDOne + `","cluster":"` + labName +
					`","pid":1,"started_at":100,"updated_at":101,"phase":"complete","last_completed":"completed",` +
					`"current":"completed","steps":{},"error":null,"extra":true}`
			},
			"unknown field",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, store := newSnapshotCorpusLab(t)
			snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)
			writeCorpusJournal(t, snap, snapshotIDOne, tc.body())

			stdout, _, err := executeCompatCLI(
				quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
			)
			if err != nil {
				t.Fatalf("list err = %v stdout = %q", err, stdout)
			}

			var report snapshotListReport
			if err = json.Unmarshal([]byte(stdout), &report); err != nil || len(report.Entries) != 1 {
				t.Fatalf("list stdout = %q err = %v", stdout, err)
			}

			if !strings.Contains(strings.Join(report.Entries[0].Problems, "\n"), tc.wantList) {
				t.Fatalf("problems = %v, want %q", report.Entries[0].Problems, tc.wantList)
			}

			verifyOut, _, verifyErr := executeCompatCLI(
				quietFlag, configFlag, cfg, commandSnapshot, verifyCommand,
			)
			if verifyErr != nil || verifyOut != snapshotIDOne+": verified\n" {
				t.Fatalf("verify out = %q err = %v", verifyOut, verifyErr)
			}
		})
	}
}

func TestSnapshotCorpusPKIPathsOnlyAndPreEpochIDs(t *testing.T) {
	t.Run("paths kind pki without archive object verifies", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)
		snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)
		rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
			metadata[snapTestKeyPaths].(map[string]any)[snapTestKeyKindPKI] = corpusPKIFile
		})

		stdout, _, err := executeCompatCLI(
			quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
		)

		var report snapshotListReport
		if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 1 ||
			!report.Entries[0].Verified || len(report.Entries[0].Problems) != 0 {
			t.Fatalf("list stdout = %q err = %v", stdout, err)
		}

		if out, _, verifyErr := executeCompatCLI(
			quietFlag, configFlag, cfg, commandSnapshot, verifyCommand,
		); verifyErr != nil || out != snapshotIDOne+": verified\n" {
			t.Fatalf("verify out = %q err = %v", out, verifyErr)
		}
	})

	t.Run("empty paths kind pki verifies", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)
		snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)
		rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
			metadata[snapTestKeyPaths].(map[string]any)[snapTestKeyKindPKI] = ""
		})

		stdout, _, err := executeCompatCLI(
			quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
		)

		var report snapshotListReport
		if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.Entries) != 1 ||
			len(report.Entries[0].Problems) != 0 {
			t.Fatalf("list stdout = %q err = %v", stdout, err)
		}
	})

	for _, id := range []string{corpusPreEpochID, "1969-12-31T23-59-59Z"} {
		t.Run("pre-epoch "+id, func(t *testing.T) {
			cfg, store := newSnapshotCorpusLab(t)
			if err := os.MkdirAll(filepath.Join(store, labName, "snapshots", id), 0o700); err != nil {
				t.Fatal(err)
			}

			stdout, _, err := executeCompatCLI(
				quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
			)

			var report snapshotListReport
			if err != nil || json.Unmarshal([]byte(stdout), &report) != nil {
				t.Fatalf("list stdout = %q err = %v", stdout, err)
			}

			found := false

			for _, entry := range report.Entries {
				if entry.ID == id && entry.Created == 0 {
					found = true
				}
			}

			if !found {
				t.Fatalf("entries = %+v", report.Entries)
			}
		})
	}

	t.Run("invalid calendar ids stay rejected", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)
		for _, id := range []string{corpusInvalidCalendar, corpusInvalidCalendar2} {
			if err := os.MkdirAll(filepath.Join(store, labName, "snapshots", id), 0o700); err != nil {
				t.Fatal(err)
			}
		}

		stdout, _, err := executeCompatCLI(
			quietFlag, configFlag, cfg, commandSnapshot, commandList,
		)
		if err != nil || !strings.Contains(stdout, snapshotIDOne) ||
			strings.Contains(stdout, corpusInvalidCalendar) || strings.Contains(stdout, corpusInvalidCalendar2) {
			t.Fatalf("list stdout = %q err = %v", stdout, err)
		}
	})
}

func TestSnapshotCorpusDirectoryAndSymlinkDiagnostics(t *testing.T) {
	t.Run("metadata directory diagnostic", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)

		snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)
		if err := os.Remove(filepath.Join(snap, snapshotMetadata)); err != nil {
			t.Fatal(err)
		}

		if err := os.Mkdir(filepath.Join(snap, snapshotMetadata), 0o700); err != nil {
			t.Fatal(err)
		}

		want := "failed to read " + filepath.Join(snap, snapshotMetadata) +
			"\n  caused by: Is a directory (os error 21)"

		stdout, _, verifyErr := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand)
		if verifyErr == nil || !strings.Contains(stdout, want) {
			t.Fatalf("verify out = %q err = %v", stdout, verifyErr)
		}
	})

	t.Run("recorded directory diagnostic", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)

		snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)
		for _, name := range []string{snapshotCAPIFile, snapshotJournal} {
			if err := os.Remove(filepath.Join(snap, name)); err != nil {
				t.Fatal(err)
			}

			if err := os.Mkdir(filepath.Join(snap, name), 0o700); err != nil {
				t.Fatal(err)
			}
		}

		stdout, _, verifyErr := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand)
		if verifyErr == nil || !strings.Contains(stdout, snapshotCAPIFile+": SHA-256 does not match metadata") ||
			!strings.Contains(stdout, snapshotJournal+": SHA-256 does not match metadata") {
			t.Fatalf("verify out = %q err = %v", stdout, verifyErr)
		}

		listed, _, listErr := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, commandList)
		if listErr != nil || !strings.Contains(listed, "caused by: Is a directory (os error 21)") {
			t.Fatalf("list out = %q err = %v", listed, listErr)
		}
	})

	t.Run("recorded symlink remains unreadable", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)

		snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)
		if err := os.Remove(filepath.Join(snap, snapshotCAPIFile)); err != nil {
			t.Fatal(err)
		}

		if err := os.Symlink(snapshotEtcdFile, filepath.Join(snap, snapshotCAPIFile)); err != nil {
			t.Fatal(err)
		}

		before := compatTreeState(t, store)

		stdout, _, verifyErr := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand)
		if verifyErr == nil || !strings.Contains(stdout, snapshotCAPIFile+": recorded but unreadable") {
			t.Fatalf("verify out = %q err = %v", stdout, verifyErr)
		}

		if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
			t.Fatal("symlink inspection mutated store")
		}
	})

	t.Run("metadata size limit fails closed", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)

		snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)

		huge := strings.Repeat("x", snapshotReadLimit+1)
		if err := os.WriteFile(filepath.Join(snap, snapshotMetadata), []byte(huge), 0o600); err != nil {
			t.Fatal(err)
		}

		before := compatTreeState(t, store)

		stdout, _, verifyErr := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, verifyCommand)
		if verifyErr == nil || !strings.Contains(stdout, "metadata.json exceeds metadata size limit") {
			t.Fatalf("verify out = %q err = %v", stdout, verifyErr)
		}

		if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
			t.Fatal("oversized metadata inspection mutated store")
		}
	})

	for _, tc := range []struct {
		name string
		path func(store string) string
		want string
	}{
		{
			"store file error path",
			func(store string) string { return filepath.Join(store, labName, "current") },
			"",
		},
		{
			"cluster file error path",
			func(store string) string { return filepath.Join(store, labName, "current") },
			"",
		},
		{
			"snapshots file error path",
			func(store string) string { return filepath.Join(store, labName, "snapshots") },
			"",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("HOME", dir)
			store := filepath.Join(dir, "store")
			cfg := paritySnapshotConfig(t, dir, store)

			switch tc.name {
			case "store file error path":
				if err := os.WriteFile(store, []byte("not a dir"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "cluster file error path":
				if err := os.MkdirAll(store, 0o700); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(filepath.Join(store, labName), []byte("not a dir"), 0o600); err != nil {
					t.Fatal(err)
				}
			default:
				if err := os.MkdirAll(filepath.Join(store, labName), 0o700); err != nil {
					t.Fatal(err)
				}

				if err := os.WriteFile(filepath.Join(store, labName, "snapshots"), []byte("not a dir"), 0o600); err != nil {
					t.Fatal(err)
				}
			}

			_, _, err := executeCompatCLI(quietFlag, configFlag, cfg, commandSnapshot, commandList)

			want := "failed to read " + tc.path(store) + "\n  caused by: Not a directory (os error 20)"
			if err == nil || err.Error() != want {
				t.Fatalf("list err = %v, want %q", err, want)
			}
		})
	}
}

func TestSnapshotCorpusReadOnlyAndOverlayDiagnostics(t *testing.T) {
	t.Run("dangling current is reported without repair", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)
		link := filepath.Join(store, labName, "current")

		target := "snapshots/" + snapshotIDMissing
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}

		before := compatTreeState(t, store)

		stdout, _, err := executeCompatCLI(
			quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
		)

		var report snapshotListReport
		if err != nil || json.Unmarshal([]byte(stdout), &report) != nil ||
			!strings.Contains(report.CurrentLink, "is dangling") ||
			strings.Contains(report.CurrentLink, "removed by crash recovery") {
			t.Fatalf("list stdout = %q err = %v", stdout, err)
		}

		if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
			t.Fatal("list repaired dangling current")
		}

		if got, readErr := os.Readlink(link); readErr != nil || got != target {
			t.Fatalf("current target = %q err = %v", got, readErr)
		}
	})

	t.Run("malformed backing size reports offset", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)

		content := append([]byte(nil), snapshotOverlayV3Fixture("../snapshots/"+snapshotIDOne+"/vm-node.qcow2")...)
		content[16] = 0
		content[17] = 0x20
		content[18] = 0
		content[19] = 0
		overlayDir := filepath.Join(store, labName, "overlay")
		writeCompatFile(t, filepath.Join(overlayDir, "a.qcow2"), string(content))

		before := compatTreeState(t, store)
		stdout, _, err := executeCompatCLI(
			quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
		)

		var report snapshotListReport
		if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.OverlayProblems) != 1 ||
			!strings.Contains(report.OverlayProblems[0], "malformed backing_file_offset") {
			t.Fatalf("list stdout = %q err = %v", stdout, err)
		}

		if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
			t.Fatal("overlay inspection mutated store")
		}
	})

	t.Run("symlink overlay is rejected and not a pin", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)
		overlayDir := filepath.Join(store, labName, "overlay")
		writeCompatFile(t, filepath.Join(overlayDir, "target.qcow2"),
			string(snapshotOverlayV3Fixture("../snapshots/"+snapshotIDOne+"/vm-node.qcow2")))

		if err := os.Symlink("target.qcow2", filepath.Join(overlayDir, "link.qcow2")); err != nil {
			t.Fatal(err)
		}

		stdout, _, err := executeCompatCLI(
			quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat,
		)

		var report snapshotListReport
		if err != nil || json.Unmarshal([]byte(stdout), &report) != nil || len(report.OverlayProblems) != 1 ||
			!strings.Contains(report.OverlayProblems[0], "not a regular qcow2 file") ||
			len(report.Entries) != 1 || len(report.Entries[0].PinnedBy) != 1 {
			t.Fatalf("list stdout = %q err = %v", stdout, err)
		}
	})
}

func TestSnapshotCorpusPinsAndOutputPrecedence(t *testing.T) {
	t.Run("metadata dependency pin and output flags", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)
		snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)
		rewriteSnapshotMetadata(t, snap, func(metadata map[string]any) {
			metadata[snapTestKeyDependencies] = []any{map[string]any{
				snapTestKeyMachine:  corpusMachine,
				snapTestKeyOverlay:  snapTestOverlayMD1,
				snapTestKeySnapshot: snapshotIDOne,
			}}
		})

		before := compatTreeState(t, store)

		for _, args := range [][]string{
			{quietFlag, jsonFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, tableFormat},
			{quietFlag, configFlag, cfg, commandSnapshot, commandList, outputFlagName, jsonFormat},
		} {
			stdout, _, err := executeCompatCLI(args...)
			if err != nil {
				t.Fatalf("%v err = %v", args, err)
			}

			var report snapshotListReport
			if err = json.Unmarshal([]byte(stdout), &report); err != nil || len(report.Entries) != 1 ||
				len(report.Entries[0].PinnedBy) != 1 ||
				!strings.HasSuffix(report.Entries[0].PinnedBy[0], filepath.Join(snapTestKeyOverlay, "md-1.qcow2")) {
				t.Fatalf("%v stdout = %q err = %v", args, stdout, err)
			}
		}

		if after := compatTreeState(t, store); !reflect.DeepEqual(before, after) {
			t.Fatal("output inspection mutated store")
		}
	})

	t.Run("checksum mismatch verify json", func(t *testing.T) {
		cfg, store := newSnapshotCorpusLab(t)

		snap := filepath.Join(store, labName, "snapshots", snapshotIDOne)

		content := []byte("corrupt")
		if err := os.WriteFile(filepath.Join(snap, snapshotEtcdFile), content, 0o600); err != nil {
			t.Fatal(err)
		}

		stdout, _, err := executeCompatCLI(quietFlag, configFlag, cfg, jsonFlag, commandSnapshot, verifyCommand)

		var lines []verifyLine
		if err == nil || json.Unmarshal([]byte(stdout), &lines) != nil || len(lines) != 1 ||
			!strings.Contains(strings.Join(lines[0].Problems, "\n"), snapshotEtcdFile+": SHA-256 does not match metadata") {
			t.Fatalf("verify stdout = %q err = %v", stdout, err)
		}
	})
}
