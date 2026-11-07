//! Atomic, journaled snapshots of the management plane and the workload VMs.
//!
//! A snapshot captures everything `cluster up` needs to rebuild the lab without
//! provisioning from scratch:
//!
//! - `etcd.db` — a consistent etcd snapshot of the Kind management plane;
//! - `kind-pki.tar` — the Kind control-plane PKI, static pod manifests,
//!   kubeconfigs, and kubelet certificates, without which neither a restored
//!   keyspace nor a recreated node can authenticate (`x509: certificate signed
//!   by unknown authority`);
//! - `kind-config.yaml` — if `etcd.db` cannot be replayed, the Kind cluster is
//!   recreated from this configuration and the index is rebuilt from the CAPI
//!   objects recorded in `capi-state.yaml`;
//! - `capi-state.yaml` — the live Cluster API objects as the restore reads them;
//! - `vm-<machine>.qcow2` — every workload VM disk, copied with reflink when
//!   the filesystem supports it;
//! - `journal.json` — the operation journal, which marks the staging directory
//!   complete before it is published;
//! - `metadata.json` — the restoration inputs and the SHA-256 of every file.
//!
//! The on-disk layout under the configured `global.snapshot_dir` is:
//!
//! ```text
//! <snapshot_dir>/<cluster>/
//! ├── snapshots/<timestamp>/      published snapshots, one directory each
//! │   ├── etcd.db
//! │   ├── kind-pki.tar
//! │   ├── kind-config.yaml
//! │   ├── capi-state.yaml
//! │   ├── vm-*.qcow2
//! │   ├── journal.json
//! │   └── metadata.json
//! ├── staging/                    snapshots under construction
//! ├── current -> snapshots/<timestamp>
//! └── overlay/                    VM overlay disks that reference snapshot bases
//! ```
//!
//! Timestamps are UTC and formatted `YYYY-MM-DDTHH-MM-SSZ`, so the directory
//! names sort lexicographically in chronological order.
//!
//! # Atomicity
//!
//! A snapshot is written into `<cluster>/staging/<timestamp>/`, every file is
//! flushed to disk, `journal.json` is marked complete, and only then is the
//! directory renamed into `snapshots/`. The `current` symlink is replaced by
//! writing `<cluster>/.current.tmp` and renaming it over `current`, which is an
//! atomic operation on a POSIX filesystem. Any failure before the final rename
//! removes the staging directory and leaves the previous snapshot and the
//! `current` symlink exactly as they were. A crash leaves the staging directory
//! behind, which the next run detects and removes.
//!
//! ```no_run
//! use k8labs_core::snapshot::{SnapshotManager, SnapshotRequest};
//!
//! # async fn example() -> Result<(), k8labs_core::Error> {
//! let manager = SnapshotManager::new("/var/lib/k8labs", "k8labs-mgmt");
//! manager.recover()?;
//! for snapshot in manager.list()? {
//!     println!("{}", snapshot.id);
//! }
//! # Ok(())
//! # }
//! ```

pub mod create;
pub mod etcd;
pub mod journal;
pub mod list;
pub mod metadata;
pub mod overlay;
pub mod pki;
pub mod prune;
pub mod recovery;
pub mod restore;
pub mod retention;
pub mod runner;

use std::fs;
use std::io::Write as _;
use std::path::{Path, PathBuf};
use std::time::{SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};
use tracing::{debug, info};

use crate::config::Config;
use crate::error::{Error, IoOp};

pub use create::SnapshotRequest;
pub use journal::{JournalPhase, JournalStep, SnapshotJournal};
pub use list::{CurrentLink, ListEntry};
pub use metadata::{
    CopyMode, DependencyRecord, DiskCopy, EtcdSnapshot, KindClusterIdentity, MetadataPaths,
    RestorePathMode, RestoreRecord, SnapshotFile, SnapshotMetadata, SnapshotStatus,
    SNAPSHOT_SCHEMA_VERSION,
};
pub use overlay::{OverlayReference, OverlayScan, OverlaySource};
pub use pki::{KindPkiArchive, KindPkiRestore};
pub use prune::{DeletedSnapshot, KeepReason, KeptSnapshot, PrunePlan};
pub use recovery::{RecoveryReport, StagedSnapshot};
pub use restore::{RestoreOptions, RestorePath, RestoreReport};
pub use retention::{AutoPrune, OnDown, RetentionPolicy, RetentionReport};

