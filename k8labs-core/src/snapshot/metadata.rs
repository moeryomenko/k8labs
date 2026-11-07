//! The `metadata.json` model: restoration inputs and file digests.
//!
//! `metadata.json` is the single document a restore reads to know what a
//! snapshot contains and how to use it. It records:
//!
//! - the snapshot id and creation time, so the id in the directory name can be
//!   cross-checked;
//! - the paths and versions of the inputs (`etcd.db`, `kind-pki.tar`,
//!   `kind-config.yaml`, `capi-state.yaml`) plus the etcd member identity the
//!   snapshot was taken from, because `etcdutl snapshot restore` needs it;
//! - the Kind PKI archive, its digest, and the node address it was taken on,
//!   because a recreated node only authenticates the restored keyspace when it
//!   is given the archived CA;
//! - which restore path `cluster up` should take without being asked;
//! - one [`SnapshotFile`] per file, with its size and SHA-256;
//! - the VM disks, each with the copy mode (reflink or full copy) that was
//!   actually used;
//! - the restore history, so a snapshot restored before can report it.
//!
//! Every field is mandatory in the document; defaults exist only for values a
//! reader may legitimately add later. Unknown fields are rejected, so a typo in
//! a hand-edited snapshot fails loudly instead of silently dropping a check.

use std::path::Path;

use serde::{Deserialize, Serialize};

use super::pki::KindPkiArchive;
use super::{
    compare_digest, write_synced, HashCheck, CAPI_STATE_FILE, ETCD_FILE, JOURNAL_FILE,
    KIND_CONFIG_FILE, METADATA_FILE,
};
use crate::error::{Error, IoOp};

/// Version of the `metadata.json` document this build writes.
pub const SNAPSHOT_SCHEMA_VERSION: u32 = 2;

/// Which restore a snapshot is built for.
///
/// A snapshot that carries the Kind PKI archive restores into a recreated
/// cluster; a snapshot written before the archive existed can only be replayed
/// into the running one, so `cluster up` must not try to recreate for it.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum RestorePathMode {
    /// Replay into the running management plane (`etcd.db` only).
    Etcd,
    /// Recreate the Kind cluster and install the archived PKI first.
    KindRecreate,
}

impl RestorePathMode {
    /// Lower-case name used in metadata and reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Etcd => "etcd",
            Self::KindRecreate => "kind-recreate",
        }
    }
}

/// How a VM disk reached the snapshot directory.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CopyMode {
    /// A copy-on-write copy (`cp --reflink=auto`), sharing extents with the
    /// source file.
    Reflink,
    /// A byte-for-byte copy, used when the filesystem cannot share extents.
    Full,
}

impl CopyMode {
    /// Lower-case name used in reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Reflink => "reflink",
            Self::Full => "full",
        }
    }
}

/// Lifecycle state of a snapshot directory.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum SnapshotStatus {
    /// Every file was written, hashed, and synced, and the journal completed.
    Complete,
    /// A previous restore left the snapshot unusable.
    Failed,
}

impl SnapshotStatus {
    /// Lower-case name used in reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Complete => "complete",
            Self::Failed => "failed",
        }
    }
}

/// One file inside a snapshot directory.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SnapshotFile {
    /// File name relative to the snapshot directory.
    pub name: String,
    /// Size in bytes.
    pub size: u64,
    /// Lowercase hexadecimal SHA-256 of the contents.
    pub sha256: String,
}

impl SnapshotFile {
    /// Record the file at `path`, which must be named `name`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the file cannot be read and
    /// [`Error::Snapshot`] when its size cannot be represented.
    pub fn record(directory: &Path, name: &str) -> Result<Self, Error> {
        let path = directory.join(name);
        let metadata =
            std::fs::metadata(&path).map_err(|source| Error::io(IoOp::Read, &path, source))?;
        let sha256 = crate::cache::sha256_file(&path)?;
        Ok(Self {
            name: name.to_string(),
            size: metadata.len(),
            sha256,
        })
    }

