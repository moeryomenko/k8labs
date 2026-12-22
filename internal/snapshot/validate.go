package snapshot

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

type requiredField struct {
	name    string
	missing bool
}

func requireFields(fields []requiredField) error {
	for _, field := range fields {
		if field.missing {
			return fmt.Errorf("missing field `%s`", field.name)
		}
	}

	return nil
}

type pathsDocument struct {
	Etcd       *string `json:"etcd"`
	KindPKI    *string `json:"kind_pki"`
	KindConfig *string `json:"kind_config"`
	CAPIState  *string `json:"capi_state"`
	Journal    *string `json:"journal"`
}

func (d *pathsDocument) missing() []requiredField {
	return []requiredField{
		{etcdKey, d.Etcd == nil},
		{"kind_config", d.KindConfig == nil},
		{"capi_state", d.CAPIState == nil},
		{"journal", d.Journal == nil},
	}
}

type etcdDocument struct {
	File          *string `json:"file"`
	Member        *string `json:"member"`
	PeerURL       *string `json:"peer_url"`
	Endpoint      *string `json:"endpoint"`
	Revision      *uint64 `json:"revision"`
	Keys          *uint64 `json:"keys"`
	Size          *uint64 `json:"size"`
	ServerVersion *string `json:"server_version"`
}

func (d *etcdDocument) missing() []requiredField {
	return []requiredField{
		{fileKey, d.File == nil},
		{"member", d.Member == nil},
		{"peer_url", d.PeerURL == nil},
		{"endpoint", d.Endpoint == nil},
		{"revision", d.Revision == nil},
		{"keys", d.Keys == nil},
		{sizeKey, d.Size == nil},
		{"server_version", d.ServerVersion == nil},
	}
}

type kindDocument struct {
	Name         *string `json:"name"`
	Node         *string `json:"node"`
	ConfigFile   *string `json:"config_file"`
	ConfigSHA256 *string `json:"config_sha256"`
}

func (d *kindDocument) missing() []requiredField {
	return []requiredField{
		{nameKey, d.Name == nil},
		{"node", d.Node == nil},
		{"config_file", d.ConfigFile == nil},
		{"config_sha256", d.ConfigSHA256 == nil},
	}
}

type kindPKIDocument struct {
	File        *string         `json:"file"`
	NodeIP      *string         `json:"node_ip"`
	Paths       *[]string       `json:"paths"`
	Size        *uint64         `json:"size"`
	SHA256      *string         `json:"sha256"`
	Compression json.RawMessage `json:"compression"`
}

func (d *kindPKIDocument) missing() []requiredField {
	return []requiredField{
		{fileKey, d.File == nil},
		{"node_ip", d.NodeIP == nil},
		{"paths", d.Paths == nil},
		{sizeKey, d.Size == nil},
		{sha256Key, d.SHA256 == nil},
	}
}

type fileDocument struct {
	Name   *string `json:"name"`
	Size   *uint64 `json:"size"`
	SHA256 *string `json:"sha256"`
}

func (d *fileDocument) missing() []requiredField {
	return []requiredField{
		{nameKey, d.Name == nil},
		{sizeKey, d.Size == nil},
		{sha256Key, d.SHA256 == nil},
	}
}

type diskDocument struct {
	Machine  *string `json:"machine"`
	Source   *string `json:"source"`
	File     *string `json:"file"`
	CopyMode *string `json:"copy_mode"`
	Size     *uint64 `json:"size"`
	SHA256   *string `json:"sha256"`
	Root     *bool   `json:"root,omitempty"`
}

func (d *diskDocument) missing() []requiredField {
	return []requiredField{
		{"machine", d.Machine == nil},
		{"source", d.Source == nil},
		{fileKey, d.File == nil},
		{"copy_mode", d.CopyMode == nil},
		{sizeKey, d.Size == nil},
		{sha256Key, d.SHA256 == nil},
	}
}

type dependencyDocument struct {
	Machine  *string `json:"machine"`
	Overlay  *string `json:"overlay"`
	Snapshot *string `json:"snapshot"`
}

func (d *dependencyDocument) missing() []requiredField {
	return []requiredField{
		{"machine", d.Machine == nil},
		{"overlay", d.Overlay == nil},
		{"snapshot", d.Snapshot == nil},
	}
}