/// Directory holding published snapshots, relative to the cluster directory.
pub const SNAPSHOTS_DIR: &str = "snapshots";
/// Directory holding snapshots under construction.
pub const STAGING_DIR: &str = "staging";
/// Name of the symlink that points at the most recently published snapshot.
pub const CURRENT_LINK: &str = "current";
/// Directory holding VM overlay disks.
pub const OVERLAY_DIR: &str = "overlay";
/// File name of the operation journal inside a snapshot.
pub const JOURNAL_FILE: &str = "journal.json";
/// File name of the metadata document inside a snapshot.
pub const METADATA_FILE: &str = "metadata.json";
/// File name of the etcd snapshot.
pub const ETCD_FILE: &str = "etcd.db";
/// File name of the Kind cluster configuration.
pub const KIND_CONFIG_FILE: &str = "kind-config.yaml";
/// File name of the Kind control-plane PKI and node-state archive.
pub const KIND_PKI_FILE: &str = "kind-pki.tar";
/// File name of the Cluster API state document.
pub const CAPI_STATE_FILE: &str = "capi-state.yaml";
/// Prefix of a workload VM disk copy.
pub const VM_PREFIX: &str = "vm-";
/// Suffix of a workload VM disk copy.
pub const VM_SUFFIX: &str = ".qcow2";
/// Character date and time parts are separated by in a snapshot id.
pub const ID_TIME_SEPARATOR: char = 'T';
/// Suffix of the temporary symlink renamed over [`CURRENT_LINK`].
const CURRENT_TEMPORARY: &str = ".current.tmp";
/// Length of `YYYY-MM-DDTHH-MM-SSZ`.
const ID_LENGTH: usize = 20;

/// Format a Unix timestamp as a lexicographically sortable snapshot id.
///
/// The result is `YYYY-MM-DDTHH-MM-SSZ` in UTC: the date and time are separated
/// by `T` (like RFC 3339) and the time fields by `-`, so the name is safe on
/// every filesystem and sorts with `str::cmp`.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the timestamp falls outside the range the
/// civil-date conversion supports.
pub fn format_timestamp(seconds: u64) -> Result<String, Error> {
    let days = i64::try_from(seconds / 86_400)
        .map_err(|_| Error::Snapshot(format!("timestamp {seconds} is out of range")))?;
    let remainder = seconds % 86_400;
    let (year, month, day) = civil_from_days(days)?;
    let hour = remainder / 3_600;
    let minute = (remainder % 3_600) / 60;
    let second = remainder % 60;
    Ok(format!(
        "{year:04}-{month:02}-{day:02}T{hour:02}-{minute:02}-{second:02}Z"
    ))
}

/// Convert days since 1970-01-01 into a proleptic Gregorian civil date.
///
/// This is Howard Hinnant's `civil_from_days`, which is exact for every day
/// count the calendar supports.
fn civil_from_days(days: i64) -> Result<(i64, u32, u32), Error> {
    let shifted = days
        .checked_add(719_468)
        .ok_or_else(|| Error::Snapshot(format!("day count {days} is out of range")))?;
    let era = if shifted >= 0 {
        shifted
    } else {
        shifted - 146_096
    } / 146_097;
    let day_of_era = shifted - era * 146_097;
    let year_of_era =
        (day_of_era - day_of_era / 1_460 + day_of_era / 36_524 - day_of_era / 146_096) / 365;
    let day_of_year = day_of_era - (365 * year_of_era + year_of_era / 4 - year_of_era / 100);
    let month_index = (5 * day_of_year + 2) / 153;
    let day = u32::try_from(day_of_year - (153 * month_index + 2) / 5 + 1)
        .map_err(|_| Error::Snapshot(format!("day-of-month {day_of_year} is out of range")))?;
    let month = u32::try_from(if month_index < 10 {
        month_index + 3
    } else {
        month_index - 9
    })
    .map_err(|_| Error::Snapshot(format!("month index {month_index} is out of range")))?;
    let year = year_of_era + era * 400 + i64::from(month <= 2);
    Ok((year, month, day))
}

