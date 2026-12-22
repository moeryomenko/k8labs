package create

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/snapshot"

	"github.com/moeryomenko/k8labs/internal/release"
)

// SnapshotRequest describes the inputs a snapshot creation needs.
type SnapshotRequest struct {
	Cluster     string
	KindCluster string
	KindConfig  string
	HostState   string
	Machines    []string
	SnapshotID  string
	Now         uint64
	ToolVersion string
}

// NewSnapshotRequest returns a request for cluster with the current clock and version.
func NewSnapshotRequest(cluster, kindCluster, kindConfig, hostState string) SnapshotRequest {
	return SnapshotRequest{
		Cluster:     cluster,
		KindCluster: kindCluster,
		KindConfig:  kindConfig,
		HostState:   hostState,
		Now:         UnixNow(),
		ToolVersion: release.Version,
	}
}

// WithMachines returns a copy capturing the listed machine disks.
func (r SnapshotRequest) WithMachines(machines ...string) SnapshotRequest {
	r.Machines = append([]string(nil), machines...)

	return r
}

// WithSnapshotID returns a copy using id instead of deriving it from Now.
func (r SnapshotRequest) WithSnapshotID(id string) SnapshotRequest {
	r.SnapshotID = id

	return r
}

// WithNow returns a copy using now as the creation timestamp.
func (r SnapshotRequest) WithNow(now uint64) SnapshotRequest {
	r.Now = now

	return r
}

// SnapshotInputs are the resolved inputs of one snapshot build.
type SnapshotInputs struct {
	Cluster     string
	KindCluster string
	KindConfig  string
	HostState   string
	Machines    []string
	SnapshotID  string
	Now         uint64
	ToolVersion string
}

// Resolve resolves the snapshot id and copies request fields.
func (r SnapshotRequest) Resolve() (SnapshotInputs, error) {
	id := r.SnapshotID
	if id == "" {
		formatted, err := FormatTimestamp(r.Now)
		if err != nil {
			return SnapshotInputs{}, err
		}

		id = formatted
	}

	if !IsSnapshotID(id) {
		return SnapshotInputs{}, fmt.Errorf(
			"%q is not a snapshot id; expected YYYY-MM-DDTHH-MM-SSZ",
			id,
		)
	}

	return SnapshotInputs{
		Cluster:     r.Cluster,
		KindCluster: r.KindCluster,
		KindConfig:  r.KindConfig,
		HostState:   r.HostState,
		Machines:    append([]string(nil), r.Machines...),
		SnapshotID:  id,
		Now:         r.Now,
		ToolVersion: r.ToolVersion,
	}, nil
}

// ResolveInputs resolves request inputs.
func ResolveInputs(request SnapshotRequest) (SnapshotInputs, error) {
	return request.Resolve()
}

// SnapshotTools identifies host tools and the Kind node a snapshot talks to.
type SnapshotTools struct {
	Podman   string
	Kubectl  string
	Kind     string
	Context  string
	Node     string
	Auth     EtcdAuth
	EtcdPath string
	Timeout  time.Duration
}

// NewSnapshotTools returns tools for context with default etcd auth and paths.
func NewSnapshotTools(podman, kubectl, kind, contextName string) SnapshotTools {
	return SnapshotTools{
		Podman:   podman,
		Kubectl:  kubectl,
		Kind:     kind,
		Context:  contextName,
		Auth:     DefaultEtcdAuth(),
		EtcdPath: "/var/lib/etcd/k8labs-snapshot.db",
		Timeout:  120 * time.Second,
	}
}

// WithNode returns a copy using node as the Kind node container.
func (t SnapshotTools) WithNode(node string) SnapshotTools {
	t.Node = node

	return t
}

// WithTimeout returns a copy bounding one tool invocation with timeout.
func (t SnapshotTools) WithTimeout(timeout time.Duration) SnapshotTools {
	t.Timeout = timeout

	return t
}

// KindCluster returns the Kind cluster name behind Context.
func (t SnapshotTools) KindCluster() string {
	name := t.Context
	for strings.HasPrefix(name, "kind-") {
		name = strings.TrimPrefix(name, "kind-")
	}

	return name
}

