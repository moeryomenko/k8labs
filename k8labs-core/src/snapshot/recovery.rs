//! Crash recovery: discard what an interrupted run left behind.
//!
//! A snapshot is published by a rename, so a crash can leave exactly two
//! shapes behind:
//!
//! - a **staging directory**, whose journal is running or failed, or which has
//!   no journal at all because the process died before the first write;
//! - a **dangling `current` symlink** or a leftover `.current.tmp`, because the
//!   process died between the snapshot rename and the link rename.
//!
//! Recovery removes the first, repairs the second, and never touches a
//! published snapshot: every published directory has a complete journal, which
//! is the commit marker. Running it is idempotent, so it is safe to call at the
//! start of every command that touches the store.

use std::fs;
use std::path::PathBuf;

use serde::{Deserialize, Serialize};
use tracing::{debug, info, warn};

use super::journal::SnapshotJournal;
use super::{remove_tree, SnapshotLayout, SnapshotManager, CURRENT_LINK};
use crate::error::{Error, IoOp};

/// A staging directory found on disk.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StagedSnapshot {
    /// Snapshot id the directory is named after.
    pub id: String,
    /// Full path of the staging directory.
    pub directory: PathBuf,
    /// Journal phase, when the journal is readable.
    pub phase: Option<String>,
    /// Why the directory is considered incomplete.
    pub reason: String,
}

/// What recovery did.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct RecoveryReport {
    /// Staging directories that were removed.
    pub removed: Vec<StagedSnapshot>,
    /// Staging directories that looked complete and were kept.
    pub kept: Vec<StagedSnapshot>,
    /// Whether a dangling `current` symlink was repaired.
    pub repaired_current: bool,
    /// Whether a leftover temporary symlink was removed.
    pub removed_temporary: bool,
}

impl RecoveryReport {
    /// Whether recovery changed anything.
    #[must_use]
    pub fn changed(&self) -> bool {
        !self.removed.is_empty() || self.repaired_current || self.removed_temporary
    }
}

impl SnapshotManager {
    /// Detect and clean up incomplete snapshots left by an interrupted run.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when a staging entry cannot be inspected or
    /// removed.
    pub fn recover(&self) -> Result<RecoveryReport, Error> {
        self.ensure_layout()?;
        recover_layout(&self.layout())
    }
}

/// Clean up the staging area and links described by `layout`.
///
/// # Errors
///
/// Returns [`Error::Io`] when a staging entry cannot be inspected or removed.
pub fn recover_layout(layout: &SnapshotLayout) -> Result<RecoveryReport, Error> {
    let mut report = RecoveryReport::default();
    let entries = match fs::read_dir(&layout.staging) {
        Ok(entries) => entries,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(report),
        Err(source) => return Err(Error::io(IoOp::Read, &layout.staging, source)),
    };
    for entry in entries {
        let entry = entry.map_err(|source| Error::io(IoOp::Read, &layout.staging, source))?;
        let name = entry.file_name().to_string_lossy().into_owned();
        if !super::is_snapshot_id(&name) {
            debug!(entry = %name, "leaving a non-snapshot staging entry alone");
            continue;
        }
        let directory = entry.path();
        let staged = classify(&name, &directory);
        match staged {
            Ok(None) => {
                let staged = StagedSnapshot {
                    id: name.clone(),
                    directory: directory.clone(),
                    phase: Some("complete".to_string()),
                    reason: "complete snapshot waiting for publication".to_string(),
                };
                info!(snapshot = %name, "leaving a complete staging directory for publication");
                report.kept.push(staged);
            }
            Ok(Some(staged)) => {
                warn!(
                    snapshot = %staged.id,
                    reason = %staged.reason,
                    "removing an incomplete snapshot"
                );
                remove_tree(&directory)?;
                report.removed.push(staged);
            }
            Err(error) => {
                // An unreadable journal still means the directory was never
                // completed: the journal is written first and updated last.
                let staged = StagedSnapshot {
                    id: name.clone(),
                    directory: directory.clone(),
                    phase: None,
                    reason: format!("journal unreadable: {}", error.report()),
                };
                warn!(snapshot = %name, "removing a staging directory with no usable journal");
                remove_tree(&directory)?;
                report.removed.push(staged);
            }
        }
    }
    if !report.removed.is_empty() {
        super::fsync_dir(&layout.staging)?;
    }

    let temporary = layout.current_temporary();
    if fs::symlink_metadata(&temporary).is_ok() {
        fs::remove_file(&temporary)
            .map_err(|source| Error::io(IoOp::Remove, &temporary, source))?;
        report.removed_temporary = true;
        warn!(path = %temporary.display(), "removed a leftover `current` symlink");
    }

    match fs::read_link(&layout.current) {
        Ok(target) => {
            let name = target
                .file_name()
                .and_then(|name| name.to_str())
                .unwrap_or_default()
                .to_string();
            if !layout.snapshot_dir(&name).is_dir() {
                fs::remove_file(&layout.current)
                    .map_err(|source| Error::io(IoOp::Remove, &layout.current, source))?;
                report.repaired_current = true;
                warn!(
                    link = %layout.current.display(),
                    target = %name,
                    "removed a `{CURRENT_LINK}` link to a missing snapshot"
                );
            }
        }
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
        // `current` exists but is not a symlink: that is damage an operator
        // must look at, not something recovery should silently delete.
        Err(error) => {
            debug!(path = %layout.current.display(), error = %error, "`current` is not a symlink");
        }
    }
    Ok(report)
}

/// Classify a staging directory.
///
/// `Ok(None)` means the directory holds a complete snapshot and must be left
/// for publication; `Ok(Some(_))` means it is incomplete and must be removed.
///
/// # Errors
///
/// Returns the journal error when the journal cannot be read.
fn classify(id: &str, directory: &std::path::Path) -> Result<Option<StagedSnapshot>, Error> {
    let journal = match SnapshotJournal::read(directory) {
        Ok(journal) => journal,
        Err(error) => {
            return Ok(Some(StagedSnapshot {
                id: id.to_string(),
                directory: directory.to_path_buf(),
                phase: None,
                reason: error.report(),
            }))
        }
    };
    if journal.is_complete() {
        return Ok(None);
    }
    Ok(Some(StagedSnapshot {
        id: id.to_string(),
        directory: directory.to_path_buf(),
        phase: Some(journal.phase.display().to_string()),
        reason: match (&journal.error, journal.phase.display()) {
            (Some(error), _) => format!("{}: {error}", journal.phase.display()),
            (None, phase) => format!(
                "{phase} snapshot interrupted during the {} step",
                journal.current.display()
            ),
        },
    }))
}

#[cfg(test)]
mod tests;
