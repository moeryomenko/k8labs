//! Listing published snapshots: what each one holds, how big it is, how old it
//! is, and what retention would do with it.
//!
//! The table, the JSON document, and the prune planner all read the same
//! [entries](ListEntry), so they cannot disagree about what is on disk:
//!
//! - **size** — the bytes recorded in `metadata.json`. That is the snapshot's
//!   own footprint; a reflink copy shares extents with the source disk, so the
//!   apparent size is the honest number to report and to reclaim.
//! - **age** — measured from the creation time in metadata, with the id as the
//!   fallback for a snapshot whose metadata cannot be read (the id *is* the
//!   creation time, to the second).
//! - **integrity** — a complete journal and metadata whose files verify. A
//!   snapshot missing either is reported as untrusted and is never counted as
//!   "recent" without that being visible; see [`ListEntry::trusted`].
//! - **pins** — whether an overlay disk keeps the snapshot alive.
//!
//! Entries are sorted newest first, which is the order `snapshot list` prints
//! and the order retention walks.

use std::path::Path;
use std::time::{SystemTime, UNIX_EPOCH};

use serde::{Deserialize, Serialize};

use super::journal::SnapshotJournal;
use super::overlay::{self, OverlayScan};
use super::{format_timestamp, is_snapshot_id, SnapshotManager, SnapshotMetadata, SnapshotStatus};
use crate::error::{Error, IoOp};

/// Everything known about one published snapshot.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ListEntry {
    /// Snapshot id, which is also the directory name.
    pub id: String,
    /// Creation time in Unix seconds, from metadata or the id.
    pub created_at: u64,
    /// Seconds between the creation time and the reference time.
    pub age_seconds: u64,
    /// Total size of the files metadata recorded.
    pub size_bytes: u64,
    /// Status metadata records, when it was read.
    pub status: Option<SnapshotStatus>,
    /// Whether this is the snapshot `current` names.
    pub current: bool,
    /// Whether the journal reached its complete phase.
    pub journal_complete: bool,
    /// Journal phase, when the journal was read.
    pub journal_phase: Option<String>,
    /// Whether metadata was read and every recorded file verified.
    pub verified: bool,
    /// Problems that make the snapshot untrusted or unusable.
    pub problems: Vec<String>,
    /// Overlays that reference this snapshot as their backing file.
    pub pinned_by: Vec<String>,
}

impl ListEntry {
    /// Whether the snapshot may be trusted as a complete restore point.
    ///
    /// That means a complete journal and metadata that verifies. A snapshot
    /// with an incomplete journal, a failed status, or a failed verification is
    /// *untrusted*, and retention reports it rather than quietly counting it
    /// among the recent snapshots an operator believes are good.
    #[must_use]
    pub fn trusted(&self) -> bool {
        self.journal_complete && self.verified && self.problems.is_empty()
    }

    /// Whether an overlay pins the snapshot.
    #[must_use]
    pub fn pinned(&self) -> bool {
        !self.pinned_by.is_empty()
    }

    /// Age rendered as `3d 4h`, `4h 12m`, or `12m 30s`.
    #[must_use]
    pub fn age(&self) -> String {
        render_age(self.age_seconds)
    }

    /// Size rendered with binary units.
    #[must_use]
    pub fn size(&self) -> String {
        render_size(self.size_bytes)
    }

    /// The status column: metadata's status, or `unreadable` when it was not.
    #[must_use]
    pub fn status_label(&self) -> String {
        match self.status {
            Some(status) if status == SnapshotStatus::Complete && !self.trusted() => {
                format!("{} (untrusted)", status.display())
            }
            Some(status) => status.display().to_string(),
            None => "unreadable".to_string(),
        }
    }
}

/// Render a duration in seconds compactly: the two most significant units.
#[must_use]
pub fn render_age(seconds: u64) -> String {
    let (days, rest) = (seconds / 86_400, seconds % 86_400);
    let (hours, rest) = (rest / 3_600, rest % 3_600);
    let (minutes, secs) = (rest / 60, rest % 60);
    if days > 0 {
        format!("{days}d {hours}h")
    } else if hours > 0 {
        format!("{hours}h {minutes}m")
    } else if minutes > 0 {
        format!("{minutes}m {secs}s")
    } else {
        format!("{secs}s")
    }
}

/// Render a byte count with binary units.
#[must_use]
pub fn render_size(bytes: u64) -> String {
    const UNITS: [&str; 5] = ["B", "KiB", "MiB", "GiB", "TiB"];
    let mut value = bytes as f64;
    let mut unit = 0;
    while value >= 1024.0 && unit + 1 < UNITS.len() {
        value /= 1024.0;
        unit += 1;
    }
    if unit == 0 {
        format!("{bytes} B")
    } else {
        format!("{value:.1} {}", UNITS[unit])
    }
}