// DiscoverNode asks kind for the node container name and records it.
func (t *SnapshotTools) DiscoverNode(ctx context.Context, runner CommandRunner) (string, error) {
	spec := KindNodesSpec(t.Kind, t.KindCluster())

	document, err := executeCommand(ctx, runner, spec, t.execOptions())
	if err != nil {
		return "", err
	}

	t.Node = ParseNode(document, t.KindCluster())

	return t.Node, nil
}

func (t SnapshotTools) execOptions() ExecOptions {
	return ExecOptions{Timeout: t.Timeout}
}

// BuildRequest supplies one snapshot capture and its publication boundary.
type BuildRequest struct {
	Layout    SnapshotLayout
	Staging   StagingArea
	Inputs    SnapshotInputs
	Runner    CommandRunner
	Tools     SnapshotTools
	Publisher Publisher
	// Disks, when non-nil, is the complete fenced inventory in caller order.
	Disks    []VMDisk
	Recovery *snapshot.RecoveryIdentity
	Now      func() uint64
}

// Build captures one snapshot into staging and publishes it.
//
// A staging directory that already holds a complete journal and valid metadata
// is published as-is without capturing anything. Any capture failure removes
// the staging directory and leaves previous snapshots and current untouched.
// Publication is delegated to request.Publisher; if it returns an error while
// the staging directory still exists, that staging directory is removed.
func Build(ctx context.Context, request BuildRequest) (string, error) {
	if ctx == nil {
		return "", errors.New("missing context")
	}

	if err := validateBuildRequest(request); err != nil {
		return "", err
	}

	if err := request.Layout.Ensure(); err != nil {
		return "", err
	}

	now := request.Now
	if now == nil {
		now = UnixNow
	}

	if isPrebuilt(request.Staging.Directory) {
		if err := verifyPrebuiltInventory(request); err != nil {
			return "", err
		}

		return publishStagedTree(ctx, request.Layout, request.Staging, request.Publisher, request.Disks != nil)
	}

	if request.Runner == nil {
		return "", errors.New("missing command runner")
	}

	journal := NewJournal(request.Inputs.Cluster, request.Inputs.SnapshotID, request.Inputs.Now)

	if err := prepareStaging(request.Layout, request.Staging, &journal); err != nil {
		cleanupFailedStaging(request.Layout, request.Staging, &journal, err, now())

		return "", err
	}

	if err := buildCapture(ctx, request, &journal, now); err != nil {
		cleanupFailedStaging(request.Layout, request.Staging, &journal, err, now())

		return "", err
	}

	return publishStagedTree(ctx, request.Layout, request.Staging, request.Publisher, request.Disks != nil)
}

func verifyPrebuiltInventory(request BuildRequest) error {
	if request.Disks == nil {
		return nil
	}

	metadata, err := ReadMetadata(request.Staging.Directory)
	if err != nil {
		return err
	}

	if len(metadata.VMDisks) != len(request.Disks) {
		return errors.New("staged disk inventory count does not match request")
	}

	for i, disk := range request.Disks {
		record := metadata.VMDisks[i]
		if record.Machine != disk.Machine || record.Source != disk.Source || record.Root != disk.Root {
			return errors.New("staged disk identity does not match request")
		}
	}

	return nil
}

func validateBuildRequest(request BuildRequest) error {
	if err := request.Layout.Validate(); err != nil {
		return err
	}

	if request.Staging.Directory == "" {
		return errors.New("missing snapshot staging directory")
	}

	if request.Publisher == nil {
		return errors.New("missing snapshot publisher")
	}

	return nil
}

func isPrebuilt(directory string) bool {
	info, err := os.Stat(directory)
	if err != nil || !info.IsDir() {
		return false
	}

	journal, err := ReadJournal(directory)
	if err != nil || !journal.IsComplete() {
		return false
	}

	_, err = ReadMetadata(directory)

	return err == nil
}

func prepareStaging(layout SnapshotLayout, staging StagingArea, journal *Journal) error {
	if err := os.MkdirAll(staging.Directory, 0o700); err != nil {
		return fmt.Errorf("create staging directory %s: %w", staging.Directory, err)
	}

	if err := journal.Write(staging.Directory); err != nil {
		return err
	}

	return fsyncDir(layout.StagingDir())
}

