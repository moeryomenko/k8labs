// Package snapshot provides read-only access to legacy snapshot documents.
package snapshot

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type File struct {
	Name   string `json:"name"`
	Size   uint64 `json:"size"`
	SHA256 string `json:"sha256"`
}
type Paths struct {
	Etcd       string  `json:"etcd"`
	KindPKI    *string `json:"kind_pki"`
	KindConfig string  `json:"kind_config"`
	CAPIState  string  `json:"capi_state"`
	Journal    string  `json:"journal"`
}
type Metadata struct {
	SchemaVersion int             `json:"schema_version"`
	ID            string          `json:"id"`
	Cluster       string          `json:"cluster"`
	KindCluster   string          `json:"kind_cluster"`
	CreatedAt     uint64          `json:"created_at"`
	Status        string          `json:"status"`
	ToolVersion   string          `json:"tool_version"`
	Paths         Paths           `json:"paths"`
	Etcd          json.RawMessage `json:"etcd"`
	Kind          json.RawMessage `json:"kind"`
	KindPKI       json.RawMessage `json:"kind_pki"`
	RestorePath   string          `json:"restore_path"`
	Files         []File          `json:"files"`
	VMDisks       json.RawMessage `json:"vm_disks"`
	Dependencies  json.RawMessage `json:"dependencies"`
	Restores      json.RawMessage `json:"restores"`
	Note          *string         `json:"note"`
}
type Journal struct {
	SchemaVersion int               `json:"schema_version"`
	Snapshot      string            `json:"snapshot"`
	Cluster       string            `json:"cluster"`
	PID           uint32            `json:"pid"`
	StartedAt     uint64            `json:"started_at"`
	UpdatedAt     uint64            `json:"updated_at"`
	Phase         string            `json:"phase"`
	LastCompleted string            `json:"last_completed"`
	Current       string            `json:"current"`
	Steps         map[string]uint64 `json:"steps"`
	Error         *string           `json:"error"`
}

func decode(data []byte, target any) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()

	if err := d.Decode(target); err != nil {
		return err
	}

	var extra any
	if err := d.Decode(&extra); err != io.EOF {
		return fmt.Errorf("trailing JSON")
	}

	return nil
}

func ReadMetadata(path string) (Metadata, error) {
	var m Metadata

	b, err := os.ReadFile(path)
	if err != nil {
		return m, err
	}

	if err := decode(b, &m); err != nil {
		return m, err
	}

	if invalidMetadataIdentity(&m) || len(m.Kind) == 0 {
		return m, fmt.Errorf("invalid snapshot v2 metadata")
	}

	if err := validateNested(m); err != nil {
		return m, err
	}

	return m, nil
}

func invalidMetadataIdentity(m *Metadata) bool {
	return m.SchemaVersion != 2 || m.ID == "" || m.Cluster == "" ||
		(m.Status != statusComplete && m.Status != statusFailed) ||
		m.Paths.Etcd == "" ||
		m.Paths.KindConfig == "" ||
		m.Paths.CAPIState == "" ||
		m.Paths.Journal == "" ||
		len(m.Etcd) == 0
}

func ReadJournal(path string) (Journal, error) {
	var j Journal

	b, err := os.ReadFile(path)
	if err != nil {
		return j, err
	}

	if err := decode(b, &j); err != nil {
		return j, err
	}

	if j.SchemaVersion != 1 || j.Snapshot == "" || j.Cluster == "" || j.Phase == "" {
		return j, fmt.Errorf("invalid snapshot journal v1")
	}

	return j, nil
}

// VerifyFiles refuses traversal and symlinks, and never modifies a snapshot.
func VerifyFiles(dir string, m Metadata) (result error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, root.Close()) }()

	return verifyRoot(root, m)
}

