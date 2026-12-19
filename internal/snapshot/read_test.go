package snapshot

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifyFiles(t *testing.T) {
	dir := t.TempDir()

	b := []byte(testKeySnapshot)
	if err := os.WriteFile(filepath.Join(dir, dataLabel), b, 0o600); err != nil {
		t.Fatal(err)
	}

	sum := sha256.Sum256(b)

	m := Metadata{
		Paths: Paths{Etcd: dataLabel, KindConfig: dataLabel, CAPIState: dataLabel, Journal: dataLabel},
		Files: []File{{Name: dataLabel, Size: uint64(len(b)), SHA256: fmt.Sprintf("%x", sum)}},
	}
	if err := VerifyFiles(dir, m); err != nil {
		t.Fatal(err)
	}

	m.Files[0].SHA256 = "bad"
	if VerifyFiles(dir, m) == nil {
		t.Fatal("checksum accepted")
	}

	m.Files[0].Name = "../escape"
	if VerifyFiles(dir, m) == nil {
		t.Fatal("traversal accepted")
	}
}

func TestJournalVersions(t *testing.T) {
	path := filepath.Join(t.TempDir(), testJournalFile)

	journal := `{"schema_version":1,"snapshot":"s","cluster":"c","pid":1,"started_at":100,"updated_at":101,"phase":"running","last_completed":"intent","current":"etcd","steps":{},"error":null}`
	if err := os.WriteFile(path, []byte(journal), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadJournal(path); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(path, []byte(strings.Replace(journal, `"schema_version":1`, `"schema_version":2`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}

	if _, err := ReadJournal(path); err == nil {
		t.Fatal("unknown version accepted")
	}
}

func TestVerifySnapshotConfinementAndIdentity(t *testing.T) {
	store := t.TempDir()
	id := fixtureSnapshotID

	dir := filepath.Join(store, "c", "snapshots", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}

	payload := []byte("content")

	sum := sha256.Sum256(payload)
	if err := os.WriteFile(filepath.Join(dir, fileKey), payload, 0o600); err != nil {
		t.Fatal(err)
	}

	m := Metadata{
		SchemaVersion: 2,
		ID:            id,
		Cluster:       "c",
		Status:        statusComplete,
		KindCluster:   fieldKind,
		ToolVersion:   testValueTest,
		Paths:         Paths{Etcd: fileKey, KindConfig: fileKey, CAPIState: fileKey, Journal: fileKey},
		Etcd: []byte(
			`{"file":"file","member":"m","peer_url":"p","endpoint":"e","revision":1,"keys":1,"size":1,"server_version":"v"}`,
		),
		Kind:  []byte(`{"name":"kind","node":"node","config_file":"file","config_sha256":"x"}`),
		Files: []File{{Name: fileKey, Size: uint64(len(payload)), SHA256: fmt.Sprintf("%x", sum)}},
	}

	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}

	if err = os.WriteFile(filepath.Join(dir, "metadata.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}

	if err = VerifySnapshot(store, "c", id); err != nil {
		t.Fatal(err)
	}

	if err = VerifySnapshot(store, "c", "../s"); err == nil {
		t.Fatal("accepted traversal")
	}

	if err = os.Remove(filepath.Join(dir, fileKey)); err != nil {
		t.Fatal(err)
	}

	outside := filepath.Join(t.TempDir(), "outside")
	if err = os.WriteFile(outside, payload, 0o600); err != nil {
		t.Fatal(err)
	}

	if err = os.Symlink(outside, filepath.Join(dir, fileKey)); err != nil {
		t.Fatal(err)
	}

	if err = VerifySnapshot(store, "c", id); err == nil {
		t.Fatal("accepted escaping symlink")
	}
}