func cleanupFailedStaging(
	layout SnapshotLayout,
	staging StagingArea,
	journal *Journal,
	failure error,
	now uint64,
) {
	if info, err := os.Stat(staging.Directory); err == nil && info.IsDir() {
		failJournalBestEffort(journal, staging.Directory, failure.Error(), now)
	}

	_ = removeTree(staging.Directory)
	_ = fsyncDir(layout.StagingDir())
}

func publishStagedTree(
	ctx context.Context,
	layout SnapshotLayout,
	staging StagingArea,
	publisher Publisher,
	preserve bool,
) (string, error) {
	id := filepath.Base(filepath.Clean(staging.Directory))
	if !IsSnapshotID(id) {
		return "", fmt.Errorf(
			"staging directory %s is not named after a snapshot id",
			staging.Directory,
		)
	}

	digest, err := FileSHA256(staging.Path(MetadataFile))
	if err != nil {
		return "", err
	}

	request := PublishRequest{
		Store:          layout.Root,
		Cluster:        layout.Cluster,
		ID:             id,
		StagingDir:     staging.Directory,
		MetadataSHA256: digest,
	}

	if err := publisher.Publish(ctx, request); err != nil {
		if preserve {
			return "", err
		}

		cleanupErr := removeTree(staging.Directory)
		if cleanupErr != nil {
			return "", errors.Join(err, cleanupErr)
		}

		return "", err
	}

	return layout.SnapshotDir(id), nil
}

type captureState struct {
	etcd          EtcdSnapshot
	kindConfigSHA string
	kindPKI       KindPKIArchive
	disks         []DiskCopy
}

func buildCapture(
	ctx context.Context,
	request BuildRequest,
	journal *Journal,
	now func() uint64,
) error {
	staging := request.Staging
	state := captureState{}

	if err := captureEtcdStep(ctx, staging, request, journal, now, &state); err != nil {
		return err
	}

	if err := copyKindConfigStep(staging, request.Inputs, journal, now, &state); err != nil {
		return err
	}

	if err := captureCAPIStateStep(ctx, staging, request, journal, now); err != nil {
		return err
	}

	if err := captureKindPKIStep(ctx, staging, request, journal, now, &state); err != nil {
		return err
	}

	if err := captureDisksStep(ctx, staging, request, journal, now, &state); err != nil {
		return err
	}

	return finishCapture(staging, request, journal, now, state)
}

func completeJournalStep(
	journal *Journal,
	directory string,
	step, next JournalStep,
	now uint64,
) error {
	journal.CompleteStep(step, next, now)

	return journal.Write(directory)
}

func captureEtcdStep(
	ctx context.Context,
	staging StagingArea,
	request BuildRequest,
	journal *Journal,
	now func() uint64,
	state *captureState,
) error {
	etcd, err := captureEtcd(ctx, staging, request.Inputs, request.Runner, request.Tools)
	if err != nil {
		return err
	}

	state.etcd = etcd

	return completeJournalStep(journal, staging.Directory, StepEtcd, StepKindConfig, now())
}

func copyKindConfigStep(
	staging StagingArea,
	inputs SnapshotInputs,
	journal *Journal,
	now func() uint64,
	state *captureState,
) error {
	destination := staging.Path(KindConfigFile)
	if err := copyFileSynced(inputs.KindConfig, destination); err != nil {
		return err
	}

	record, err := RecordFile(staging.Directory, KindConfigFile)
	if err != nil {
		return err
	}

	state.kindConfigSHA = record.SHA256

	return completeJournalStep(journal, staging.Directory, StepKindConfig, StepCAPIState, now())
}

func captureCAPIStateStep(
	ctx context.Context,
	staging StagingArea,
	request BuildRequest,
	journal *Journal,
	now func() uint64,
) error {
	if err := captureCAPI(ctx, staging, request.Runner, request.Tools); err != nil {
		return err
	}

	return completeJournalStep(journal, staging.Directory, StepCAPIState, StepKindPKI, now())
}

func captureKindPKIStep(
	ctx context.Context,
	staging StagingArea,
	request BuildRequest,
	journal *Journal,
	now func() uint64,
	state *captureState,
) error {
	archive, err := captureKindPKI(ctx, staging, request.Runner, request.Tools)
	if err != nil {
		return err
	}

	state.kindPKI = archive

	return completeJournalStep(journal, staging.Directory, StepKindPKI, StepVMDisks, now())
}