/// The Unix time a snapshot id names.
///
/// The id is `YYYY-MM-DDTHH-MM-SSZ`; this inverts
/// [`super::format_timestamp`] so a snapshot whose metadata is unreadable
/// still has an age and still sorts correctly.
#[must_use]
pub fn timestamp_from_id(id: &str) -> Option<u64> {
    if !is_snapshot_id(id) {
        return None;
    }
    let field = |range: std::ops::Range<usize>| id[range].parse::<i64>().ok();
    let (year, month, day) = (field(0..4)?, field(5..7)?, field(8..10)?);
    let (hour, minute, second) = (field(11..13)?, field(14..16)?, field(17..19)?);
    // Howard Hinnant's `days_from_civil`: the inverse of `civil_from_days` in
    // the parent module.
    let year = if month <= 2 { year - 1 } else { year };
    let era = if year >= 0 { year } else { year - 399 } / 400;
    let year_of_era = year - era * 400;
    let month_index = if month > 2 { month - 3 } else { month + 9 };
    let day_of_year = (153 * month_index + 2) / 5 + day - 1;
    let day_of_era = year_of_era * 365 + year_of_era / 4 - year_of_era / 100 + day_of_year;
    let days = era * 146_097 + day_of_era - 719_468;
    let seconds = days * 86_400 + hour * 3_600 + minute * 60 + second;
    u64::try_from(seconds).ok()
}

/// The wall clock in Unix seconds.
#[must_use]
pub fn unix_now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|elapsed| elapsed.as_secs())
        .unwrap_or_default()
}

/// Read every published snapshot, newest first.
///
/// # Errors
///
/// Returns [`Error::Io`] when a snapshot directory cannot be inspected.
pub fn entries(
    manager: &SnapshotManager,
    overlays: &OverlayScan,
    now: u64,
) -> Result<Vec<ListEntry>, Error> {
    let current = manager.current_id();
    let mut entries = Vec::new();
    for id in manager.ids()?.into_iter().rev() {
        entries.push(entry(manager, &id, current.as_deref(), overlays, now)?);
    }
    Ok(entries)
}

/// Read one published snapshot.
///
/// # Errors
///
/// Returns [`Error::Io`] when the journal or metadata cannot be inspected; a
/// journal or metadata that does not parse is a problem on the entry, not an
/// error, so one damaged snapshot never hides the rest.
pub fn entry(
    manager: &SnapshotManager,
    id: &str,
    current: Option<&str>,
    overlays: &OverlayScan,
    now: u64,
) -> Result<ListEntry, Error> {
    let directory = manager.layout().snapshot_dir(id);
    let mut problems = Vec::new();

    let journal = SnapshotJournal::read(&directory);
    let (journal_complete, journal_phase) = match &journal {
        Ok(journal) => {
            if !journal.is_complete() {
                problems.push(format!(
                    "journal: phase {:?} at the {} step, so the snapshot was never completed",
                    journal.phase,
                    journal.current.display()
                ));
            }
            (
                journal.is_complete(),
                Some(journal.phase.display().to_string()),
            )
        }
        Err(error) => {
            problems.push(format!("journal: {}", error.report()));
            (false, None)
        }
    };

    let mut created_at = timestamp_from_id(id).unwrap_or_default();
    let size_bytes;
    let mut status = None;
    let mut verified = false;
    match SnapshotMetadata::read(&directory) {
        Ok(metadata) => {
            created_at = metadata.created_at;
            size_bytes = metadata.total_size();
            status = Some(metadata.status);
            if metadata.status != SnapshotStatus::Complete {
                problems.push(format!(
                    "metadata: status is {}, not complete",
                    metadata.status.display()
                ));
            }
            if metadata.id != id {
                problems.push(format!("metadata: id {} does not match {id}", metadata.id));
            }
            match metadata.verify(&directory) {
                Ok(found) if found.is_empty() => verified = true,
                Ok(found) => problems.extend(found.iter().map(|problem| problem.render())),
                Err(error) => problems.push(error.report()),
            }
        }
        Err(error) => {
            problems.push(error.report());
            // A snapshot written by an older build, or one whose metadata is
            // damaged, still occupies disk: report its real footprint instead
            // of zero, so prune reports the bytes it would reclaim.
            size_bytes = footprint(&directory)?;
        }
    }

    Ok(ListEntry {
        id: id.to_string(),
        created_at,
        age_seconds: now.saturating_sub(created_at),
        size_bytes,
        status,
        current: current == Some(id),
        journal_complete,
        journal_phase,
        verified,
        problems,
        pinned_by: overlays
            .overlays_for(id)
            .iter()
            .map(|path| path.display().to_string())
            .collect(),
    })
}