    /// Whether the file on disk still matches the recorded digest and size.
    ///
    /// A file that disappears, changes size, or changes content all report a
    /// problem; which one is not distinguished because every case makes the
    /// snapshot unusable.
    #[must_use]
    pub fn check(&self, directory: &Path) -> HashCheck {
        let path = directory.join(&self.name);
        match std::fs::metadata(&path) {
            Ok(metadata) if metadata.len() != self.size => HashCheck::Mismatch,
            Ok(_) => compare_digest(&path, &self.sha256),
            Err(_) => HashCheck::Unreadable,
        }
    }
}

/// A workload VM disk captured by the snapshot.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DiskCopy {
    /// Machine name, as the HostAgent names its artifact directory.
    pub machine: String,
    /// Source file on the host.
    pub source: String,
    /// Name of the copy inside the snapshot directory (`vm-<machine>.qcow2`).
    pub file: String,
    /// Whether the copy shares extents with the source.
    pub copy_mode: CopyMode,
    /// Size of the copy in bytes.
    pub size: u64,
    /// Lowercase hexadecimal SHA-256 of the copy.
    pub sha256: String,
}

/// A snapshot file another snapshot depends on.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct DependencyRecord {
    /// Machine whose overlay disk references the snapshot.
    pub machine: String,
    /// Overlay path, relative to the cluster directory when possible.
    pub overlay: String,
    /// Snapshot id the overlay's backing file comes from.
    pub snapshot: String,
}

/// The Kind identity the etcd snapshot was taken from.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct EtcdSnapshot {
    /// File name of the etcd snapshot inside the snapshot directory.
    pub file: String,
    /// etcd member name (`--name` at restore time).
    pub member: String,
    /// Member peer URL the cluster was running with.
    pub peer_url: String,
    /// Client endpoint the snapshot was read from.
    pub endpoint: String,
    /// Revision the snapshot was taken at.
    pub revision: u64,
    /// Keys carried by the snapshot.
    pub keys: u64,
    /// Bytes carried by the snapshot.
    pub size: u64,
    /// Server version reported by `etcdctl snapshot save`.
    pub server_version: String,
}

/// The Kind cluster a restore recreates.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct KindClusterIdentity {
    /// Kind cluster name (`--name`).
    pub name: String,
    /// Node container name as it existed when the snapshot was taken.
    ///
    /// Recorded for diagnostics only: on a Podman host Kind names the node
    /// after the Pod IP, so a recreated cluster must rediscover it.
    pub node: String,
    /// File name of the captured Kind configuration.
    pub config_file: String,
    /// SHA-256 of the captured configuration.
    pub config_sha256: String,
}

/// File names inside a snapshot directory.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct MetadataPaths {
    /// The etcd snapshot.
    pub etcd: String,
    /// The Kind PKI and node-state archive, when the snapshot carries one.
    #[serde(default)]
    pub kind_pki: Option<String>,
    /// The Kind configuration.
    pub kind_config: String,
    /// The Cluster API state document.
    pub capi_state: String,
    /// The operation journal.
    pub journal: String,
}

impl Default for MetadataPaths {
    fn default() -> Self {
        Self {
            etcd: ETCD_FILE.to_string(),
            kind_pki: None,
            kind_config: KIND_CONFIG_FILE.to_string(),
            capi_state: CAPI_STATE_FILE.to_string(),
            journal: JOURNAL_FILE.to_string(),
        }
    }
}

/// One restore of this snapshot.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RestoreRecord {
    /// Unix timestamp of the restore.
    pub restored_at: u64,
    /// Whether the restore completed.
    pub succeeded: bool,
    /// The path the restore took, for example `etcd`.
    pub mode: String,
    /// A short description of the outcome.
    pub detail: String,
}