/// The snapshot id for the wall clock, or an error when the clock predates the
/// Unix epoch.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the system clock is unset or invalid.
pub fn current_timestamp_id() -> Result<String, Error> {
    let elapsed = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map_err(|error| {
            Error::Snapshot(format!("system clock is before the Unix epoch: {error}"))
        })?;
    format_timestamp(elapsed.as_secs())
}

/// Whether `value` is a well-formed snapshot id.
///
/// The shape is checked byte by byte and then the calendar fields, so
/// `2026-13-02T…` or `2026-01-02T25-…` is rejected even though it has the right
/// length.
#[must_use]
pub fn is_snapshot_id(value: &str) -> bool {
    let shaped = value.len() == ID_LENGTH
        && value.is_ascii()
        && value.ends_with('Z')
        && value.bytes().enumerate().all(|(index, byte)| match index {
            4 | 7 => byte == b'-',
            10 => byte == ID_TIME_SEPARATOR as u8,
            13 | 16 => byte == b'-',
            19 => byte == b'Z',
            _ => byte.is_ascii_digit(),
        });
    if !shaped {
        return false;
    }
    let field = |range: std::ops::Range<usize>| value[range].parse::<u32>().unwrap_or(0);
    let (month, day) = (field(5..7), field(8..10));
    let (hour, minute, second) = (field(11..13), field(14..16), field(17..19));
    (1..=12).contains(&month) && (1..=31).contains(&day) && hour < 24 && minute < 60 && second < 60
}

/// How a file is compared against the digest recorded in metadata.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum HashCheck {
    /// The recorded digest matches the file.
    Match,
    /// Both are 64 lowercase hexadecimal characters but differ.
    Mismatch,
    /// The file was not readable, so nothing could be compared.
    Unreadable,
}

/// The per-cluster snapshot store.
///
/// Every method takes `&self`; the caller is responsible for holding the
/// cluster advisory lock, which serialises snapshot work with `cluster up`,
/// `cluster down`, and `cluster shutdown`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SnapshotManager {
    root: PathBuf,
    cluster: String,
}

/// Where a `SnapshotManager` keeps its directories.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SnapshotLayout {
    /// `<root>/<cluster>`
    pub cluster_dir: PathBuf,
    /// `<root>/<cluster>/snapshots`
    pub snapshots: PathBuf,
    /// `<root>/<cluster>/staging`
    pub staging: PathBuf,
    /// `<root>/<cluster>/current`
    pub current: PathBuf,
    /// `<root>/<cluster>/overlay`
    pub overlay: PathBuf,
}

impl SnapshotLayout {
    /// The layout of `cluster` under `root`.
    #[must_use]
    pub fn new(root: &Path, cluster: &str) -> Self {
        let cluster_dir = root.join(cluster);
        Self {
            snapshots: cluster_dir.join(SNAPSHOTS_DIR),
            staging: cluster_dir.join(STAGING_DIR),
            current: cluster_dir.join(CURRENT_LINK),
            overlay: cluster_dir.join(OVERLAY_DIR),
            cluster_dir,
        }
    }

    /// The published snapshot directory for `id`.
    #[must_use]
    pub fn snapshot_dir(&self, id: &str) -> PathBuf {
        self.snapshots.join(id)
    }

    /// The staging directory for `id`.
    #[must_use]
    pub fn staging_dir(&self, id: &str) -> PathBuf {
        self.staging.join(id)
    }

    /// The temporary symlink renamed over [`CURRENT_LINK`].
    #[must_use]
    pub fn current_temporary(&self) -> PathBuf {
        self.cluster_dir.join(CURRENT_TEMPORARY)
    }
}

impl SnapshotManager {
    /// A manager for `cluster` under `root`.
    ///
    /// `root` is `global.snapshot_dir` with `~` already expanded.
    #[must_use]
    pub fn new(root: impl Into<PathBuf>, cluster: impl Into<String>) -> Self {
        Self {
            root: root.into(),
            cluster: cluster.into(),
        }
    }