type restoreDocument struct {
	RestoredAt *uint64 `json:"restored_at"`
	Succeeded  *bool   `json:"succeeded"`
	Mode       *string `json:"mode"`
	Detail     *string `json:"detail"`
}

func (d *restoreDocument) missing() []requiredField {
	return []requiredField{
		{"restored_at", d.RestoredAt == nil},
		{"succeeded", d.Succeeded == nil},
		{"mode", d.Mode == nil},
		{"detail", d.Detail == nil},
	}
}

type metadataDocument struct {
	SchemaVersion *uint32           `json:"schema_version"`
	ID            *string           `json:"id"`
	Cluster       *string           `json:"cluster"`
	KindCluster   *string           `json:"kind_cluster"`
	CreatedAt     *uint64           `json:"created_at"`
	Status        *string           `json:"status"`
	ToolVersion   *string           `json:"tool_version"`
	Paths         *pathsDocument    `json:"paths"`
	Etcd          *etcdDocument     `json:"etcd"`
	Kind          *kindDocument     `json:"kind"`
	KindPKI       json.RawMessage   `json:"kind_pki"`
	RestorePath   json.RawMessage   `json:"restore_path"`
	Files         json.RawMessage   `json:"files"`
	VMDisks       json.RawMessage   `json:"vm_disks"`
	Dependencies  json.RawMessage   `json:"dependencies"`
	Restores      json.RawMessage   `json:"restores"`
	Note          json.RawMessage   `json:"note"`
	Recovery      *RecoveryIdentity `json:"recovery"`
}

// DecodeMetadata parses one schema-v2 metadata document, rejecting unknown
// fields, missing required fields, wrong types, and invalid enum values.
func DecodeMetadata(data []byte) (Metadata, error) {
	var document metadataDocument
	if err := decode(data, &document); err != nil {
		return Metadata{}, err
	}

	if document.Recovery != nil && !document.Recovery.Valid() {
		return Metadata{}, errors.New("invalid snapshot recovery identity")
	}

	if err := checkMetadataDocument(&document); err != nil {
		return Metadata{}, err
	}

	var metadata Metadata
	if err := decode(data, &metadata); err != nil {
		return Metadata{}, err
	}

	if len(document.RestorePath) == 0 {
		metadata.RestorePath = "etcd"
	}

	return metadata, nil
}

func checkMetadataDocument(document *metadataDocument) error {
	required := []requiredField{
		{"schema_version", document.SchemaVersion == nil},
		{"id", document.ID == nil},
		{"cluster", document.Cluster == nil},
		{"kind_cluster", document.KindCluster == nil},
		{"created_at", document.CreatedAt == nil},
		{"status", document.Status == nil},
		{"tool_version", document.ToolVersion == nil},
		{"paths", document.Paths == nil},
		{"etcd", document.Etcd == nil},
		{"kind", document.Kind == nil},
		{"files", len(document.Files) == 0},
	}
	if err := requireFields(required); err != nil {
		return err
	}

	if err := checkNestedDocuments(document); err != nil {
		return err
	}

	return checkMetadataCollections(document)
}

func checkNestedDocuments(document *metadataDocument) error {
	for _, fields := range [][]requiredField{
		document.Paths.missing(),
		document.Etcd.missing(),
		document.Kind.missing(),
	} {
		if err := requireFields(fields); err != nil {
			return err
		}
	}

	if err := checkEnum(*document.Status, "complete", "failed"); err != nil {
		return err
	}

	return checkRestorePath(document.RestorePath)
}

func checkRestorePath(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}

	var value string
	if err := decode(raw, &value); err != nil {
		return err
	}

	return checkEnum(value, "etcd", "kind-recreate")
}

func checkEnum(value string, allowed ...string) error {
	if slices.Contains(allowed, value) {
		return nil
	}

	quoted := make([]string, 0, len(allowed))
	for _, candidate := range allowed {
		quoted = append(quoted, fmt.Sprintf("%#q", candidate))
	}

	return fmt.Errorf("unknown variant %#q, expected %s", value, expectedList(quoted))
}

func expectedList(values []string) string {
	if len(values) == 2 {
		return values[0] + " or " + values[1]
	}

	return "one of " + strings.Join(values, ", ")
}

