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
	"slices"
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

// RecoveryIdentity identifies the original management and workload APIs.
type RecoveryIdentity struct {
	ManagementUID string `json:"management_uid"`
	ClusterUID    string `json:"cluster_uid"`
	WorkloadUID   string `json:"workload_uid"`
}

func (i RecoveryIdentity) Valid() bool {
	return i.ManagementUID != "" && i.ClusterUID != "" && i.WorkloadUID != "" &&
		i.ManagementUID != i.WorkloadUID
}

type Metadata struct {
	SchemaVersion int               `json:"schema_version"`
	ID            string            `json:"id"`
	Cluster       string            `json:"cluster"`
	KindCluster   string            `json:"kind_cluster"`
	CreatedAt     uint64            `json:"created_at"`
	Status        string            `json:"status"`
	ToolVersion   string            `json:"tool_version"`
	Paths         Paths             `json:"paths"`
	Etcd          json.RawMessage   `json:"etcd"`
	Kind          json.RawMessage   `json:"kind"`
	KindPKI       json.RawMessage   `json:"kind_pki"`
	RestorePath   string            `json:"restore_path,omitempty"`
	Files         []File            `json:"files"`
	VMDisks       json.RawMessage   `json:"vm_disks,omitempty"`
	Dependencies  json.RawMessage   `json:"dependencies,omitempty"`
	Restores      json.RawMessage   `json:"restores,omitempty"`
	Note          *string           `json:"note"`
	Recovery      *RecoveryIdentity `json:"recovery,omitempty"`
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
	b, err := os.ReadFile(path)
	if err != nil {
		return Metadata{}, err
	}

	m, err := DecodeMetadata(b)
	if err != nil {
		return m, fmt.Errorf("invalid snapshot metadata %s: %w", path, err)
	}

	if err := ValidateMetadata(m); err != nil {
		return m, err
	}

	return m, nil
}

func ReadJournal(path string) (Journal, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return Journal{}, err
	}

	j, err := DecodeJournal(b)
	if err != nil {
		return j, fmt.Errorf("invalid journal %s: %w", path, err)
	}

	if j.SchemaVersion != 1 {
		return j, fmt.Errorf(
			"journal %s has schema_version %d; this build requires 1",
			path,
			j.SchemaVersion,
		)
	}

	if j.Snapshot == "" || j.Cluster == "" {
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
		if err := rejectSnapshotSymlinks(root, entry.Name); err != nil {
			return fmt.Errorf("snapshot file %s: %w", entry.Name, err)
		}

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

func rejectSnapshotSymlinks(root *os.Root, name string) error {
	if invalidSnapshotEntry(File{Name: name}) {
		return fmt.Errorf("invalid snapshot file %q", name)
	}

	parts := strings.Split(filepath.ToSlash(name), "/")
	for index, part := range parts {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("invalid snapshot file %q", name)
		}

		prefix := strings.Join(parts[:index+1], "/")

		info, err := root.Lstat(prefix)
		if err != nil {
			return err
		}

		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlink in snapshot path %s", prefix)
		}
	}

	return nil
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

	document, err := decodeOptionalObject[kindPKIDocument](m.KindPKI)
	if err != nil || (document != nil && (document.File == nil || *document.File == "")) {
		return fmt.Errorf("invalid PKI metadata")
	}

	if document != nil {
		required = appendUnique(required, *document.File)
	}

	return validateSnapshotContents(m, seen, required)
}

func appendUnique(values []string, name string) []string {
	if slices.Contains(values, name) {
		return values
	}

	return append(values, name)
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
		if !ValidDiskFile(disk.File) || !seen[disk.File] {
			return fmt.Errorf("invalid disk record: %s", disk.File)
		}
	}

	return nil
}

// ValidDiskFile accepts legacy QCOW2 names and standalone raw disk copies.
func ValidDiskFile(name string) bool {
	if !filepath.IsLocal(name) || filepath.Base(name) != name || !strings.HasPrefix(name, "vm-") {
		return false
	}

	switch filepath.Ext(name) {
	case ".qcow2", ".raw", ".img":
		return true
	default:
		return false
	}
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

	data, err := readPublishedFile(root, "metadata.json")
	if err != nil {
		return err
	}

	return validateSnapshotMetadata(cluster, id, root, data)
}

func invalidSnapshotIdentity(cluster, id string) bool {
	return id == "" || id == "." || id == ".." || filepath.Base(id) != id || cluster == "" ||
		filepath.Base(cluster) != cluster ||
		cluster == ".."
}

func validateSnapshotMetadata(cluster, id string, root *os.Root, data []byte) error {
	m, err := DecodeMetadata(data)
	if err != nil {
		return err
	}

	if m.ID != id || m.Cluster != cluster {
		return fmt.Errorf("invalid snapshot identity or metadata")
	}

	if err := ValidateMetadata(m); err != nil {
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
	}{{m.Etcd, []string{fileKey, "member", "peer_url", "endpoint", "revision", "keys", sizeKey, "server_version"}}, {m.Kind, []string{nameKey, "node", "config_file", "config_sha256"}}} {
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

	m, err = DecodeMetadata(b)
	if err != nil {
		return m, j, fmt.Errorf("invalid snapshot metadata: %w", err)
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

	j, err = DecodeJournal(b)
	if err != nil {
		return m, j, fmt.Errorf("invalid snapshot journal: %w", err)
	}

	if err := validatePublishedJournal(cluster, id, j); err != nil {
		return m, j, err
	}

	return m, j, nil
}

func readPublishedFile(root *os.Root, name string) (data []byte, result error) {
	if err := rejectSnapshotSymlinks(root, name); err != nil {
		return nil, err
	}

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

	data, err = io.ReadAll(io.LimitReader(f, (4<<20)+1))
	if err != nil {
		return nil, err
	}

	if len(data) > 4<<20 {
		return nil, fmt.Errorf("snapshot file exceeds size limit: %s", name)
	}

	return data, nil
}

func validatePublishedMetadata(cluster, id string, m Metadata) error {
	if m.ID != id || m.Cluster != cluster {
		return fmt.Errorf("invalid snapshot metadata identity")
	}

	if err := ValidateMetadata(m); err != nil {
		return err
	}

	return validateNested(m)
}

func validatePublishedJournal(cluster, id string, j Journal) error {
	if j.SchemaVersion != 1 || j.Snapshot != id || j.Cluster != cluster {
		return fmt.Errorf("invalid journal identity")
	}

	return nil
}
