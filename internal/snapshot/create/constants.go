// Package create builds snapshots offline from injected host commands.
//
// Snapshot capture is a journaled sequence of steps that writes into a staging
// directory and publishes the finished tree through fenced parent snapshot
// APIs. Every host command is rendered as a CommandSpec and executed through a
// CommandRunner, so tests can assert the exact sequence and exercise rollback
// without running podman, kubectl, kind, tar, or etcd against host state.
package create

const (
	// SnapshotsDir holds published snapshot directories under a cluster store.
	SnapshotsDir = "snapshots"
	// StagingDir holds snapshots under construction.
	StagingDir = "staging"
	// OverlayDir holds VM overlay disks under a cluster store.
	OverlayDir = "overlay"
	// CurrentLink names the symlink pointing at the newest published snapshot.
	CurrentLink = "current"
	// JournalFile names the operation journal inside a snapshot directory.
	JournalFile = "journal.json"
	// MetadataFile names the snapshot metadata document.
	MetadataFile = "metadata.json"
	// EtcdFile names the captured etcd snapshot.
	EtcdFile = "etcd.db"
	// KindConfigFile names the captured Kind configuration.
	KindConfigFile = "kind-config.yaml"
	// CAPIStateFile names the captured Cluster API state document.
	CAPIStateFile = "capi-state.yaml"
	// VMPrefix prefixes a copied VM disk.
	VMPrefix = "vm-"
	// VMSuffix suffixes a copied VM disk.
	VMSuffix = ".qcow2"
	// SnapshotIDLayout is the UTC snapshot identifier layout.
	SnapshotIDLayout = "2006-01-02T15-04-05Z"
	// SnapshotSchemaVersion is the metadata document version written here.
	SnapshotSchemaVersion = 2
	// StatusComplete marks a fully captured snapshot or complete journal.
	StatusComplete = "complete"
)

const (
	commandExec = "exec"
	commandGet  = "get"
)