    /// A manager for `cluster` using the snapshot directory the configuration
    /// names, anchored at `working_dir` when the path is relative.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when a `~` path cannot be expanded.
    pub fn from_config(config: &Config, cluster: &str, working_dir: &Path) -> Result<Self, Error> {
        let expanded = crate::config::expand_path(&config.global.snapshot_dir)?;
        let root = if expanded.is_absolute() {
            expanded
        } else {
            working_dir.join(expanded)
        };
        Ok(Self::new(root, cluster))
    }

    /// The configured root of the snapshot store.
    #[must_use]
    pub fn root(&self) -> &Path {
        &self.root
    }

    /// The cluster whose snapshots this manager owns.
    #[must_use]
    pub fn cluster(&self) -> &str {
        &self.cluster
    }

    /// The directory layout for this cluster.
    #[must_use]
    pub fn layout(&self) -> SnapshotLayout {
        SnapshotLayout::new(&self.root, &self.cluster)
    }

    /// Create the cluster directories when they do not exist yet.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when a directory cannot be created.
    pub fn ensure_layout(&self) -> Result<SnapshotLayout, Error> {
        let layout = self.layout();
        for directory in [&layout.snapshots, &layout.staging, &layout.overlay] {
            fs::create_dir_all(directory)
                .map_err(|source| Error::io(IoOp::CreateDir, directory, source))?;
        }
        Ok(layout)
    }

    /// Published snapshot ids, oldest first.
    ///
    /// Entries that are not directories or do not carry a snapshot id are
    /// skipped, so a stray file cannot break `list`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the snapshot directory cannot be read.
    pub fn ids(&self) -> Result<Vec<String>, Error> {
        let directory = self.layout().snapshots;
        let entries = match fs::read_dir(&directory) {
            Ok(entries) => entries,
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
            Err(source) => return Err(Error::io(IoOp::Read, &directory, source)),
        };
        let mut ids = Vec::new();
        for entry in entries {
            let entry = entry.map_err(|source| Error::io(IoOp::Read, &directory, source))?;
            let Ok(name) = entry.file_name().into_string() else {
                debug!("ignoring non-UTF-8 snapshot directory name");
                continue;
            };
            if !is_snapshot_id(&name) || !entry.path().is_dir() {
                continue;
            }
            ids.push(name);
        }
        ids.sort();
        Ok(ids)
    }

    /// The id `current` resolves to, when it is a valid link.
    #[must_use]
    pub fn current_id(&self) -> Option<String> {
        let target = fs::read_link(self.layout().current).ok()?;
        let name = target
            .file_name()
            .and_then(|name| name.to_str())
            .unwrap_or_default()
            .to_string();
        is_snapshot_id(&name).then_some(name)
    }

    /// Whether `id` names a published snapshot.
    #[must_use]
    pub fn exists(&self, id: &str) -> bool {
        is_snapshot_id(id) && self.layout().snapshot_dir(id).is_dir()
    }
}

/// Create a file and write `contents`, flushing the data to disk.
///
/// The file is created fresh, so a partially written file from an earlier
/// attempt can never survive.
///
/// # Errors
///
/// Returns [`Error::Io`] when the file cannot be created, written, or synced.
pub fn write_synced(path: &Path, contents: &[u8]) -> Result<(), Error> {
    write_bytes(path, contents)?;
    fsync_file(path)
}

/// Write a file and flush its data to disk.
///
/// # Errors
///
/// Returns [`Error::Io`] when the file cannot be written or synced.
pub fn fsync_file(path: &Path) -> Result<(), Error> {
    let file = fs::OpenOptions::new()
        .write(true)
        .open(path)
        .map_err(|source| Error::io(IoOp::Write, path, source))?;
    file.sync_all()
        .map_err(|source| Error::io(IoOp::Write, path, source))
}

/// Write a file without syncing it.
///
/// # Errors
///
/// Returns [`Error::Io`] when the file cannot be created or written.
pub fn write_bytes(path: &Path, contents: &[u8]) -> Result<(), Error> {
    let mut file = fs::File::create(path).map_err(|source| Error::io(IoOp::Write, path, source))?;
    file.write_all(contents)
        .map_err(|source| Error::io(IoOp::Write, path, source))?;
    file.flush()
        .map_err(|source| Error::io(IoOp::Write, path, source))
}