func verifyRoot(root *os.Root, m Metadata) error {
	seen := map[string]bool{}
	for _, entry := range m.Files {
		if invalidSnapshotEntry(entry) || seen[entry.Name] || entry.Size == 0 {
			return fmt.Errorf("invalid snapshot file %q", entry.Name)
		}

		seen[entry.Name] = true

		f, err := root.OpenFile(entry.Name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			return err
		}

		stat, err := f.Stat()
		if err != nil {
			return errors.Join(err, f.Close())
		}

		if !stat.Mode().IsRegular() {
			return errors.Join(fmt.Errorf("not a regular snapshot file: %s", entry.Name), f.Close())
		}

		if err := verifySnapshotFile(entry, f); err != nil {
			return err
		}
	}

	return validateRequiredSnapshotFiles(m, seen)
}

func invalidSnapshotEntry(entry File) bool {
	return entry.Name == "" || filepath.IsAbs(entry.Name) || filepath.Clean(entry.Name) != entry.Name ||
		entry.Name == ".." ||
		strings.HasPrefix(entry.Name, "../")
}

func verifySnapshotFile(entry File, f *os.File) error {
	h := sha256.New()
	n, copyErr := io.Copy(h, f)
	closeErr := f.Close()

	if copyErr != nil {
		return copyErr
	}

	if closeErr != nil {
		return closeErr
	}

	if n < 0 {
		return fmt.Errorf("invalid snapshot byte count: %s", entry.Name)
	}

	if uint64(n) != entry.Size || hex.EncodeToString(h.Sum(nil)) != entry.SHA256 {
		return fmt.Errorf("snapshot checksum mismatch: %s", entry.Name)
	}

	return nil
}

func validateRequiredSnapshotFiles(m Metadata, seen map[string]bool) error {
	required := []string{m.Paths.Etcd, m.Paths.KindConfig, m.Paths.CAPIState, m.Paths.Journal}
	if m.Paths.KindPKI != nil {
		required = append(required, *m.Paths.KindPKI)
	}

	var pki struct {
		File string `json:"file"`
	}
	if len(m.KindPKI) > 0 && string(m.KindPKI) != "null" {
		if err := json.Unmarshal(m.KindPKI, &pki); err != nil || pki.File == "" {
			return fmt.Errorf("invalid PKI metadata")
		}

		required = append(required, pki.File)
	}

	return validateSnapshotContents(m, seen, required)
}

func validateSnapshotContents(m Metadata, seen map[string]bool, required []string) error {
	for _, name := range required {
		if name == "" || !seen[name] {
			return fmt.Errorf("required file not recorded: %s", name)
		}
	}

	var disks []struct {
		File string `json:"file"`
	}
	if len(m.VMDisks) > 0 {
		if err := json.Unmarshal(m.VMDisks, &disks); err != nil {
			return err
		}
	}

	for _, disk := range disks {
		if !strings.HasPrefix(disk.File, "vm-") || !strings.HasSuffix(disk.File, ".qcow2") || !seen[disk.File] {
			return fmt.Errorf("invalid disk record: %s", disk.File)
		}
	}

	return nil
}

// VerifySnapshot checks one published directory through a confined root.
func VerifySnapshot(store, cluster, id string) (result error) {
	if invalidSnapshotIdentity(cluster, id) {
		return fmt.Errorf("invalid snapshot identity")
	}

	outer, err := os.OpenRoot(store)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, outer.Close()) }()

	base, err := outer.OpenRoot(filepath.Join(cluster, "snapshots"))
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, base.Close()) }()

	root, err := base.OpenRoot(id)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, root.Close()) }()

	file, err := root.OpenFile("metadata.json", os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return err
	}

	data, err := io.ReadAll(io.LimitReader(file, 4<<20))
	closeErr := file.Close()

	if err != nil {
		return err
	}

	if closeErr != nil {
		return closeErr
	}

	return validateSnapshotMetadata(cluster, id, root, data)
}

func invalidSnapshotIdentity(cluster, id string) bool {
	return id == "" || id == "." || id == ".." || filepath.Base(id) != id || cluster == "" ||
		filepath.Base(cluster) != cluster ||
		cluster == ".."
}

