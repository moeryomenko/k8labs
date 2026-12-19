package snapshot

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func metadataTestDocument() map[string]any {
	return map[string]any{
		testKeySchema:      2,
		testKeyID:          fixtureSnapshotID,
		testKeyCluster:     "c",
		testKeyKindCluster: fieldKind,
		testKeyCreatedAt:   1,
		testKeyStatus:      statusComplete,
		testKeyToolVersion: testValueTest,
		testKeyPaths: map[string]any{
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
		testKeyFiles: []any{},
	}
}

func marshalMetadataDocument(t *testing.T, document map[string]any) []byte {
	t.Helper()

	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}

	return encoded
}

func mutateMetadataDocument(t *testing.T, change func(map[string]any)) []byte {
	t.Helper()

	document := metadataTestDocument()
	change(document)

	return marshalMetadataDocument(t, document)
}

func TestDecodeMetadataAcceptsValidDocumentsAndDefaults(t *testing.T) {
	document := metadataTestDocument()
	encoded := marshalMetadataDocument(t, document)

	metadata, err := DecodeMetadata(encoded)
	if err != nil {
		t.Fatal(err)
	}

	if err = ValidateMetadata(metadata); err != nil {
		t.Fatal(err)
	}

	if metadata.RestorePath != etcdKey {
		t.Fatalf("default restore path = %q", metadata.RestorePath)
	}

	for _, path := range []string{etcdKey, testKindRecreate} {
		document := metadataTestDocument()
		document["restore_path"] = path

		metadata, err = DecodeMetadata(marshalMetadataDocument(t, document))
		if err != nil || ValidateMetadata(metadata) != nil || metadata.RestorePath != path {
			t.Fatalf("restore path %q: metadata=%+v err=%v", path, metadata, err)
		}
	}

	document = metadataTestDocument()
	document[testKeyPaths].(map[string]any)[testKeyKindPKI] = nil

	document[testKeyKindPKI] = nil
	if metadata, err = DecodeMetadata(marshalMetadataDocument(t, document)); err != nil ||
		ValidateMetadata(metadata) != nil {
		t.Fatalf("null optional fields rejected: %v", err)
	}
}