/// Flush a directory's entries to disk.
///
/// Renames and file creations are durable only once the directory itself is
/// synced; this is what makes a crash between two renames recoverable.
///
/// # Errors
///
/// Returns [`Error::Io`] when the directory cannot be opened or synced.
pub fn fsync_dir(path: &Path) -> Result<(), Error> {
    let directory = fs::File::open(path).map_err(|source| Error::io(IoOp::Read, path, source))?;
    directory
        .sync_all()
        .map_err(|source| Error::io(IoOp::Write, path, source))
}

/// Recursively flush a directory tree to disk, files first.
///
/// # Errors
///
/// Returns [`Error::Io`] when a file or directory cannot be synced.
pub fn fsync_tree(path: &Path) -> Result<(), Error> {
    let metadata = fs::metadata(path).map_err(|source| Error::io(IoOp::Read, path, source))?;
    if metadata.is_dir() {
        let entries = fs::read_dir(path).map_err(|source| Error::io(IoOp::Read, path, source))?;
        for entry in entries {
            let entry = entry.map_err(|source| Error::io(IoOp::Read, path, source))?;
            fsync_tree(&entry.path())?;
        }
    }
    fsync_dir(path)
}

/// Publish `staging` as `snapshots/<id>` and point `current` at it.
///
/// The order matters: the directory is renamed first, so `current` never names
/// a snapshot that does not exist, and the symlink is replaced with a rename,
/// which is atomic and leaves no window in which `current` is missing.
///
/// # Errors
///
/// Returns [`Error::Io`] when a rename or sync fails.
pub fn publish(layout: &SnapshotLayout, id: &str, staging: &Path) -> Result<PathBuf, Error> {
    let final_dir = layout.snapshot_dir(id);
    fs::rename(staging, &final_dir).map_err(|source| Error::io(IoOp::Write, &final_dir, source))?;
    fsync_dir(&layout.snapshots)?;
    let link = layout.current_temporary();
    if fs::symlink_metadata(&link).is_ok() {
        fs::remove_file(&link).map_err(|source| Error::io(IoOp::Remove, &link, source))?;
    }
    let target = Path::new(SNAPSHOTS_DIR).join(id);
    std::os::unix::fs::symlink(&target, &link)
        .map_err(|source| Error::io(IoOp::Write, &link, source))?;
    fs::rename(&link, &layout.current)
        .map_err(|source| Error::io(IoOp::Write, &layout.current, source))?;
    fsync_dir(&layout.cluster_dir)?;
    info!(snapshot = id, path = %final_dir.display(), "published snapshot");
    Ok(final_dir)
}

/// Remove a directory tree, ignoring a directory that is already gone.
///
/// # Errors
///
/// Returns [`Error::Io`] when removal fails for any reason other than absence.
pub fn remove_tree(path: &Path) -> Result<(), Error> {
    match fs::remove_dir_all(path) {
        Ok(()) => Ok(()),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(()),
        Err(source) => Err(Error::io(IoOp::Remove, path, source)),
    }
}

/// A published snapshot as listed by `k8labs snapshot list`.
///
/// This is the JSON shape the command has always printed. It is a projection of
/// [`ListEntry`], which also carries the age, the journal state, the
/// verification result, and the overlays pinning the snapshot.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq)]
pub struct SnapshotSummary {
    /// Snapshot id.
    pub id: String,
    /// When the snapshot was created, in Unix seconds.
    pub created_at: u64,
    /// Whether this snapshot is the one `current` names.
    pub current: bool,
    /// Total size of every recorded file, in bytes.
    pub size_bytes: u64,
    /// Status recorded in metadata, when the metadata is readable.
    pub status: Option<SnapshotStatus>,
    /// Problems that keep the metadata from being trusted.
    pub problems: Vec<String>,
}

impl From<&ListEntry> for SnapshotSummary {
    fn from(entry: &ListEntry) -> Self {
        Self {
            id: entry.id.clone(),
            created_at: entry.created_at,
            current: entry.current,
            size_bytes: entry.size_bytes,
            status: entry.status,
            problems: entry.problems.clone(),
        }
    }
}