func captureDisksStep(
	ctx context.Context,
	staging StagingArea,
	request BuildRequest,
	journal *Journal,
	now func() uint64,
	state *captureState,
) error {
	disks, err := captureDisks(ctx, staging, request.Inputs, request.Runner, request.Disks)
	if err != nil {
		return err
	}

	state.disks = disks

	return completeJournalStep(journal, staging.Directory, StepVMDisks, StepMetadata, now())
}

func finishCapture(
	staging StagingArea,
	request BuildRequest,
	journal *Journal,
	now func() uint64,
	state captureState,
) error {
	metadata, err := writeDraftMetadata(staging, request, state)
	if err != nil {
		return err
	}

	if err := completeJournalStep(journal, staging.Directory, StepMetadata, StepSync, now()); err != nil {
		return err
	}

	if err := syncTree(staging.Directory); err != nil {
		return err
	}

	if err := markCompleteJournal(journal, staging.Directory, now); err != nil {
		return err
	}

	files, err := snapshotFiles(staging.Directory, state.disks)
	if err != nil {
		return err
	}

	metadata.Files = files

	if err := metadata.Validate(); err != nil {
		return err
	}

	if err := metadata.Write(staging.Directory); err != nil {
		return err
	}

	return fsyncDir(staging.Directory)
}

func writeDraftMetadata(staging StagingArea, request BuildRequest, state captureState) (Metadata, error) {
	files, err := snapshotFiles(staging.Directory, state.disks)
	if err != nil {
		return Metadata{}, err
	}

	metadata := newMetadata(request, state, files)
	if err := metadata.Validate(); err != nil {
		return Metadata{}, err
	}

	if err := metadata.Write(staging.Directory); err != nil {
		return Metadata{}, err
	}

	return metadata, nil
}

func markCompleteJournal(journal *Journal, directory string, now func() uint64) error {
	journal.CompleteStep(StepSync, StepCompleted, now())
	journal.CompleteStep(StepCompleted, StepCompleted, now())

	return journal.Write(directory)
}

func newMetadata(request BuildRequest, state captureState, files []SnapshotFile) Metadata {
	paths := DefaultMetadataPaths()
	pkiFile := state.kindPKI.File
	paths.KindPKI = &pkiFile

	pki := state.kindPKI
	pki.Paths = append([]string(nil), pki.Paths...)

	disks := make([]DiskCopy, len(state.disks))
	copy(disks, state.disks)

	return Metadata{
		SchemaVersion: SnapshotSchemaVersion,
		ID:            request.Inputs.SnapshotID,
		Cluster:       request.Inputs.Cluster,
		KindCluster:   request.Inputs.KindCluster,
		CreatedAt:     request.Inputs.Now,
		Status:        StatusComplete,
		ToolVersion:   request.Inputs.ToolVersion,
		Paths:         paths,
		Etcd:          state.etcd,
		Kind: KindClusterIdentity{
			Name:         request.Inputs.KindCluster,
			Node:         request.Tools.Node,
			ConfigFile:   KindConfigFile,
			ConfigSHA256: state.kindConfigSHA,
		},
		KindPKI:      &pki,
		RestorePath:  RestorePathKindRecreate,
		Files:        files,
		VMDisks:      disks,
		Dependencies: []DependencyRecord{},
		Restores:     []RestoreRecord{},
		Recovery:     request.Recovery,
	}
}

func snapshotFiles(directory string, disks []DiskCopy) ([]SnapshotFile, error) {
	names := make([]string, 0, 5+len(disks))
	names = append(names,
		EtcdFile,
		KindConfigFile,
		CAPIStateFile,
		KindPKIFile,
		JournalFile,
	)

	for _, disk := range disks {
		names = append(names, disk.File)
	}

	files := make([]SnapshotFile, 0, len(names))

	for _, name := range names {
		record, err := RecordFile(directory, name)
		if err != nil {
			return nil, err
		}

		files = append(files, record)
	}

	return files, nil
}

func requireNode(tools SnapshotTools) error {
	if tools.Node == "" {
		return errors.New(
			"the Kind node container has not been discovered; call SnapshotTools.DiscoverNode",
		)
	}

	return nil
}