/// The `metadata.json` document.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SnapshotMetadata {
    /// Document version; must equal [`SNAPSHOT_SCHEMA_VERSION`].
    pub schema_version: u32,
    /// Snapshot id, which equals the directory name.
    pub id: String,
    /// Configured cluster the snapshot belongs to.
    pub cluster: String,
    /// Kind cluster name.
    pub kind_cluster: String,
    /// Creation time in Unix seconds.
    pub created_at: u64,
    /// Lifecycle state.
    pub status: SnapshotStatus,
    /// The k8labs build that wrote the snapshot.
    pub tool_version: String,
    /// Fixed file names.
    pub paths: MetadataPaths,
    /// Etcd identity and statistics.
    pub etcd: EtcdSnapshot,
    /// Kind identity and configuration digest.
    pub kind: KindClusterIdentity,
    /// The Kind PKI archive, when the snapshot carries one.
    #[serde(default)]
    pub kind_pki: Option<KindPkiArchive>,
    /// The restore path `cluster up` takes without being asked.
    #[serde(default = "default_restore_path")]
    pub restore_path: RestorePathMode,
    /// Every file inside the snapshot, `metadata.json` excluded.
    pub files: Vec<SnapshotFile>,
    /// VM disk copies.
    #[serde(default)]
    pub vm_disks: Vec<DiskCopy>,
    /// Snapshots other snapshots depend on.
    #[serde(default)]
    pub dependencies: Vec<DependencyRecord>,
    /// Restores performed from this snapshot.
    #[serde(default)]
    pub restores: Vec<RestoreRecord>,
    /// Free-form note, for example why a snapshot was marked failed.
    #[serde(default)]
    pub note: Option<String>,
}

impl SnapshotMetadata {
    /// Total size of the recorded files.
    #[must_use]
    pub fn total_size(&self) -> u64 {
        self.files.iter().map(|file| file.size).sum()
    }

    /// The PKI archive record, when the snapshot was written by a build that
    /// captures it.
    #[must_use]
    pub fn pki(&self) -> Option<&KindPkiArchive> {
        self.kind_pki.as_ref()
    }

    /// Whether a recreated Kind cluster can be made to serve this snapshot.
    ///
    /// It can when the archive is recorded and the file it names is listed in
    /// `files`, which is what verification checks the digest of.
    #[must_use]
    pub fn supports_kind_recreate(&self) -> bool {
        match &self.kind_pki {
            Some(pki) => self.files.iter().any(|file| file.name == pki.file),
            None => false,
        }
    }

    /// The disk copies, one record per machine.
    #[must_use]
    pub fn disk_for(&self, machine: &str) -> Option<&DiskCopy> {
        self.vm_disks.iter().find(|disk| disk.machine == machine)
    }

    /// Read `metadata.json` from a snapshot directory.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the file cannot be read and
    /// [`Error::Snapshot`] when it is not valid metadata for this build.
    pub fn read(directory: &Path) -> Result<Self, Error> {
        let path = directory.join(METADATA_FILE);
        let contents = std::fs::read_to_string(&path)
            .map_err(|source| Error::io(IoOp::Read, &path, source))?;
        let metadata: Self = serde_json::from_str(&contents).map_err(|error| {
            Error::Snapshot(format!(
                "invalid snapshot metadata {}: {error}",
                path.display()
            ))
        })?;
        metadata.validate()?;
        Ok(metadata)
    }

    /// Write `metadata.json`, flushing it to disk.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the document does not serialise and
    /// [`Error::Io`] when the file cannot be written.
    pub fn write(&self, directory: &Path) -> Result<(), Error> {
        let path = directory.join(METADATA_FILE);
        let mut rendered = serde_json::to_vec_pretty(self)
            .map_err(|error| Error::Snapshot(format!("failed to render metadata: {error}")))?;
        rendered.push(b'\n');
        write_synced(&path, &rendered)
    }