impl SnapshotManager {
    /// Every published snapshot, newest first.
    ///
    /// A snapshot whose metadata cannot be read is still listed, with the
    /// problem recorded, so an operator sees the damage instead of a gap.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the snapshot directory cannot be read.
    pub fn list(&self) -> Result<Vec<SnapshotSummary>, Error> {
        Ok(self
            .entries(list::unix_now())?
            .iter()
            .map(SnapshotSummary::from)
            .collect())
    }

    /// Every published snapshot with its age, integrity, and pins, newest
    /// first.
    ///
    /// The overlay disks are scanned before the entries are built, so
    /// `pinned_by` is accurate for the whole store and not just for the
    /// snapshots that happen to be new.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the store cannot be read.
    pub fn entries(&self, now: u64) -> Result<Vec<ListEntry>, Error> {
        Ok(list::load(self, None, now)?.0)
    }

    /// The newest snapshot id, regardless of integrity.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the snapshot directory cannot be read.
    pub fn latest(&self) -> Result<Option<String>, Error> {
        Ok(self.ids()?.pop())
    }

    /// The retention policy configured for `cluster`, with `--keep` applied.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when `cluster` is not configured or the
    /// override is zero.
    pub fn retention_policy(
        config: &Config,
        cluster: &str,
        keep: Option<usize>,
    ) -> Result<retention::RetentionPolicy, Error> {
        let entry = config
            .clusters
            .get(cluster)
            .ok_or_else(|| Error::Validation(format!("cluster {cluster:?} is not configured")))?;
        retention::RetentionPolicy::from(&entry.retention).with_keep_override(keep)
    }

    /// Delete a published snapshot.
    ///
    /// Deleting the snapshot `current` names is refused: `current` is the
    /// restore anchor for the next `cluster up`, and retention pruning keeps it
    /// too. Moving the link first with another snapshot is the supported way to
    /// make it deletable.
    ///
    /// A snapshot an overlay disk uses as a backing file is refused as well:
    /// the overlay holds only the extents written since the snapshot, so
    /// removing the base corrupts the VM that runs on it. Retention prunes such
    /// a snapshot only when the overlay is gone, and a manual `snapshot delete`
    /// follows the same rule.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the id is malformed, is `current`, or is
    /// still referenced, and [`Error::Io`] when removal fails.
    pub fn delete(&self, id: &str) -> Result<(), Error> {
        if !is_snapshot_id(id) {
            return Err(Error::Snapshot(format!(
                "{id:?} is not a snapshot id; expected YYYY-MM-DDTHH-MM-SSZ"
            )));
        }
        if self.current_id().as_deref() == Some(id) {
            return Err(Error::Snapshot(format!(
                "refusing to delete snapshot {id}: it is the current restore point; \
                 move `current` to another snapshot first"
            )));
        }
        let directory = self.layout().snapshot_dir(id);
        if !directory.is_dir() {
            return Err(Error::Snapshot(format!("snapshot {id} does not exist")));
        }
        let overlays = overlay::scan(&self.layout(), None)?;
        let referencing = overlays.overlays_for(id);
        if !referencing.is_empty() {
            return Err(Error::Snapshot(format!(
                "refusing to delete snapshot {id}: {} overlay disk(s) use it as a backing file \
                 ({}); delete the overlays first",
                referencing.len(),
                referencing
                    .iter()
                    .map(|path| path.display().to_string())
                    .collect::<Vec<_>>()
                    .join(", ")
            )));
        }
        remove_tree(&directory)?;
        fsync_dir(&self.layout().snapshots)?;
        info!(snapshot = id, "deleted snapshot");
        Ok(())
    }
}

/// SHA-256 comparison result between metadata and disk.
///
/// The digest is computed with the same helper the cache uses, so a snapshot
/// checksum and a cache checksum are interchangeable.
#[must_use]
pub fn compare_digest(path: &Path, expected: &str) -> HashCheck {
    match crate::cache::sha256_file(path) {
        Ok(actual) if actual == expected => HashCheck::Match,
        Ok(_) => HashCheck::Mismatch,
        Err(error) => {
            debug!(%error, path = %path.display(), "cannot hash file");
            HashCheck::Unreadable
        }
    }
}

#[cfg(test)]
pub(crate) mod tests;
