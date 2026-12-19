package create

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMetadataRoundTripsThroughJSON(t *testing.T) {
	directory := preparedMetadataDir(t)

	read, err := ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	if read.ID != testID || read.Etcd.Member != testNodeName ||
		read.Kind.Name != testKindCluster || len(read.Files) != 4 {
		t.Fatalf("read metadata = %+v", read)
	}

	data, err := os.ReadFile(filepath.Join(directory, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	for _, key := range []string{
		`"schema_version": 2`,
		`"id": "` + testID + `"`,
		`"kind_pki": null`,
		`"restore_path": "etcd"`,
		`"vm_disks": []`,
		`"dependencies": []`,
		`"restores": []`,
	} {
		if !strings.Contains(string(data), key) {
			t.Errorf("metadata JSON missing %s:\n%s", key, data)
		}
	}
}

func TestMetadataValidationRejectsBadFields(t *testing.T) {
	directory := preparedMetadataDir(t)

	base, err := ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		mutate func(*Metadata)
		want   string
	}{
		{"schema", func(m *Metadata) { m.SchemaVersion = 1 }, "schema_version 1"},
		{"id", func(m *Metadata) { m.ID = "not-an-id" }, "not a snapshot id"},
		{"cluster", func(m *Metadata) { m.Cluster = "" }, "cluster must not be empty"},
		{"kind cluster", func(m *Metadata) { m.KindCluster = "" }, "kind_cluster must not be empty"},
		{"tool version", func(m *Metadata) { m.ToolVersion = "" }, "tool_version"},
		{"paths", func(m *Metadata) { m.Paths.Journal = "" }, "paths must name"},
		{"etcd member", func(m *Metadata) { m.Etcd.Member = "" }, "etcd.member"},
		{"duplicate file", func(m *Metadata) { m.Files = append(m.Files, m.Files[0]) }, "more than once"},
		{"bad digest", func(m *Metadata) { m.Files[0].SHA256 = "bad" }, "malformed SHA-256"},
		{"pki path mismatch", func(m *Metadata) {
			m.KindPKI = &KindPKIArchive{
				File:   KindPKIFile,
				NodeIP: testNodeIP,
				Paths:  ArchivedPaths(),
				SHA256: strings.Repeat("a", 64),
			}
		}, "kind_pki.file"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metadata := base
			tc.mutate(&metadata)

			err := metadata.Validate()
			requireErrorContains(t, err, tc.want)
		})
	}
}