/// Every byte a snapshot directory occupies, including files metadata does not
/// record (a `kubeconfig` a restore wrote, for example).
///
/// # Errors
///
/// Returns [`Error::Io`] when the directory cannot be walked.
pub fn footprint(directory: &Path) -> Result<u64, Error> {
    let mut total = 0;
    let entries = match std::fs::read_dir(directory) {
        Ok(entries) => entries,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(0),
        Err(source) => return Err(Error::io(IoOp::Read, directory, source)),
    };
    for entry in entries {
        let entry = entry.map_err(|source| Error::io(IoOp::Read, directory, source))?;
        let metadata = entry
            .metadata()
            .map_err(|source| Error::io(IoOp::Read, entry.path(), source))?;
        if metadata.is_dir() {
            total += footprint(&entry.path())?;
        } else {
            total += metadata.len();
        }
    }
    Ok(total)
}

/// What the `current` link says.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum CurrentLink {
    /// The link names a published snapshot.
    Resolved {
        /// The snapshot id.
        id: String,
        /// The target exactly as stored.
        target: String,
    },
    /// There is no `current` link.
    Missing,
    /// `current` exists but is not a symlink.
    NotALink {
        /// The path that is not a symlink.
        path: std::path::PathBuf,
    },
    /// The link points at something that is not a published snapshot.
    Dangling {
        /// The target exactly as stored.
        target: String,
        /// Why the target is not usable.
        reason: String,
    },
}

impl CurrentLink {
    /// The snapshot id when the link is usable.
    #[must_use]
    pub fn id(&self) -> Option<&str> {
        match self {
            Self::Resolved { id, .. } => Some(id),
            _ => None,
        }
    }

    /// Whether the link is present but unusable.
    #[must_use]
    pub fn is_dangling(&self) -> bool {
        matches!(self, Self::Dangling { .. } | Self::NotALink { .. })
    }

    /// One operator-facing description.
    #[must_use]
    pub fn describe(&self) -> String {
        match self {
            Self::Resolved { id, target } => format!("`current` -> {target} ({id})"),
            Self::Missing => "there is no `current` link".to_string(),
            Self::NotALink { path } => {
                format!("{} exists but is not a symlink", path.display())
            }
            Self::Dangling { target, reason } => {
                format!("`current` is dangling: {target} ({reason})")
            }
        }
    }
}

/// Resolve the `current` link against the published snapshots.
///
/// A `current` that is missing, is not a symlink, names something that is not a
/// snapshot id, or points at a snapshot that is not published is *dangling*, and
/// the reason is returned so `snapshot list` and prune report it instead of
/// silently treating the store as having no current snapshot. Prune refuses to
/// delete anything while the link dangles: the target may be the snapshot an
/// operator meant to protect.
///
/// # Errors
///
/// Returns [`Error::Io`] when the link or its target cannot be inspected.
pub fn resolve_current(manager: &SnapshotManager) -> Result<CurrentLink, Error> {
    let layout = manager.layout();
    let link = &layout.current;
    match std::fs::symlink_metadata(link) {
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => Ok(CurrentLink::Missing),
        Err(source) => Err(Error::io(IoOp::Read, link, source)),
        Ok(metadata) if !metadata.file_type().is_symlink() => {
            Ok(CurrentLink::NotALink { path: link.clone() })
        }
        Ok(_) => {
            let target =
                std::fs::read_link(link).map_err(|source| Error::io(IoOp::Read, link, source))?;
            let name = target
                .file_name()
                .and_then(|name| name.to_str())
                .unwrap_or_default()
                .to_string();
            if !is_snapshot_id(&name) {
                return Ok(CurrentLink::Dangling {
                    target: target.display().to_string(),
                    reason: format!("{name:?} is not a snapshot id"),
                });
            }
            match std::fs::metadata(link) {
                Ok(metadata) if metadata.is_dir() => Ok(CurrentLink::Resolved {
                    id: name,
                    target: target.display().to_string(),
                }),
                Ok(_) => Ok(CurrentLink::Dangling {
                    target: target.display().to_string(),
                    reason: "the target is not a directory".to_string(),
                }),
                Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
                    Ok(CurrentLink::Dangling {
                        target: target.display().to_string(),
                        reason: format!(
                            "{name} is not published under {}",
                            layout.snapshots.display()
                        ),
                    })
                }
                Err(source) => Err(Error::io(IoOp::Read, link, source)),
            }
        }
    }
}

/// Scan overlays and read every entry for `manager`.
///
/// # Errors
///
/// See [`entries`] and [`overlay::scan`].
pub fn load(
    manager: &SnapshotManager,
    host_state: Option<&Path>,
    now: u64,
) -> Result<(Vec<ListEntry>, OverlayScan, CurrentLink), Error> {
    let overlays = overlay::scan(&manager.layout(), host_state)?;
    let entries = entries(manager, &overlays, now)?;
    let current = resolve_current(manager)?;
    Ok((entries, overlays, current))
}

/// A snapshot id together with the creation time it names.
#[must_use]
pub fn describe(id: &str) -> String {
    match timestamp_from_id(id).and_then(|seconds| format_timestamp(seconds).ok()) {
        Some(formatted) => format!("{id} ({formatted})"),
        None => id.to_string(),
    }
}

#[cfg(test)]
pub(crate) mod fixtures;
#[cfg(test)]
mod tests;