func validateSnapshotMetadata(cluster, id string, root *os.Root, data []byte) error {
	var m Metadata
	if err := decode(data, &m); err != nil {
		return err
	}

	if m.SchemaVersion != 2 || m.ID != id || m.Cluster != cluster ||
		(m.Status != statusComplete && m.Status != statusFailed) ||
		len(m.Etcd) == 0 ||
		len(m.Kind) == 0 {
		return fmt.Errorf("invalid snapshot identity or metadata")
	}

	if err := validateNested(m); err != nil {
		return err
	}

	return verifyRoot(root, m)
}

func validateNested(m Metadata) error {
	if m.KindCluster == "" || m.ToolVersion == "" {
		return fmt.Errorf("missing snapshot identity")
	}

	for _, item := range []struct {
		data json.RawMessage
		keys []string
	}{{m.Etcd, []string{fileKey, "member", "peer_url", "endpoint", "revision", "keys", "size", "server_version"}}, {m.Kind, []string{"name", "node", "config_file", "config_sha256"}}} {
		var obj map[string]json.RawMessage
		if err := json.Unmarshal(item.data, &obj); err != nil || obj == nil {
			return fmt.Errorf("invalid snapshot object")
		}

		for _, key := range item.keys {
			if _, ok := obj[key]; !ok {
				return fmt.Errorf("missing snapshot field %s", key)
			}
		}
	}

	return nil
}

// ReadPublished opens metadata and journal under the configured store root.
func ReadPublished(store, cluster, id string) (metadata Metadata, journal Journal, result error) {
	var (
		m Metadata
		j Journal
	)
	if invalidPublishedIdentity(id, cluster) {
		return m, j, fmt.Errorf("invalid snapshot identity")
	}

	outer, err := os.OpenRoot(store)
	if err != nil {
		return m, j, err
	}

	defer func() { result = errors.Join(result, outer.Close()) }()

	root, err := outer.OpenRoot(filepath.Join(cluster, "snapshots", id))
	if err != nil {
		return m, j, err
	}

	defer func() { result = errors.Join(result, root.Close()) }()

	return readPublishedRoot(cluster, id, root)
}

func invalidPublishedIdentity(id, cluster string) bool {
	return id == "" || filepath.Base(id) != id || id == "." || id == ".." || cluster == "" ||
		filepath.Base(cluster) != cluster ||
		cluster == ".."
}

func readPublishedRoot(cluster, id string, root *os.Root) (m Metadata, j Journal, err error) {
	b, err := readPublishedFile(root, "metadata.json")
	if err != nil {
		return m, j, err
	}

	if err := decode(b, &m); err != nil {
		return m, j, err
	}

	if err := validatePublishedMetadata(cluster, id, m); err != nil {
		return m, j, err
	}

	if m.Paths.Journal == "" {
		return m, j, fmt.Errorf("missing journal path")
	}

	b, err = readPublishedFile(root, m.Paths.Journal)
	if err != nil {
		return m, j, err
	}

	if err := decode(b, &j); err != nil {
		return m, j, err
	}

	if err := validatePublishedJournal(cluster, id, j); err != nil {
		return m, j, err
	}

	return m, j, nil
}

func readPublishedFile(root *os.Root, name string) (data []byte, result error) {
	f, err := root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { result = errors.Join(result, f.Close()) }()

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular snapshot file: %s", name)
	}

	return io.ReadAll(io.LimitReader(f, 4<<20))
}

func validatePublishedMetadata(cluster, id string, m Metadata) error {
	if m.SchemaVersion != 2 || m.ID != id || m.Cluster != cluster ||
		(m.Status != statusComplete && m.Status != statusFailed) {
		return fmt.Errorf("invalid snapshot metadata identity")
	}

	return validateNested(m)
}

func validatePublishedJournal(cluster, id string, j Journal) error {
	if j.SchemaVersion != 1 || j.Snapshot != id || j.Cluster != cluster || j.Phase == "" {
		return fmt.Errorf("invalid journal identity")
	}

	return nil
}
