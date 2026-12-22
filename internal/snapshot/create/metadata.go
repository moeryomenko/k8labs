package create

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/moeryomenko/k8labs/internal/snapshot"
)

// RestorePath selects the restore procedure metadata advertises.
type RestorePath string

const (
	// RestorePathEtcd replays the etcd snapshot into the running plane.
	RestorePathEtcd RestorePath = "etcd"
	// RestorePathKindRecreate recreates Kind and installs the archived PKI.
	RestorePathKindRecreate RestorePath = "kind-recreate"
)

// Display returns the lowercase restore path name.
func (p RestorePath) Display() string {
	return string(p)
}

// MetadataPaths names the fixed inputs inside a snapshot directory.
type MetadataPaths struct {
	Etcd       string  `json:"etcd"`
	KindPKI    *string `json:"kind_pki"`
	KindConfig string  `json:"kind_config"`
	CAPIState  string  `json:"capi_state"`
	Journal    string  `json:"journal"`
}

// DefaultMetadataPaths returns the default snapshot input file names.
func DefaultMetadataPaths() MetadataPaths {
	return MetadataPaths{
		Etcd:       EtcdFile,
		KindConfig: KindConfigFile,
		CAPIState:  CAPIStateFile,
		Journal:    JournalFile,
	}
}

// EtcdSnapshot is the etcd identity and statistics recorded in metadata.
type EtcdSnapshot struct {
	File          string `json:"file"`
	Member        string `json:"member"`
	PeerURL       string `json:"peer_url"`
	Endpoint      string `json:"endpoint"`
	Revision      uint64 `json:"revision"`
	Keys          uint64 `json:"keys"`
	Size          uint64 `json:"size"`
	ServerVersion string `json:"server_version"`
}

// KindClusterIdentity is the Kind cluster metadata captured by a snapshot.
type KindClusterIdentity struct {
	Name         string `json:"name"`
	Node         string `json:"node"`
	ConfigFile   string `json:"config_file"`
	ConfigSHA256 string `json:"config_sha256"`
}

// DiskCopy is one captured VM disk in metadata.
type DiskCopy struct {
	Machine  string   `json:"machine"`
	Source   string   `json:"source"`
	File     string   `json:"file"`
	CopyMode CopyMode `json:"copy_mode"`
	Size     uint64   `json:"size"`
	SHA256   string   `json:"sha256"`
	Root     bool     `json:"root,omitempty"`
}

// DependencyRecord names an overlay disk that depends on a snapshot.
type DependencyRecord struct {
	Machine  string `json:"machine"`
	Overlay  string `json:"overlay"`
	Snapshot string `json:"snapshot"`
}

// RestoreRecord is one recorded restore of a snapshot.
type RestoreRecord struct {
	RestoredAt uint64 `json:"restored_at"`
	Succeeded  bool   `json:"succeeded"`
	Mode       string `json:"mode"`
	Detail     string `json:"detail"`
}

// Metadata is the schema-v2 metadata.json document.
type Metadata struct {
	SchemaVersion int                        `json:"schema_version"`
	ID            string                     `json:"id"`
	Cluster       string                     `json:"cluster"`
	KindCluster   string                     `json:"kind_cluster"`
	CreatedAt     uint64                     `json:"created_at"`
	Status        string                     `json:"status"`
	ToolVersion   string                     `json:"tool_version"`
	Paths         MetadataPaths              `json:"paths"`
	Etcd          EtcdSnapshot               `json:"etcd"`
	Kind          KindClusterIdentity        `json:"kind"`
	KindPKI       *KindPKIArchive            `json:"kind_pki"`
	RestorePath   RestorePath                `json:"restore_path"`
	Files         []SnapshotFile             `json:"files"`
	VMDisks       []DiskCopy                 `json:"vm_disks"`
	Dependencies  []DependencyRecord         `json:"dependencies"`
	Restores      []RestoreRecord            `json:"restores"`
	Note          *string                    `json:"note"`
	Recovery      *snapshot.RecoveryIdentity `json:"recovery,omitempty"`
}

// Write renders metadata.json into directory and flushes it to disk.
func (m Metadata) Write(directory string) error {
	normalised := normaliseMetadata(m)

	rendered, err := json.MarshalIndent(normalised, "", "  ")
	if err != nil {
		return fmt.Errorf("render metadata: %w", err)
	}

	rendered = append(rendered, '\n')

	return WriteSynced(filepath.Join(directory, MetadataFile), rendered)
}