func captureEtcd(
	ctx context.Context,
	staging StagingArea,
	inputs SnapshotInputs,
	runner CommandRunner,
	tools SnapshotTools,
) (EtcdSnapshot, error) {
	if err := requireNode(tools); err != nil {
		return EtcdSnapshot{}, err
	}

	containerID, err := etcdContainerID(ctx, runner, tools)
	if err != nil {
		return EtcdSnapshot{}, err
	}

	pid, err := etcdHostPID(ctx, runner, tools, containerID)
	if err != nil {
		return EtcdSnapshot{}, err
	}

	saved, err := runEtcdSave(ctx, runner, tools, pid)
	if err != nil {
		return EtcdSnapshot{}, err
	}

	destination := staging.Path(EtcdFile)

	fileSize, err := copyEtcdOut(ctx, runner, tools, destination)
	if err != nil {
		return EtcdSnapshot{}, err
	}

	status, err := readEtcdStatus(ctx, runner, tools, pid)
	if err != nil {
		return EtcdSnapshot{}, err
	}

	manifest, err := executeCommand(
		ctx,
		runner,
		EtcdManifestSpec(tools.Node, tools.Podman),
		tools.execOptions(),
	)
	if err != nil {
		return EtcdSnapshot{}, err
	}

	return etcdSnapshotFrom(inputs, tools, saved, manifest, status, fileSize), nil
}

func etcdContainerID(
	ctx context.Context,
	runner CommandRunner,
	tools SnapshotTools,
) (string, error) {
	container, err := executeCommand(
		ctx,
		runner,
		EtcdContainerSpec(tools.Node, tools.Podman),
		tools.execOptions(),
	)
	if err != nil {
		return "", err
	}

	containerID := strings.TrimSpace(container)
	if containerID == "" {
		return "", fmt.Errorf(
			"no etcd container is running in node %s; is the management plane up?",
			tools.Node,
		)
	}

	return containerID, nil
}

func etcdHostPID(
	ctx context.Context,
	runner CommandRunner,
	tools SnapshotTools,
	containerID string,
) (uint32, error) {
	inspected, err := executeCommand(
		ctx,
		runner,
		EtcdInspectSpec(tools.Node, tools.Podman, containerID),
		tools.execOptions(),
	)
	if err != nil {
		return 0, err
	}

	pid, ok := ParseEtcdPID(inspected)
	if !ok {
		return 0, fmt.Errorf(
			"could not read the etcd host pid from crictl inspect: %s",
			strings.TrimSpace(inspected),
		)
	}

	return pid, nil
}

func runEtcdSave(
	ctx context.Context,
	runner CommandRunner,
	tools SnapshotTools,
	pid uint32,
) (string, error) {
	script := SnapshotSaveScript(pid, tools.Auth, tools.EtcdPath)
	spec := NodeShellSpec(tools.Node, tools.Podman, script)

	return executeCommand(ctx, runner, spec, tools.execOptions())
}

func copyEtcdOut(
	ctx context.Context,
	runner CommandRunner,
	tools SnapshotTools,
	destination string,
) (uint64, error) {
	spec := CopyOutSpec(tools.Node, tools.Podman, tools.EtcdPath, destination)
	if _, err := executeCommand(ctx, runner, spec, tools.execOptions()); err != nil {
		return 0, err
	}

	info, err := os.Stat(destination)
	if err != nil || !info.Mode().IsRegular() {
		return 0, fmt.Errorf(
			"`podman cp` left no file at %s; the etcd snapshot was not captured",
			destination,
		)
	}

	if info.Size() < 0 {
		return 0, fmt.Errorf("invalid etcd snapshot size at %s", destination)
	}

	return uint64(info.Size()), nil // #nosec G115 -- checked nonnegative above.
}

func readEtcdStatus(
	ctx context.Context,
	runner CommandRunner,
	tools SnapshotTools,
	pid uint32,
) (EtcdStatus, error) {
	script := SnapshotStatusScript(pid, tools.EtcdPath)
	spec := NodeShellSpec(tools.Node, tools.Podman, script)

	document, err := executeCommand(ctx, runner, spec, tools.execOptions())
	if err != nil {
		return EtcdStatus{}, err
	}

	return ParseStatusTable(document)
}