func checkMetadataCollections(document *metadataDocument) error {
	if err := checkFilesCollection(document.Files); err != nil {
		return err
	}

	if err := checkOptionalPKI(document.KindPKI); err != nil {
		return err
	}

	if err := checkOptionalDisks(document.VMDisks); err != nil {
		return err
	}

	if err := checkOptionalDependencies(document.Dependencies); err != nil {
		return err
	}

	if err := checkOptionalRestores(document.Restores); err != nil {
		return err
	}

	return checkOptionalNote(document.Note)
}

func checkFilesCollection(raw json.RawMessage) error {
	files, err := decodeSequence[fileDocument](raw, true)
	if err != nil {
		return err
	}

	for index := range files {
		if err := requireFields(files[index].missing()); err != nil {
			return err
		}
	}

	return nil
}

func checkOptionalPKI(raw json.RawMessage) error {
	document, err := decodeOptionalObject[kindPKIDocument](raw)
	if err != nil || document == nil {
		return err
	}

	if err := requireFields(document.missing()); err != nil {
		return err
	}

	return checkOptionalString(document.Compression)
}

func checkOptionalString(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}

	if isNull(raw) {
		return errors.New("invalid type: null, expected a string")
	}

	var value string

	return decode(raw, &value)
}

func checkOptionalDisks(raw json.RawMessage) error {
	disks, err := decodeSequence[diskDocument](raw, false)
	if err != nil {
		return err
	}

	for index := range disks {
		if err := requireFields(disks[index].missing()); err != nil {
			return err
		}

		if err := checkEnum(*disks[index].CopyMode, "reflink", "full"); err != nil {
			return err
		}
	}

	return nil
}

func checkOptionalDependencies(raw json.RawMessage) error {
	dependencies, err := decodeSequence[dependencyDocument](raw, false)
	if err != nil {
		return err
	}

	for index := range dependencies {
		if err := requireFields(dependencies[index].missing()); err != nil {
			return err
		}
	}

	return nil
}

func checkOptionalRestores(raw json.RawMessage) error {
	restores, err := decodeSequence[restoreDocument](raw, false)
	if err != nil {
		return err
	}

	for index := range restores {
		if err := requireFields(restores[index].missing()); err != nil {
			return err
		}
	}

	return nil
}

func checkOptionalNote(raw json.RawMessage) error {
	if isAbsentOrNull(raw) {
		return nil
	}

	var note string

	return decode(raw, &note)
}

func decodeSequence[T any](raw json.RawMessage, required bool) ([]T, error) {
	if len(raw) == 0 {
		if required {
			return nil, errors.New("missing field `files`")
		}

		return nil, nil
	}

	if isNull(raw) {
		return nil, errors.New("invalid type: null, expected a sequence")
	}

	var items []T
	if err := decode(raw, &items); err != nil {
		return nil, err
	}

	return items, nil
}

func decodeOptionalObject[T any](raw json.RawMessage) (*T, error) {
	if isAbsentOrNull(raw) {
		return nil, nil
	}

	var value T
	if err := decode(raw, &value); err != nil {
		return nil, err
	}

	return &value, nil
}

func isAbsentOrNull(raw json.RawMessage) bool {
	return len(raw) == 0 || isNull(raw)
}

func isNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// ValidateMetadata checks the value constraints a schema-v2 metadata document
// must satisfy before any snapshot is trusted.
func ValidateMetadata(metadata Metadata) error {
	problems := []string{}
	if metadata.SchemaVersion != 2 {
		problems = append(problems, fmt.Sprintf(
			"schema_version %d is not supported; this build requires 2",
			metadata.SchemaVersion,
		))
	}

	if !validSnapshotID(metadata.ID) {
		problems = append(problems, fmt.Sprintf("id %q is not a snapshot id", metadata.ID))
	}

	if metadata.Cluster == "" {
		problems = append(problems, "cluster must not be empty")
	}

	if metadata.KindCluster == "" {
		problems = append(problems, "kind_cluster must not be empty")
	}

	if missingRequiredPath(metadata.Paths) {
		problems = append(problems, "paths must name every restoration input")
	}

	problems = append(problems, validatePKIValue(metadata)...)
	problems = append(problems, validateEtcdValue(metadata.Etcd)...)

	problems = append(problems, validateFileValues(metadata.Files)...)
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}

	return nil
}

func missingRequiredPath(paths Paths) bool {
	return paths.Etcd == "" || paths.KindConfig == "" || paths.CAPIState == "" || paths.Journal == ""
}