func TestReadMetadataAppliesLegacyDefaults(t *testing.T) {
	directory := preparedMetadataDir(t)

	raw, err := os.ReadFile(filepath.Join(directory, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	legacy := strings.Replace(string(raw), "  \"restore_path\": \"etcd\",\n", "", 1)
	if err = os.WriteFile(filepath.Join(directory, MetadataFile), []byte(legacy), 0o600); err != nil {
		t.Fatal(err)
	}

	metadata, err := ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	if metadata.RestorePath != RestorePathEtcd {
		t.Fatalf("legacy restore path = %q", metadata.RestorePath)
	}

	metadata.KindPKI = &KindPKIArchive{
		File:   KindPKIFile,
		NodeIP: testNodeIP,
		Paths:  ArchivedPaths(),
		SHA256: strings.Repeat("a", 64),
	}
	metadata.Files = append(metadata.Files, SnapshotFile{
		Name:   KindPKIFile,
		Size:   1,
		SHA256: strings.Repeat("a", 64),
	})
	writeTestFile(t, filepath.Join(directory, KindPKIFile), "x")

	pkiFile := KindPKIFile
	metadata.Paths.KindPKI = &pkiFile

	if err = metadata.Write(directory); err != nil {
		t.Fatal(err)
	}

	raw, err = os.ReadFile(filepath.Join(directory, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	withoutCompression := strings.Replace(
		string(raw),
		",\n    \"compression\": \"none\"\n",
		"\n",
		1,
	)
	if withoutCompression == string(raw) {
		t.Fatal("compression field was not found in metadata")
	}

	if err = os.WriteFile(filepath.Join(directory, MetadataFile), []byte(withoutCompression), 0o600); err != nil {
		t.Fatal(err)
	}

	metadata, err = ReadMetadata(directory)
	if err != nil {
		t.Fatal(err)
	}

	if metadata.KindPKI == nil || metadata.KindPKI.Compression != KindPKICompression {
		t.Fatalf("legacy compression = %+v", metadata.KindPKI)
	}
}

func TestReadMetadataRejectsUnknownFieldsAndMissingFile(t *testing.T) {
	directory := preparedMetadataDir(t)

	raw, err := os.ReadFile(filepath.Join(directory, MetadataFile))
	if err != nil {
		t.Fatal(err)
	}

	unknown := strings.Replace(string(raw), `"schema_version": 2,`, `"schema_version": 2, "unexpected": true,`, 1)
	if err = os.WriteFile(filepath.Join(directory, MetadataFile), []byte(unknown), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err = ReadMetadata(directory); err == nil || !strings.Contains(err.Error(), "unexpected") {
		t.Fatalf("unknown field error = %v", err)
	}

	if _, err = ReadMetadata(t.TempDir()); err == nil {
		t.Fatal("missing metadata accepted")
	}
}

func TestRecordFileRejectsMissingAndDirectoryEntries(t *testing.T) {
	directory := t.TempDir()

	if _, err := RecordFile(directory, "missing"); err == nil {
		t.Fatal("missing file recorded")
	}

	if err := os.Mkdir(filepath.Join(directory, "dir"), 0o700); err != nil {
		t.Fatal(err)
	}

	if _, err := RecordFile(directory, "dir"); err == nil {
		t.Fatal("directory recorded")
	}

	if _, err := FileSHA256(filepath.Join(directory, "missing")); err == nil {
		t.Fatal("missing file hashed")
	}
}

func TestWriteSyncedAndSyncTree(t *testing.T) {
	directory := t.TempDir()
	nested := filepath.Join(directory, "nested")
	writeTestFile(t, filepath.Join(nested, "file"), "x")

	if err := syncTree(directory); err != nil {
		t.Fatal(err)
	}

	if err := WriteSynced(filepath.Join(directory, "state.json"), []byte("{\"ok\":true}\n")); err != nil {
		t.Fatal(err)
	}

	data, err := os.ReadFile(filepath.Join(directory, "state.json"))
	if err != nil || string(data) != "{\"ok\":true}\n" {
		t.Fatalf("state = %q, %v", data, err)
	}

	if err := os.Symlink("state.json", filepath.Join(directory, "link")); err != nil {
		t.Fatal(err)
	}

	if err := syncTree(directory); err == nil || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("symlink sync error = %v", err)
	}
}

func preparedMetadataDir(t *testing.T) string {
	t.Helper()

	directory := t.TempDir()
	writeTestFile(t, filepath.Join(directory, EtcdFile), "etcd")
	writeTestFile(t, filepath.Join(directory, KindConfigFile), testEchoPath)
	writeTestFile(t, filepath.Join(directory, CAPIStateFile), testEchoCAPI)

	journal := NewJournal(testCluster, testID, testNow)
	journal.CompleteStep(StepCompleted, StepCompleted, testNow)

	if err := journal.Write(directory); err != nil {
		t.Fatal(err)
	}

	files := make([]SnapshotFile, 0, 4)

	for _, name := range []string{EtcdFile, KindConfigFile, CAPIStateFile, JournalFile} {
		record, err := RecordFile(directory, name)
		if err != nil {
			t.Fatal(err)
		}

		files = append(files, record)
	}

	metadata := Metadata{
		SchemaVersion: SnapshotSchemaVersion,
		ID:            testID,
		Cluster:       testCluster,
		KindCluster:   testKindCluster,
		CreatedAt:     testNow,
		Status:        StatusComplete,
		ToolVersion:   "0.1.0",
		Paths:         DefaultMetadataPaths(),
		Etcd: EtcdSnapshot{
			File:          EtcdFile,
			Member:        testNodeName,
			PeerURL:       testPeerURL,
			Endpoint:      "https://127.0.0.1:2379",
			Revision:      5,
			Keys:          5,
			Size:          4,
			ServerVersion: testServerVersion,
		},
		Kind: KindClusterIdentity{
			Name:         testKindCluster,
			Node:         testNodeName,
			ConfigFile:   KindConfigFile,
			ConfigSHA256: files[1].SHA256,
		},
		RestorePath: RestorePathEtcd,
		Files:       files,
	}

	if err := metadata.Write(directory); err != nil {
		t.Fatal(err)
	}

	return directory
}