    /// Check the document against the snapshot id and this build's schema.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] listing every inconsistency.
    pub fn validate(&self) -> Result<(), Error> {
        let mut problems = Vec::new();
        if self.schema_version != SNAPSHOT_SCHEMA_VERSION {
            problems.push(format!(
                "schema_version {} is not supported; this build requires {SNAPSHOT_SCHEMA_VERSION}",
                self.schema_version
            ));
        }
        if !super::is_snapshot_id(&self.id) {
            problems.push(format!("id {:?} is not a snapshot id", self.id));
        }
        if self.cluster.is_empty() {
            problems.push("cluster must not be empty".to_string());
        }
        if self.kind_cluster.is_empty() {
            problems.push("kind_cluster must not be empty".to_string());
        }
        if self.paths.etcd.is_empty() || self.paths.kind_config.is_empty() {
            problems.push("paths must name every restoration input".to_string());
        }
        if let Some(pki) = &self.kind_pki {
            if pki.file.is_empty() || pki.file != self.paths.kind_pki.as_deref().unwrap_or_default()
            {
                problems
                    .push("kind_pki.file must name the archive paths.kind_pki records".to_string());
            }
            if pki.sha256.len() != 64 || !pki.sha256.bytes().all(|byte| byte.is_ascii_hexdigit()) {
                problems.push(format!("{} has a malformed SHA-256", pki.file));
            }
            if pki.paths.is_empty() {
                problems.push("kind_pki.paths must list the archived directories".to_string());
            }
        }
        if self.etcd.member.is_empty() {
            problems
                .push("etcd.member is required for `etcdutl snapshot restore --name`".to_string());
        }
        let mut seen = std::collections::BTreeSet::new();
        for file in &self.files {
            if !seen.insert(file.name.as_str()) {
                problems.push(format!("{} is recorded more than once", file.name));
            }
            if file.sha256.len() != 64 || !file.sha256.bytes().all(|byte| byte.is_ascii_hexdigit())
            {
                problems.push(format!("{} has a malformed SHA-256", file.name));
            }
        }
        if problems.is_empty() {
            Ok(())
        } else {
            Err(Error::Snapshot(problems.join("; ")))
        }
    }

    /// Verify every recorded file against disk.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when a recorded file cannot even be inspected.
    pub fn verify(&self, directory: &Path) -> Result<Vec<VerificationProblem>, Error> {
        let mut problems = Vec::new();
        for file in &self.files {
            match file.check(directory) {
                HashCheck::Match => {}
                HashCheck::Mismatch => problems.push(VerificationProblem::DigestMismatch {
                    name: file.name.clone(),
                }),
                HashCheck::Unreadable => problems.push(VerificationProblem::Missing {
                    name: file.name.clone(),
                }),
            }
        }
        for required in [
            &self.paths.etcd,
            &self.paths.kind_config,
            &self.paths.capi_state,
            &self.paths.journal,
        ] {
            if !self.files.iter().any(|file| &file.name == required) {
                problems.push(VerificationProblem::NotRecorded {
                    name: required.clone(),
                });
            }
        }
        if let Some(pki) = &self.kind_pki {
            if !self.files.iter().any(|file| file.name == pki.file) {
                problems.push(VerificationProblem::NotRecorded {
                    name: pki.file.clone(),
                });
            }
        }
        for disk in &self.vm_disks {
            if !disk.file.starts_with(super::VM_PREFIX) || !disk.file.ends_with(super::VM_SUFFIX) {
                problems.push(VerificationProblem::UnexpectedDiskName {
                    name: disk.file.clone(),
                });
            }
        }
        Ok(problems)
    }
}

/// The restore path recorded by snapshots written before the PKI archive
/// existed: they could only ever be replayed into the running plane.
fn default_restore_path() -> RestorePathMode {
    RestorePathMode::Etcd
}

/// One integrity problem found by [`SnapshotMetadata::verify`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum VerificationProblem {
    /// A recorded file failed its SHA-256 check.
    DigestMismatch {
        /// File name.
        name: String,
    },
    /// A recorded file could not be read.
    Missing {
        /// File name.
        name: String,
    },
    /// A required input exists but is not listed in metadata.
    NotRecorded {
        /// File name.
        name: String,
    },
    /// A VM disk record carries a name that does not follow `vm-*.qcow2`.
    UnexpectedDiskName {
        /// Recorded name.
        name: String,
    },
}