func etcdSnapshotFrom(
	inputs SnapshotInputs,
	tools SnapshotTools,
	saved, manifest string,
	status EtcdStatus,
	fileSize uint64,
) EtcdSnapshot {
	member, ok := ParseMemberName(manifest)
	if !ok {
		member = NodeName(inputs.KindCluster)
	}

	peerURL, _ := ParsePeerURL(manifest)

	serverVersion, _ := ParseServerVersion(saved)

	size := status.Size
	if size == 0 {
		size = fileSize
	}

	return EtcdSnapshot{
		File:          EtcdFile,
		Member:        member,
		PeerURL:       peerURL,
		Endpoint:      tools.Auth.Endpoint,
		Revision:      status.Revision,
		Keys:          status.Keys,
		Size:          size,
		ServerVersion: serverVersion,
	}
}

func captureCAPI(
	ctx context.Context,
	staging StagingArea,
	runner CommandRunner,
	tools SnapshotTools,
) error {
	clusters := capiDocument(ctx, runner, CAPIStateSpec(tools.Kubectl, tools.Context), tools)
	machines := capiDocument(ctx, runner, HypervisorMachinesSpec(tools.Kubectl, tools.Context), tools)
	document := formatCAPIState(clusters, machines)

	return WriteSynced(staging.Path(CAPIStateFile), []byte(document))
}

func capiDocument(
	ctx context.Context,
	runner CommandRunner,
	spec CommandSpec,
	tools SnapshotTools,
) string {
	document, err := executeCommand(ctx, runner, spec, tools.execOptions())
	if err != nil {
		return "items: []\n"
	}

	return document
}

func formatCAPIState(clusters, machines string) string {
	return "# Cluster API state captured by k8labs. Restoring from etcd is preferred;\n" +
		"# this document rebuilds the objects when etcd cannot be replayed.\n" +
		"clusters: |\n" + indentDocument(clusters) +
		"machines: |\n" + indentDocument(machines)
}

func indentDocument(document string) string {
	var builder strings.Builder

	for _, line := range documentLines(document) {
		builder.WriteString("  ")
		builder.WriteString(line)
		builder.WriteByte('\n')
	}

	if builder.Len() == 0 {
		builder.WriteString("  \n")
	}

	return builder.String()
}

func documentLines(document string) []string {
	if document == "" {
		return nil
	}

	lines := strings.Split(document, "\n")
	if strings.HasSuffix(document, "\n") {
		lines = lines[:len(lines)-1]
	}

	return lines
}

func captureKindPKI(
	ctx context.Context,
	staging StagingArea,
	runner CommandRunner,
	tools SnapshotTools,
) (KindPKIArchive, error) {
	if err := requireNode(tools); err != nil {
		return KindPKIArchive{}, err
	}

	destination := staging.Path(KindPKIFile)
	if err := captureNodeArchive(ctx, runner, tools, destination); err != nil {
		return KindPKIArchive{}, err
	}

	record, err := RecordFile(staging.Directory, KindPKIFile)
	if err != nil {
		return KindPKIArchive{}, err
	}

	nodeIP, err := captureNodeAddress(ctx, runner, tools, destination)
	if err != nil {
		return KindPKIArchive{}, err
	}

	return KindPKIArchive{
		File:        KindPKIFile,
		NodeIP:      nodeIP,
		Paths:       ArchivedPaths(),
		Size:        record.Size,
		SHA256:      record.SHA256,
		Compression: KindPKICompression,
	}, nil
}

func captureNodeArchive(
	ctx context.Context,
	runner CommandRunner,
	tools SnapshotTools,
	destination string,
) error {
	capture := CaptureArchiveSpec(tools.Podman, tools.Node, NodeArchivePath)
	if _, err := executeCommand(ctx, runner, capture, tools.execOptions()); err != nil {
		return err
	}

	copyOut := CopyOutArchiveSpec(tools.Podman, tools.Node, NodeArchivePath, destination)
	if err := RunDiscardingStdout(ctx, runner, copyOut, tools.execOptions()); err != nil {
		return err
	}

	if _, err := CheckArchive(destination); err != nil {
		return err
	}

	return fsyncFile(destination)
}