func validatePKIValue(metadata Metadata) []string {
	document, err := decodeOptionalObject[kindPKIDocument](metadata.KindPKI)
	if err != nil {
		return []string{fmt.Sprintf("invalid kind_pki metadata: %v", err)}
	}

	if document == nil {
		return nil
	}

	if err := requireFields(document.missing()); err != nil {
		return []string{fmt.Sprintf("invalid kind_pki metadata: %v", err)}
	}

	if err := checkOptionalString(document.Compression); err != nil {
		return []string{fmt.Sprintf("invalid kind_pki metadata: %v", err)}
	}

	var problems []string
	if *document.File == "" || metadata.Paths.KindPKI == nil || *document.File != *metadata.Paths.KindPKI {
		problems = append(problems, "kind_pki.file must name the archive paths.kind_pki records")
	}

	if !validSHA256(*document.SHA256) {
		problems = append(problems, fmt.Sprintf("%s has a malformed SHA-256", *document.File))
	}

	if len(*document.Paths) == 0 {
		problems = append(problems, "kind_pki.paths must list the archived directories")
	}

	return problems
}

func validateEtcdValue(raw json.RawMessage) []string {
	var document etcdDocument
	if err := decode(raw, &document); err != nil {
		return []string{fmt.Sprintf("invalid etcd metadata: %v", err)}
	}

	if document.Member == nil || *document.Member == "" {
		return []string{"etcd.member is required for `etcdutl snapshot restore --name`"}
	}

	return nil
}

func validateFileValues(files []File) []string {
	var problems []string

	seen := map[string]bool{}
	for _, file := range files {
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

func validSnapshotID(value string) bool {
	if len(value) != 20 {
		return false
	}

	_, err := time.Parse("2006-01-02T15-04-05Z", value)

	return err == nil
}

type journalDocument struct {
	SchemaVersion *uint32         `json:"schema_version"`
	Snapshot      *string         `json:"snapshot"`
	Cluster       *string         `json:"cluster"`
	PID           *uint32         `json:"pid"`
	StartedAt     *uint64         `json:"started_at"`
	UpdatedAt     *uint64         `json:"updated_at"`
	Phase         *string         `json:"phase"`
	LastCompleted *string         `json:"last_completed"`
	Current       *string         `json:"current"`
	Steps         json.RawMessage `json:"steps"`
	Error         json.RawMessage `json:"error"`
}

// DecodeJournal parses one schema-v1 journal document with strict required
// fields, enum values, and unknown-field rejection.
func DecodeJournal(data []byte) (Journal, error) {
	var document journalDocument
	if err := decode(data, &document); err != nil {
		return Journal{}, err
	}

	if err := checkJournalDocument(&document); err != nil {
		return Journal{}, err
	}

	var journal Journal
	if err := decode(data, &journal); err != nil {
		return Journal{}, err
	}

	if len(document.Steps) == 0 {
		journal.Steps = map[string]uint64{}
	}

	return journal, nil
}

func checkJournalDocument(document *journalDocument) error {
	required := []requiredField{
		{"schema_version", document.SchemaVersion == nil},
		{"snapshot", document.Snapshot == nil},
		{"cluster", document.Cluster == nil},
		{"pid", document.PID == nil},
		{"started_at", document.StartedAt == nil},
		{"updated_at", document.UpdatedAt == nil},
		{"phase", document.Phase == nil},
		{"last_completed", document.LastCompleted == nil},
		{"current", document.Current == nil},
	}
	if err := requireFields(required); err != nil {
		return err
	}

	if err := checkEnum(*document.Phase, "running", "complete", "failed"); err != nil {
		return err
	}

	if err := checkJournalStep(*document.LastCompleted); err != nil {
		return err
	}

	if err := checkJournalStep(*document.Current); err != nil {
		return err
	}

	if err := checkJournalSteps(document.Steps); err != nil {
		return err
	}

	return checkOptionalNote(document.Error)
}

func checkJournalStep(value string) error {
	return checkEnum(
		value,
		"intent",
		"etcd",
		"kind_config",
		"capi_state",
		"kind_pki",
		"vm_disks",
		"metadata",
		"sync",
		"completed",
	)
}

func checkJournalSteps(raw json.RawMessage) error {
	if len(raw) == 0 {
		return nil
	}

	if isNull(raw) {
		return errors.New("invalid type: null, expected a map")
	}

	var steps map[string]uint64

	return decode(raw, &steps)
}
