package compat

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/spf13/cobra"
)

const (
	snapshotEtcdFile     = "etcd.db"
	snapshotKindFile     = "kind.yaml"
	snapshotCAPIFile     = "capi.json"
	snapshotJournal      = "journal.json"
	snapshotMetadata     = "metadata.json"
	snapshotIDOne        = "2026-10-15T12-00-00Z"
	snapshotIDMissing    = "2026-10-16T00-00-00Z"
	snapshotNodeName     = "node"
	cachePopulateCommand = "populate"
	clusterFlag          = "--cluster"
)

func executeCompatCLI(args ...string) (stdoutResult, stderrResult string, resultErr error) {
	var stdout, stderr bytes.Buffer
	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	Register(root)
	root.SetArgs(args)
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func compatRepoRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func compatBaseConfig(t *testing.T) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(compatRepoRoot(t), "k8labs.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func writeCompatConfig(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func writeCompatFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeCompatPublishedSnapshot(t *testing.T, store, cluster, id string, createdAt uint64) string {
	t.Helper()
	dir := filepath.Join(store, cluster, "snapshots", id)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	journal := fmt.Sprintf(
		`{"schema_version":1,"snapshot":%q,"cluster":%q,"pid":1,"started_at":%d,"updated_at":%d,"phase":"complete","last_completed":"completed","current":"completed","steps":{"completed":%d},"error":null}`,
		id,
		cluster,
		createdAt,
		createdAt+1,
		createdAt+1,
	)
	files := []struct{ name, data string }{
		{snapshotEtcdFile, "example"},
		{snapshotKindFile, "kind: Cluster\n"},
		{snapshotCAPIFile, "{}"},
		{snapshotJournal, journal},
	}
	type record struct {
		Name string `json:"name"`
		Size int    `json:"size"`
		SHA  string `json:"sha256"`
	}
	records := make([]record, 0, len(files))
	kindDigest := ""
	for _, file := range files {
		content := []byte(file.data)
		if err := os.WriteFile(filepath.Join(dir, file.name), content, 0o600); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(content)
		encoded := hex.EncodeToString(sum[:])
		if file.name == snapshotKindFile {
			kindDigest = encoded
		}
		records = append(records, record{file.name, len(content), encoded})
	}
	metadata := map[string]any{
		"schema_version": 2,
		"id":             id,
		"cluster":        cluster,
		"kind_cluster":   labLabel,
		"created_at":     createdAt,
		"status":         statusComplete,
		"tool_version":   "test",
		"paths": map[string]string{
			etcdLabel:     snapshotEtcdFile,
			"kind_config": snapshotKindFile,
			"capi_state":  snapshotCAPIFile,
			"journal":     snapshotJournal,
		},
		etcdLabel: map[string]any{
			"file":           snapshotEtcdFile,
			"member":         "m",
			"peer_url":       "p",
			"endpoint":       "e",
			"revision":       1,
			"keys":           1,
			"size":           7,
			"server_version": "v",
		},
		fieldKind: map[string]any{
			"name":           labLabel,
			snapshotNodeName: snapshotNodeName,
			"config_file":    snapshotKindFile,
			"config_sha256":  kindDigest,
		},
		"restore_path": etcdLabel,
		"files":        records,
	}
	encoded, err := json.Marshal(metadata)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, snapshotMetadata), encoded, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func compatTreeState(t *testing.T, root string) []string {
	t.Helper()
	var state []string
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		state = append(state, fmt.Sprintf("%s:%s:%d:%d", rel, info.Mode(), info.Size(), info.ModTime().UnixNano()))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(state)
	return state
}