func TestDecodeMetadataRejectsInvalidShapesAndEnums(t *testing.T) {
	cases := []struct {
		name   string
		change func(map[string]any)
		want   string
	}{
		{"missing schema", func(d map[string]any) { delete(d, testKeySchema) }, "missing field `schema_version`"},
		{testUnknownField, func(d map[string]any) { d["unexpected"] = true }, testUnknownField},
		{
			"missing paths capi",
			func(d map[string]any) { delete(d[testKeyPaths].(map[string]any), testKeyCAPIState) },
			"missing field `capi_state`",
		},
		{
			"missing etcd member",
			func(d map[string]any) { delete(d[etcdKey].(map[string]any), testKeyMember) },
			"missing field `member`",
		},
		{
			"etcd wrong type",
			func(d map[string]any) { d[etcdKey].(map[string]any)[testKeyRevision] = "nope" },
			testCannotUnmarshal,
		},
		{"etcd unknown field", func(d map[string]any) { d[etcdKey].(map[string]any)[testKeyExtra] = true }, testUnknownField},
		{
			"missing kind node",
			func(d map[string]any) { delete(d[fieldKind].(map[string]any), testKeyNode) },
			"missing field `node`",
		},
		{
			"bad status",
			func(d map[string]any) { d[testKeyStatus] = testBogus },
			"unknown variant `bogus`, expected `complete` or `failed`",
		},
		{
			"bad restore path",
			func(d map[string]any) { d["restore_path"] = testBogus },
			"unknown variant `bogus`, expected `etcd` or `kind-recreate`",
		},
		{"null restore path", func(d map[string]any) { d["restore_path"] = nil }, "unknown variant"},
		{"null files", func(d map[string]any) { d[testKeyFiles] = nil }, "invalid type: null, expected a sequence"},
		{"files wrong type", func(d map[string]any) { d[testKeyFiles] = map[string]any{} }, testCannotUnmarshal},
		{"file missing sha", func(d map[string]any) {
			d[testKeyFiles] = []any{map[string]any{nameKey: testEtcdFile, sizeKey: 1}}
		}, "missing field `sha256`"},
		{
			"paths kind pki wrong type",
			func(d map[string]any) { d[testKeyPaths].(map[string]any)[testKeyKindPKI] = 5 },
			testCannotUnmarshal,
		},
		{"pki unknown field", func(d map[string]any) {
			d[testKeyPaths].(map[string]any)[testKeyKindPKI] = testKindPKIFile
			d[testKeyKindPKI] = map[string]any{
				fileKey: testKindPKIFile, testKeyNodeIP: testNodeIPValue, testKeyPaths: []string{testArchivedPath},
				sizeKey: 1, sha256Key: "0" + strings.Repeat("0", 63), testKeyExtra: true,
			}
		}, testUnknownField},
		{"pki null compression", func(d map[string]any) {
			d[testKeyPaths].(map[string]any)[testKeyKindPKI] = testKindPKIFile
			d[testKeyKindPKI] = map[string]any{
				fileKey: testKindPKIFile, testKeyNodeIP: testNodeIPValue, testKeyPaths: []string{testArchivedPath},
				sizeKey: 1, sha256Key: "0" + strings.Repeat("0", 63), testKeyCompression: nil,
			}
		}, "invalid type: null, expected a string"},
		{"pki wrong compression type", func(d map[string]any) {
			d[testKeyPaths].(map[string]any)[testKeyKindPKI] = testKindPKIFile
			d[testKeyKindPKI] = map[string]any{
				fileKey: testKindPKIFile, testKeyNodeIP: testNodeIPValue, testKeyPaths: []string{testArchivedPath},
				sizeKey: 1, sha256Key: "0" + strings.Repeat("0", 63), testKeyCompression: 5,
			}
		}, testCannotUnmarshal},
		{"disks wrong copy mode", func(d map[string]any) {
			d[testKeyVMDisks] = []any{map[string]any{
				testKeyMachine: "md-0", testKeySource: "/src", fileKey: "vm-md-0.qcow2",
				testKeyCopyMode: testBogus, sizeKey: 1, sha256Key: strings.Repeat("0", 64),
			}}
		}, "unknown variant `bogus`, expected `reflink` or `full`"},
		{"null disks", func(d map[string]any) { d[testKeyVMDisks] = nil }, "invalid type: null, expected a sequence"},
		{"dependency unknown field", func(d map[string]any) {
			d[testKeyDependencies] = []any{map[string]any{
				testKeyMachine: "md-0", testKeyOverlay: "overlay/md-0.qcow2",
				testKeySnapshot: fixtureSnapshotID, testKeyExtra: true,
			}}
		}, testUnknownField},
		{"restore missing detail", func(d map[string]any) {
			d["restores"] = []any{map[string]any{
				"restored_at": 1, "succeeded": true, "mode": etcdKey,
			}}
		}, "missing field `detail`"},
		{"note wrong type", func(d map[string]any) { d["note"] = 5 }, testCannotUnmarshal},
		{"trailing json", nil, "trailing JSON"},
		{"invalid json", nil, "invalid character"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var encoded []byte

			switch tc.name {
			case "trailing json":
				encoded = append(marshalMetadataDocument(t, metadataTestDocument()), []byte(" trailing")...)
			case "invalid json":
				encoded = []byte("{not json")
			default:
				encoded = mutateMetadataDocument(t, tc.change)
			}

			if _, err := DecodeMetadata(encoded); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestValidateMetadataReportsLegacyProblems(t *testing.T) {
	base, err := DecodeMetadata(marshalMetadataDocument(t, metadataTestDocument()))
	if err != nil {
		t.Fatal(err)
	}

	sha := strings.Repeat("0", 64)
	pki := func(file, digest string, paths []string) json.RawMessage {
		encoded, marshalErr := json.Marshal(map[string]any{
			fileKey: file, testKeyNodeIP: testNodeIPValue, testKeyPaths: paths,
			sizeKey: 1, sha256Key: digest, testKeyCompression: "none",
		})
		if marshalErr != nil {
			t.Fatal(marshalErr)
		}

		return encoded
	}

	cases := []struct {
		name   string
		mutate func(*Metadata)
		want   string
	}{
		{
			"schema version",
			func(m *Metadata) { m.SchemaVersion = 1 },
			"schema_version 1 is not supported; this build requires 2",
		},
		{"invalid id", func(m *Metadata) { m.ID = testInvalidID }, `id "not-an-id" is not a snapshot id`},
		{"empty cluster", func(m *Metadata) { m.Cluster = "" }, "cluster must not be empty"},
		{"empty kind cluster", func(m *Metadata) { m.KindCluster = "" }, "kind_cluster must not be empty"},
		{"empty paths", func(m *Metadata) { m.Paths.CAPIState = "" }, "paths must name every restoration input"},
		{"pki file mismatch", func(m *Metadata) {
			path := testKindPKIFile
			m.Paths.KindPKI = &path
			m.KindPKI = pki("other.tar", sha, []string{testArchivedPath})
		}, "kind_pki.file must name the archive paths.kind_pki records"},
		{"pki malformed sha", func(m *Metadata) {
			path := testKindPKIFile
			m.Paths.KindPKI = &path
			m.KindPKI = pki(testKindPKIFile, "abc", []string{testArchivedPath})
		}, "kind-pki.tar has a malformed SHA-256"},
		{"pki empty paths", func(m *Metadata) {
			path := testKindPKIFile
			m.Paths.KindPKI = &path
			m.KindPKI = pki(testKindPKIFile, sha, []string{})
		}, "kind_pki.paths must list the archived directories"},
		{"empty etcd member", func(m *Metadata) {
			m.Etcd = json.RawMessage(
				`{"file":"etcd.db","member":"","peer_url":"p","endpoint":"e","revision":1,"keys":1,"size":1,"server_version":"v"}`,
			)
		}, "etcd.member is required for `etcdutl snapshot restore --name`"},
		{"duplicate record", func(m *Metadata) {
			m.Files = []File{{Name: testEtcdFile, Size: 1, SHA256: sha}, {Name: testEtcdFile, Size: 1, SHA256: sha}}
		}, "etcd.db is recorded more than once"},
		{"malformed sha", func(m *Metadata) {
			m.Files = []File{{Name: testEtcdFile, Size: 1, SHA256: "xyz"}}
		}, "etcd.db has a malformed SHA-256"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metadata := base
			tc.mutate(&metadata)

			if err := ValidateMetadata(metadata); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func validJournalDocument() map[string]any {
	return map[string]any{
		testKeySchema:    1,
		testKeySnapshot:  fixtureSnapshotID,
		testKeyCluster:   "c",
		"pid":            1,
		"started_at":     100,
		"updated_at":     101,
		"phase":          "running",
		"last_completed": etcdKey,
		"current":        testKeyKindConfig,
		"steps":          map[string]uint64{etcdKey: 100},
		"error":          nil,
	}
}

func marshalJournalDocument(t *testing.T, document map[string]any) []byte {
	t.Helper()

	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}

	return encoded
}

func TestDecodeJournalRejectsInvalidShapesAndEnums(t *testing.T) {
	valid := marshalJournalDocument(t, validJournalDocument())

	journal, err := DecodeJournal(valid)
	if err != nil || journal.Current != testKeyKindConfig || journal.LastCompleted != etcdKey {
		t.Fatalf("valid journal = %+v err=%v", journal, err)
	}

	for _, tc := range []struct {
		name   string
		change func(map[string]any)
		want   string
	}{
		{"missing pid", func(d map[string]any) { delete(d, "pid") }, "missing field `pid`"},
		{testUnknownField, func(d map[string]any) { d[testKeyExtra] = true }, testUnknownField},
		{"bad phase", func(d map[string]any) { d["phase"] = "weird" }, "unknown variant `weird`, expected one of `running`, `complete`, `failed`"},
		{"hyphen step", func(d map[string]any) { d["current"] = "kind-config" }, "unknown variant `kind-config`, expected one of `intent`, `etcd`, `kind_config`"},
		{"bad last step", func(d map[string]any) { d["last_completed"] = testBogus }, "unknown variant `bogus`"},
		{"null steps", func(d map[string]any) { d["steps"] = nil }, "invalid type: null, expected a map"},
		{"error number", func(d map[string]any) { d["error"] = 5 }, testCannotUnmarshal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			document := validJournalDocument()
			tc.change(document)

			if _, err := DecodeJournal(marshalJournalDocument(t, document)); err == nil ||
				!strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}

	document := validJournalDocument()
	delete(document, "steps")
	delete(document, "error")

	if _, err = DecodeJournal(marshalJournalDocument(t, document)); err != nil {
		t.Fatalf("default steps/error rejected: %v", err)
	}

	if _, err = DecodeJournal(append(valid, []byte(" trailing")...)); err == nil ||
		!strings.Contains(err.Error(), "trailing") {
		t.Fatalf("trailing journal accepted: %v", err)
	}
}

func writeValidSnapshotForRead(t *testing.T, store, id string) string {
	t.Helper()

	dir := filepath.Join(store, "c", "snapshots", id)
	contents := map[string]string{
		testEtcdFile:    "example",
		testKindFile:    "kind: Cluster\n",
		testCAPIFile:    "{}",
		testJournalFile: `{"schema_version":1,"snapshot":"` + id + `","cluster":"c","pid":1,"started_at":100,"updated_at":101,"phase":"complete","last_completed":"completed","current":"completed","steps":{},"error":null}`,
	}

	records := make([]map[string]any, 0, len(contents))
	for _, name := range []string{testEtcdFile, testKindFile, testCAPIFile, testJournalFile} {
		content := []byte(contents[name])
		writeSnapshotTestFile(t, filepath.Join(dir, name), content)
		sum := sha256.Sum256(content)
		records = append(records, map[string]any{
			nameKey: name, sizeKey: len(content), sha256Key: hex.EncodeToString(sum[:]),
		})
	}

	document := metadataTestDocument()
	document[testKeyID] = id
	document[testKeyFiles] = records
	writeSnapshotTestFile(t, filepath.Join(dir, "metadata.json"), marshalMetadataDocument(t, document))

	return dir
}

func TestStrictDocumentReadersAndConfinement(t *testing.T) {
	store := t.TempDir()
	id := fixtureSnapshotID
	dir := writeValidSnapshotForRead(t, store, id)

	metadata, err := ReadMetadata(filepath.Join(dir, "metadata.json"))
	if err != nil || metadata.ID != id {
		t.Fatalf("ReadMetadata = %+v err=%v", metadata, err)
	}

	journal, err := ReadJournal(filepath.Join(dir, testJournalFile))
	if err != nil || journal.Phase != statusComplete {
		t.Fatalf("ReadJournal = %+v err=%v", journal, err)
	}

	readMetadata, readJournal, err := ReadPublished(store, "c", id)
	if err != nil || readMetadata.ID != id || readJournal.Phase != statusComplete {
		t.Fatalf("ReadPublished = %+v %+v err=%v", readMetadata, readJournal, err)
	}

	if err = VerifySnapshot(store, "c", id); err != nil {
		t.Fatal(err)
	}

	writeSnapshotTestFile(t, filepath.Join(dir, "metadata.json"), mutateMetadataDocument(t, func(d map[string]any) {
		d[testKeyID] = id
		d["restore_path"] = testBogus
		d[testKeyFiles] = []any{}
	}))

	if _, err = ReadMetadata(filepath.Join(dir, "metadata.json")); err == nil ||
		!strings.Contains(err.Error(), "invalid snapshot metadata") {
		t.Fatalf("invalid metadata accepted: %v", err)
	}

	if err = VerifySnapshot(store, "c", id); err == nil {
		t.Fatal("VerifySnapshot accepted invalid metadata")
	}

	journalPath := filepath.Join(dir, testJournalFile)
	writeSnapshotTestFile(
		t,
		journalPath,
		[]byte(
			`{"schema_version":2,"snapshot":"`+id+`","cluster":"c","pid":1,"started_at":1,"updated_at":2,"phase":"complete","last_completed":"completed","current":"completed","steps":{},"error":null}`,
		),
	)

	if _, err = ReadJournal(journalPath); err == nil || !strings.Contains(err.Error(), "schema_version 2") {
		t.Fatalf("unsupported journal schema accepted: %v", err)
	}

	outside := filepath.Join(t.TempDir(), testJournalFile)
	writeSnapshotTestFile(t, outside, []byte(`{}`))

	if err = os.Remove(journalPath); err != nil {
		t.Fatal(err)
	}

	if err = os.Symlink(outside, journalPath); err != nil {
		t.Fatal(err)
	}

	if _, _, err = ReadPublished(store, "c", id); err == nil {
		t.Fatal("ReadPublished followed a journal symlink")
	}
}

func TestVerifyFilesAndVerifySnapshotRejectInternalSymlinks(t *testing.T) {
	dir := t.TempDir()
	payload := []byte("payload")
	writeSnapshotTestFile(t, filepath.Join(dir, "real"), payload)
	writeSnapshotTestFile(t, filepath.Join(dir, testLinkName), payload)

	if err := os.Remove(filepath.Join(dir, testLinkName)); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("real", filepath.Join(dir, testLinkName)); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(payload)

	metadata := Metadata{
		Paths: Paths{Etcd: testLinkName, KindConfig: testLinkName, CAPIState: testLinkName, Journal: testLinkName},
		Files: []File{{Name: testLinkName, Size: uint64(len(payload)), SHA256: fmt.Sprintf("%x", sum)}},
	}
	if err := VerifyFiles(dir, metadata); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("internal symlink accepted: %v", err)
	}

	store := t.TempDir()
	snapshotDir := writeValidSnapshotForRead(t, store, fixtureSnapshotID)
	outside := filepath.Join(t.TempDir(), "metadata.json")

	realMetadata, err := os.ReadFile(filepath.Join(snapshotDir, "metadata.json"))
	if err != nil {
		t.Fatal(err)
	}

	writeSnapshotTestFile(t, outside, realMetadata)

	if err = os.Remove(filepath.Join(snapshotDir, "metadata.json")); err != nil {
		t.Fatal(err)
	}

	if err = os.Symlink(outside, filepath.Join(snapshotDir, "metadata.json")); err != nil {
		t.Fatal(err)
	}

	if err = VerifySnapshot(store, "c", fixtureSnapshotID); err == nil {
		t.Fatal("VerifySnapshot followed metadata symlink")
	}
}

func TestValidSnapshotIDFormats(t *testing.T) {
	for _, valid := range []string{
		fixtureSnapshotID, "2025-12-31T23-59-59Z", "2024-02-29T00-00-00Z", "1970-01-01T00-00-00Z",
	} {
		if !validSnapshotID(valid) {
			t.Errorf("validSnapshotID(%q) = false", valid)
		}
	}

	for _, invalid := range []string{
		"", testInvalidID, "2026-01-02-03-04-05Z", "2026-13-02T03-04-05Z",
		"2026-00-02T03-04-05Z", "2026-01-00T03-04-05Z", "2026-01-02T03:04:05Z",
		"2026-01-02T03-04-05", "2026-01-02T03-04-05+01", "../escape", "2024-02-30T00-00-00Z",
	} {
		if validSnapshotID(invalid) {
			t.Errorf("validSnapshotID(%q) = true", invalid)
		}
	}
}

func TestVerifySnapshotWithPKIArchiveAndDefaultCompression(t *testing.T) {
	store := t.TempDir()
	id := fixtureSnapshotID
	dir := writeValidSnapshotForRead(t, store, id)
	pkiContent := []byte("kind-pki-archive")
	writeSnapshotTestFile(t, filepath.Join(dir, "kind-pki.tar"), pkiContent)
	metadataPath := filepath.Join(dir, "metadata.json")

	data, err := os.ReadFile(metadataPath)
	if err != nil {
		t.Fatal(err)
	}

	var document map[string]any
	if err = json.Unmarshal(data, &document); err != nil {
		t.Fatal(err)
	}

	document[testKeyPaths].(map[string]any)[testKeyKindPKI] = testKindPKIFile
	document[testKeyKindPKI] = map[string]any{
		fileKey:       testKindPKIFile,
		testKeyNodeIP: testNodeIPValue,
		testKeyPaths:  []any{testArchivedPath},
		sizeKey:       len(pkiContent),
		sha256Key:     fmt.Sprintf("%x", sha256.Sum256(pkiContent)),
	}
	document["restore_path"] = testKindRecreate
	records := document[testKeyFiles].([]any)
	records = append(records, map[string]any{
		nameKey: testKindPKIFile, sizeKey: len(pkiContent),
		sha256Key: fmt.Sprintf("%x", sha256.Sum256(pkiContent)),
	})
	document[testKeyFiles] = records

	encoded, err := json.Marshal(document)
	if err != nil {
		t.Fatal(err)
	}

	writeSnapshotTestFile(t, metadataPath, encoded)

	metadata, err := ReadMetadata(metadataPath)
	if err != nil || metadata.RestorePath != testKindRecreate {
		t.Fatalf("metadata=%+v err=%v", metadata, err)
	}

	if err = VerifySnapshot(store, "c", id); err != nil {
		t.Fatalf("VerifySnapshot with PKI archive: %v", err)
	}
}

func TestVerifySnapshotAcceptsRedundantPKIPathWithoutArchiveRecord(t *testing.T) {
	for _, path := range []string{testKindPKIFile, ""} {
		store := t.TempDir()
		dir := writeValidSnapshotForRead(t, store, fixtureSnapshotID)
		metadataPath := filepath.Join(dir, "metadata.json")

		data, err := os.ReadFile(metadataPath)
		if err != nil {
			t.Fatal(err)
		}

		var document map[string]any
		if err = json.Unmarshal(data, &document); err != nil {
			t.Fatal(err)
		}

		document[testKeyPaths].(map[string]any)[testKeyKindPKI] = path

		encoded, err := json.Marshal(document)
		if err != nil {
			t.Fatal(err)
		}

		writeSnapshotTestFile(t, metadataPath, encoded)

		if err = VerifySnapshot(store, "c", fixtureSnapshotID); err != nil {
			t.Fatalf("path %q: VerifySnapshot rejected: %v", path, err)
		}
	}
}