func captureNodeAddress(
	ctx context.Context,
	runner CommandRunner,
	tools SnapshotTools,
	destination string,
) (string, error) {
	spec := NodeShellSpec(tools.Node, tools.Podman, "ip -4 -o addr show eth0")

	document, err := executeCommand(ctx, runner, spec, tools.execOptions())
	if err != nil {
		return "", err
	}

	nodeIP, ok := ParseNodeIP(document)
	if !ok {
		return "", fmt.Errorf(
			"could not read the node's IPv4 address; the archive cannot be re-pointed on restore: %s",
			destination,
		)
	}

	return nodeIP, nil
}

func captureDisks(
	ctx context.Context,
	staging StagingArea,
	inputs SnapshotInputs,
	runner CommandRunner,
	inventory []VMDisk,
) ([]DiskCopy, error) {
	candidates := DiscoverDisks(inputs.HostState, inputs.Machines)

	if inventory != nil {
		if err := validateInventory(inventory); err != nil {
			return nil, err
		}

		candidates = inventory
	}

	disks := make([]DiskCopy, 0, len(candidates))

	for i, candidate := range candidates {
		file := VMFileName(candidate.Machine)
		if inventory != nil {
			file = fmt.Sprintf("vm-disk-%06d%s", i, strings.ToLower(filepath.Ext(candidate.Source)))
		}

		disk, err := captureDisk(ctx, staging, runner, candidate, file)
		if err != nil {
			return nil, err
		}

		disks = append(disks, disk)
	}

	return disks, nil
}

func captureDisk(
	ctx context.Context,
	staging StagingArea,
	runner CommandRunner,
	candidate VMDisk,
	file string,
) (DiskCopy, error) {
	destination := staging.Path(file)

	mode, err := runner.CopyReflink(ctx, candidate.Source, destination)
	if err != nil {
		return DiskCopy{}, err
	}

	info, err := os.Stat(destination)
	if err != nil || !info.Mode().IsRegular() {
		return DiskCopy{}, fmt.Errorf("VM disk copy left no file at %s", destination)
	}

	if err := fsyncFile(destination); err != nil {
		return DiskCopy{}, err
	}

	record, err := RecordFile(staging.Directory, file)
	if err != nil {
		return DiskCopy{}, err
	}

	return DiskCopy{
		Machine:  candidate.Machine,
		Source:   candidate.Source,
		File:     file,
		CopyMode: mode,
		Size:     record.Size,
		SHA256:   record.SHA256,
		Root:     candidate.Root,
	}, nil
}

// validateInventory rejects ambiguous paths and aliases before any disk copy.
func validateInventory(disks []VMDisk) error {
	if len(disks) == 0 {
		return errors.New("empty authoritative disk inventory")
	}

	var infos []os.FileInfo

	seen := map[string]bool{}

	for _, disk := range disks {
		if !validInventoryDisk(disk) {
			return fmt.Errorf("invalid disk owner or absolute path: %+v", disk)
		}

		info, err := inspectInventoryFile(disk.Source)
		if err != nil {
			return err
		}

		if seen[disk.Source] {
			return fmt.Errorf("duplicate disk: %s", disk.Source)
		}

		seen[disk.Source] = true

		for _, other := range infos {
			if os.SameFile(info, other) {
				return fmt.Errorf("aliased disk: %s", disk.Source)
			}
		}

		infos = append(infos, info)
	}

	return nil
}

func validInventoryDisk(disk VMDisk) bool {
	return strings.TrimSpace(disk.Machine) != "" && filepath.IsAbs(disk.Source) &&
		filepath.Clean(disk.Source) == disk.Source &&
		snapshot.ValidDiskFile("vm-disk"+strings.ToLower(filepath.Ext(disk.Source)))
}

func inspectInventoryFile(path string) (os.FileInfo, error) {
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return nil, fmt.Errorf("disk path has symlinks or cannot be resolved: %s", path)
	}

	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return nil, fmt.Errorf("disk is not a regular file: %s", path)
	}

	if strings.EqualFold(filepath.Ext(path), ".qcow2") {
		backing, err := snapshot.ReadBacking(path)
		if err != nil || backing != "" {
			return nil, fmt.Errorf("disk is not standalone: %s", path)
		}
	}

	return info, nil
}