impl VerificationProblem {
    /// One operator-facing line.
    #[must_use]
    pub fn render(&self) -> String {
        match self {
            Self::DigestMismatch { name } => format!("{name}: SHA-256 does not match metadata"),
            Self::Missing { name } => format!("{name}: recorded but unreadable"),
            Self::NotRecorded { name } => format!("{name}: required input is not recorded"),
            Self::UnexpectedDiskName { name } => {
                format!("{name}: VM disk names must be vm-<machine>.qcow2")
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::snapshot::{format_timestamp, CopyMode, KIND_PKI_FILE};

    fn sample(directory: &Path, id: &str) -> SnapshotMetadata {
        let etcd = SnapshotFile::record(directory, ETCD_FILE).expect("etcd recorded");
        let etcd_size = etcd.size;
        let mut files = vec![etcd];
        for name in [KIND_CONFIG_FILE, CAPI_STATE_FILE, JOURNAL_FILE] {
            files.push(SnapshotFile::record(directory, name).expect("input recorded"));
        }
        SnapshotMetadata {
            schema_version: SNAPSHOT_SCHEMA_VERSION,
            id: id.to_string(),
            cluster: "k8labs".to_string(),
            kind_cluster: "k8labs-mgmt".to_string(),
            created_at: 1_700_000_000,
            status: SnapshotStatus::Complete,
            tool_version: "0.1.0".to_string(),
            paths: MetadataPaths::default(),
            etcd: EtcdSnapshot {
                file: ETCD_FILE.to_string(),
                member: "k8labs-mgmt-control-plane".to_string(),
                peer_url: "https://10.89.0.3:2380".to_string(),
                endpoint: "https://127.0.0.1:2379".to_string(),
                revision: 520,
                keys: 361,
                size: etcd_size,
                server_version: "3.7.0".to_string(),
            },
            kind: KindClusterIdentity {
                name: "k8labs-mgmt".to_string(),
                node: "k8labs-mgmt-control-plane".to_string(),
                config_file: KIND_CONFIG_FILE.to_string(),
                config_sha256: files[1].sha256.clone(),
            },
            kind_pki: None,
            restore_path: RestorePathMode::Etcd,
            files,
            vm_disks: Vec::new(),
            dependencies: Vec::new(),
            restores: Vec::new(),
            note: None,
        }
    }

    fn populated() -> (tempfile::TempDir, String) {
        let directory = tempfile::tempdir().expect("temp dir");
        let id = format_timestamp(1_700_000_000).expect("timestamp");
        std::fs::write(directory.path().join(ETCD_FILE), b"etcd-bytes").expect("etcd");
        std::fs::write(directory.path().join(KIND_CONFIG_FILE), b"kind: Cluster\n")
            .expect("kind config");
        std::fs::write(directory.path().join(CAPI_STATE_FILE), b"kind: List\n")
            .expect("capi state");
        std::fs::write(directory.path().join(JOURNAL_FILE), b"{}\n").expect("journal");
        (directory, id)
    }

    #[test]
    fn metadata_round_trips_through_json() {
        let (directory, id) = populated();
        let metadata = sample(directory.path(), &id);
        metadata.write(directory.path()).expect("metadata written");
        let read = SnapshotMetadata::read(directory.path()).expect("metadata read");
        assert_eq!(read, metadata);
        assert_eq!(read.total_size(), 10 + 14 + 11 + 3);
        assert!(read.verify(directory.path()).expect("verify").is_empty());
    }

    #[test]
    fn metadata_is_a_stable_json_document() {
        let (directory, id) = populated();
        let metadata = sample(directory.path(), &id);
        let rendered = serde_json::to_value(&metadata).expect("serialisable");
        for key in [
            "schema_version",
            "id",
            "cluster",
            "kind_cluster",
            "created_at",
            "status",
            "tool_version",
            "paths",
            "etcd",
            "kind",
            "files",
            "vm_disks",
            "dependencies",
            "restores",
            "restore_path",
        ] {
            assert!(rendered.get(key).is_some(), "metadata is missing {key}");
        }
        assert_eq!(rendered["status"], serde_json::json!("complete"));
        assert_eq!(rendered["restore_path"], serde_json::json!("etcd"));
        assert_eq!(rendered["paths"]["kind_pki"], serde_json::Value::Null);
        assert_eq!(rendered["paths"]["etcd"], serde_json::json!("etcd.db"));
    }

    #[test]
    fn metadata_rejects_unknown_fields() {
        let (directory, id) = populated();
        let metadata = sample(directory.path(), &id);
        let mut rendered = serde_json::to_value(&metadata).expect("serialisable");
        rendered["unexpected"] = serde_json::json!(true);
        std::fs::write(
            directory.path().join(METADATA_FILE),
            serde_json::to_vec(&rendered).expect("json"),
        )
        .expect("written");
        let error = SnapshotMetadata::read(directory.path()).expect_err("unknown field rejected");
        assert!(error.report().contains("unexpected"), "{}", error.report());
    }

    #[test]
    fn metadata_rejects_unsupported_schema() {
        let (directory, id) = populated();
        let mut metadata = sample(directory.path(), &id);
        metadata.schema_version = 99;
        let error = metadata.validate().expect_err("schema 99 rejected");
        assert!(error.report().contains("schema_version 99"));
    }

    #[test]
    fn verify_detects_a_changed_file() {
        let (directory, id) = populated();
        let metadata = sample(directory.path(), &id);
        std::fs::write(directory.path().join(ETCD_FILE), b"tampered").expect("tamper");
        let problems = metadata.verify(directory.path()).expect("verify runs");
        assert_eq!(
            problems,
            vec![VerificationProblem::DigestMismatch {
                name: ETCD_FILE.to_string()
            }]
        );
    }

    #[test]
    fn verify_detects_a_missing_file() {
        let (directory, id) = populated();
        let metadata = sample(directory.path(), &id);
        std::fs::remove_file(directory.path().join(CAPI_STATE_FILE)).expect("remove");
        let problems = metadata.verify(directory.path()).expect("verify runs");
        assert_eq!(
            problems,
            vec![VerificationProblem::Missing {
                name: CAPI_STATE_FILE.to_string()
            }]
        );
    }

    #[test]
    fn verify_requires_every_input_to_be_recorded() {
        let (directory, id) = populated();
        let mut metadata = sample(directory.path(), &id);
        metadata.files.retain(|file| file.name != KIND_CONFIG_FILE);
        let problems = metadata.verify(directory.path()).expect("verify runs");
        assert!(problems.contains(&VerificationProblem::NotRecorded {
            name: KIND_CONFIG_FILE.to_string()
        }));
    }

    #[test]
    fn copy_mode_and_status_render() {
        assert_eq!(CopyMode::Reflink.display(), "reflink");
        assert_eq!(CopyMode::Full.display(), "full");
        assert_eq!(SnapshotStatus::Complete.display(), "complete");
        assert_eq!(SnapshotStatus::Failed.display(), "failed");
        assert_eq!(
            serde_json::to_value(CopyMode::Reflink).expect("json"),
            serde_json::json!("reflink")
        );
    }

    #[test]
    fn metadata_without_the_pki_archive_still_reads() {
        // A snapshot written by the build before the archive existed must keep
        // working: both fields default and the snapshot is replayable.
        let (directory, id) = populated();
        let metadata = sample(directory.path(), &id);
        let mut rendered = serde_json::to_value(&metadata).expect("serialisable");
        let document = rendered.as_object_mut().expect("object");
        document.remove("kind_pki");
        document.remove("restore_path");
        document
            .get_mut("paths")
            .and_then(serde_json::Value::as_object_mut)
            .expect("paths")
            .remove("kind_pki");
        std::fs::write(
            directory.path().join(METADATA_FILE),
            serde_json::to_vec(&rendered).expect("json"),
        )
        .expect("written");
        let read = SnapshotMetadata::read(directory.path()).expect("legacy metadata reads");
        assert!(read.kind_pki.is_none());
        assert!(!read.supports_kind_recreate());
        assert_eq!(read.restore_path, RestorePathMode::Etcd);
        assert!(read.verify(directory.path()).expect("verify").is_empty());
    }

    #[test]
    fn pki_archive_is_recorded_and_verified() {
        let (directory, id) = populated();
        std::fs::write(directory.path().join(KIND_PKI_FILE), b"archive").expect("archive");
        let mut metadata = sample(directory.path(), &id);
        metadata
            .files
            .push(SnapshotFile::record(directory.path(), KIND_PKI_FILE).expect("archive hashed"));
        metadata.paths.kind_pki = Some(KIND_PKI_FILE.to_string());
        metadata.kind_pki = Some(super::KindPkiArchive {
            file: KIND_PKI_FILE.to_string(),
            node_ip: "10.89.0.3".to_string(),
            paths: vec![
                "etc/kubernetes".to_string(),
                "var/lib/kubelet/pki".to_string(),
            ],
            size: 7,
            sha256: metadata.files.last().expect("archive").sha256.clone(),
            compression: "none".to_string(),
        });
        metadata.restore_path = RestorePathMode::KindRecreate;
        metadata.validate().expect("valid");
        metadata.write(directory.path()).expect("written");
        let read = SnapshotMetadata::read(directory.path()).expect("readable");
        assert!(read.supports_kind_recreate());
        assert_eq!(read.restore_path.display(), "kind-recreate");
        assert!(read.verify(directory.path()).expect("verify").is_empty());

        // Damage shows up once, as a digest mismatch for the archive file.
        std::fs::write(directory.path().join(KIND_PKI_FILE), b"tampered").expect("tamper");
        let problems = read.verify(directory.path()).expect("verify runs");
        assert_eq!(problems.len(), 1, "{problems:?}");
        assert!(problems[0].render().contains(KIND_PKI_FILE));
    }

    #[test]
    fn pki_record_must_match_the_recorded_path() {
        let (directory, id) = populated();
        let mut metadata = sample(directory.path(), &id);
        metadata.paths.kind_pki = Some(KIND_PKI_FILE.to_string());
        metadata.kind_pki = Some(super::KindPkiArchive {
            file: "other.tar.zst".to_string(),
            node_ip: "10.89.0.3".to_string(),
            paths: ["etc/kubernetes".to_string()].to_vec(),
            size: 1,
            sha256: "0".repeat(64),
            compression: "none".to_string(),
        });
        let error = metadata.validate().expect_err("mismatched name rejected");
        assert!(
            error.report().contains("kind_pki.file"),
            "{}",
            error.report()
        );

        let mut metadata = sample(directory.path(), &id);
        metadata.paths.kind_pki = Some(KIND_PKI_FILE.to_string());
        metadata.kind_pki = Some(super::KindPkiArchive {
            file: KIND_PKI_FILE.to_string(),
            node_ip: "10.89.0.3".to_string(),
            paths: Vec::new(),
            size: 1,
            sha256: "not-a-digest".to_string(),
            compression: "none".to_string(),
        });
        let error = metadata.validate().expect_err("bad record rejected");
        assert!(
            error.report().contains("malformed SHA-256"),
            "{}",
            error.report()
        );
        assert!(
            error.report().contains("kind_pki.paths"),
            "{}",
            error.report()
        );
    }

    #[test]
    fn unrecorded_pki_archive_is_a_verification_problem() {
        let (directory, id) = populated();
        let mut metadata = sample(directory.path(), &id);
        metadata.paths.kind_pki = Some(KIND_PKI_FILE.to_string());
        metadata.kind_pki = Some(super::KindPkiArchive {
            file: KIND_PKI_FILE.to_string(),
            node_ip: "10.89.0.3".to_string(),
            paths: ["etc/kubernetes".to_string()].to_vec(),
            size: 1,
            sha256: "0".repeat(64),
            compression: "none".to_string(),
        });
        let problems = metadata.verify(directory.path()).expect("verify runs");
        assert!(problems.contains(&VerificationProblem::NotRecorded {
            name: KIND_PKI_FILE.to_string()
        }));
        assert!(!metadata.supports_kind_recreate());
    }

    #[test]
    fn disk_lookup_is_by_machine() {
        let (directory, id) = populated();
        let mut metadata = sample(directory.path(), &id);
        metadata.vm_disks.push(DiskCopy {
            machine: "k8labs-md-0-abc".to_string(),
            source: "/state/vms/k8labs-md-0-abc-root.qcow2".to_string(),
            file: "vm-k8labs-md-0-abc.qcow2".to_string(),
            copy_mode: CopyMode::Reflink,
            size: 4096,
            sha256: "0".repeat(64),
        });
        assert_eq!(
            metadata
                .disk_for("k8labs-md-0-abc")
                .expect("disk recorded")
                .copy_mode,
            CopyMode::Reflink
        );
        assert!(metadata.disk_for("missing").is_none());
    }
}