func normaliseMetadata(m Metadata) Metadata {
	if m.RestorePath == "" {
		m.RestorePath = RestorePathEtcd
	}

	if m.KindPKI != nil && m.KindPKI.Compression == "" {
		archive := *m.KindPKI
		archive.Compression = KindPKICompression
		m.KindPKI = &archive
	}

	if m.Files == nil {
		m.Files = []SnapshotFile{}
	}

	if m.VMDisks == nil {
		m.VMDisks = []DiskCopy{}
	}

	if m.Dependencies == nil {
		m.Dependencies = []DependencyRecord{}
	}

	if m.Restores == nil {
		m.Restores = []RestoreRecord{}
	}

	return m
}

// Validate checks metadata invariants before writing or trusting it.
func (m Metadata) Validate() error {
	if err := validateMetadataFields(m); err != nil {
		return err
	}

	rendered, err := json.Marshal(normaliseMetadata(m))
	if err != nil {
		return fmt.Errorf("render metadata: %w", err)
	}

	decoded, err := snapshot.DecodeMetadata(rendered)
	if err != nil {
		return fmt.Errorf("invalid snapshot metadata: %w", err)
	}

	if err := snapshot.ValidateMetadata(decoded); err != nil {
		return err
	}

	return nil
}

func validateMetadataFields(m Metadata) error {
	var problems []string

	if m.SchemaVersion != SnapshotSchemaVersion {
		problems = append(problems, fmt.Sprintf(
			"schema_version %d is not supported; this build requires %d",
			m.SchemaVersion,
			SnapshotSchemaVersion,
		))
	}

	if !IsSnapshotID(m.ID) {
		problems = append(problems, fmt.Sprintf("id %q is not a snapshot id", m.ID))
	}

	if m.Cluster == "" {
		problems = append(problems, "cluster must not be empty")
	}

	if m.KindCluster == "" {
		problems = append(problems, "kind_cluster must not be empty")
	}

	if m.ToolVersion == "" {
		problems = append(problems, "tool_version must not be empty")
	}

	if missingRequiredPaths(m.Paths) {
		problems = append(problems, "paths must name every restoration input")
	}

	problems = append(problems, validatePKIMetadata(m)...)
	problems = append(problems, validateEtcdMetadata(m.Etcd)...)
	problems = append(problems, validateFileRecords(m.Files)...)

	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}

	return nil
}

func missingRequiredPaths(paths MetadataPaths) bool {
	return paths.Etcd == "" || paths.KindConfig == "" ||
		paths.CAPIState == "" || paths.Journal == ""
}

func validatePKIMetadata(m Metadata) []string {
	if m.KindPKI == nil {
		return nil
	}

	var problems []string

	if err := m.KindPKI.Validate(); err != nil {
		problems = append(problems, err.Error())
	}

	if m.Paths.KindPKI == nil || *m.Paths.KindPKI != m.KindPKI.File {
		problems = append(problems, "kind_pki.file must name the archive paths.kind_pki records")
	}

	return problems
}

func validateEtcdMetadata(etcd EtcdSnapshot) []string {
	if etcd.Member == "" {
		return []string{"etcd.member is required for `etcdutl snapshot restore --name`"}
	}

	return nil
}

func validateFileRecords(files []SnapshotFile) []string {
	var problems []string

	seen := map[string]bool{}

	for _, file := range files {
		if file.Name == "" {
			problems = append(problems, "snapshot file name must not be empty")
		}

		if seen[file.Name] {
			problems = append(problems, fmt.Sprintf("%s is recorded more than once", file.Name))
		}

		seen[file.Name] = true
		if !validSHA256(file.SHA256) {
			problems = append(problems, fmt.Sprintf("%s has a malformed SHA-256", file.Name))
		}
	}

	return problems
}

func validSHA256(value string) bool {
	if len(value) != 64 {
		return false
	}

	_, err := hex.DecodeString(value)

	return err == nil
}

// ReadMetadata reads, validates, and returns metadata.json from directory.
func ReadMetadata(directory string) (Metadata, error) {
	path := filepath.Join(directory, MetadataFile)

	data, err := os.ReadFile(path)
	if err != nil {
		return Metadata{}, fmt.Errorf("read %s: %w", path, err)
	}

	var metadata Metadata

	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(&metadata); err != nil {
		return Metadata{}, fmt.Errorf("invalid snapshot metadata %s: %w", path, err)
	}

	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return Metadata{}, fmt.Errorf("invalid snapshot metadata %s: trailing JSON", path)
	}

	if metadata.RestorePath == "" {
		metadata.RestorePath = RestorePathEtcd
	}

	if metadata.KindPKI != nil && metadata.KindPKI.Compression == "" {
		metadata.KindPKI.Compression = KindPKICompression
	}

	if err := metadata.Validate(); err != nil {
		return metadata, fmt.Errorf("invalid snapshot metadata %s: %w", path, err)
	}

	return metadata, nil
}
