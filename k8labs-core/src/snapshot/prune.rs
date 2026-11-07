//! Pruning: which published snapshots retention removes, and why the others
//! stay.
//!
//! The rule is small, but every clause exists because dropping it loses data:
//!
//! 1. **Keep the N most recent complete snapshots.** "Recent" is by creation
//!    time, and "complete" means a finished journal and metadata that verifies.
//!    A damaged snapshot never takes the place of a good one, so a store whose
//!    newest two snapshots are corrupt still keeps its newest two *good* ones
//!    when `keep: 2`.
//! 2. **Never delete the snapshot `current` names.** It is the restore anchor
//!    for the next `cluster up`. A dangling `current` link blocks the whole
//!    run: the link may be one rename away from naming a snapshot, and deleting
//!    that target would turn a recoverable link into a lost snapshot.
//! 3. **Never delete a snapshot an overlay disk uses as a backing file.** The
//!    overlay stores only the extents written since the snapshot; deleting the
//!    base corrupts every VM running on it.
//! 4. **Never delete a snapshot that does not verify.** A failed digest may be
//!    a damaged copy of the last good restore point, and a prune is the wrong
//!    tool to throw it away: it is *pinned* and reported under
//!    [`KeepReason::Untrusted`], so an operator sees the damage and decides.
//!    This is also why a damaged snapshot is never counted as recent: keeping
//!    it would silently push a good snapshot out of the window.
//!
//! Every snapshot that is not one of the N recent ones appears in the result
//! exactly once, as deleted or as kept with a reason, so a prune can never be
//! silent about a snapshot it did not remove.
//!
//! A plan is computed from data only ([`plan`]), so `--dry-run` is the same
//! computation with the execution step skipped, and the bytes it reports are
//! the bytes execution really frees.

use serde::{Deserialize, Serialize};

use super::list::ListEntry;
use super::overlay::OverlayScan;
use super::SnapshotManager;
use crate::error::Error;

/// Why a snapshot survives a prune.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum KeepReason {
    /// It is one of the N most recent complete snapshots.
    Recent,
    /// It is the snapshot `current` names.
    Current,
    /// An overlay disk uses it as a backing file.
    Pinned,
    /// It does not verify: a failed journal or a failed digest.
    Untrusted,
}

impl KeepReason {
    /// Lower-case name used in reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Recent => "recent",
            Self::Current => "current",
            Self::Pinned => "overlay-pinned",
            Self::Untrusted => "untrusted",
        }
    }
}

/// A snapshot a prune deletes.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct DeletedSnapshot {
    /// Snapshot id.
    pub id: String,
    /// Bytes the removal reclaims.
    pub size_bytes: u64,
}

/// A snapshot a prune keeps, and why.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct KeptSnapshot {
    /// Snapshot id.
    pub id: String,
    /// Why it is kept.
    pub reason: KeepReason,
    /// The overlays that pin it, when `reason` is [`KeepReason::Pinned`].
    pub pinned_by: Vec<String>,
    /// Problems that make it untrusted, when `reason` is
    /// [`KeepReason::Untrusted`].
    pub problems: Vec<String>,
}

/// What a prune does, or would do.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub struct PrunePlan {
    /// The number of recent complete snapshots that must survive.
    pub keep: usize,
    /// Whether the run only reports.
    pub dry_run: bool,
    /// Snapshots that are deleted, oldest first.
    pub deleted: Vec<DeletedSnapshot>,
    /// Every snapshot that is kept, sorted by id.
    pub kept: Vec<KeptSnapshot>,
    /// Bytes the deletions reclaim.
    pub reclaimable_bytes: u64,
    /// Problems that make the store unsafe to prune.
    pub blockers: Vec<String>,
    /// Anything the operator has to know.
    pub notes: Vec<String>,
}

impl PrunePlan {
    /// Ids of the snapshots that are deleted, oldest first.
    #[must_use]
    pub fn deleted_ids(&self) -> Vec<String> {
        self.deleted.iter().map(|entry| entry.id.clone()).collect()
    }

    /// Whether the plan may be executed.
    #[must_use]
    pub fn is_safe(&self) -> bool {
        self.blockers.is_empty()
    }

    /// Whether the plan changes anything.
    #[must_use]
    pub fn is_empty(&self) -> bool {
        self.deleted.is_empty()
    }

    /// The kept snapshots with `reason`, in id order.
    #[must_use]
    pub fn kept_with(&self, reason: KeepReason) -> Vec<&KeptSnapshot> {
        self.kept
            .iter()
            .filter(|entry| entry.reason == reason)
            .collect()
    }
}

/// Plan a prune of `entries` and `overlays`.
///
/// `entries` must be newest first, as [`super::list::entries`] returns them.
/// `keep` is the number of recent complete snapshots that must survive; it is
/// the configured value unless `--keep` overrides it. `keep: 0` is refused
/// rather than treated as "delete everything": the configuration validator
/// rejects zero too, and a run that reached here with zero must not quietly
/// destroy the store.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when `keep` is zero.
pub fn plan(
    entries: &[ListEntry],
    overlays: &OverlayScan,
    current: Option<&str>,
    keep: usize,
    dry_run: bool,
) -> Result<PrunePlan, Error> {
    if keep == 0 {
        return Err(Error::Snapshot(
            "retention keep must be greater than zero; use `snapshot delete <id>` to remove a \
             specific snapshot"
                .to_string(),
        ));
    }
    let mut result = PrunePlan {
        keep,
        dry_run,
        ..PrunePlan::default()
    };

    // `entries` is newest first. Only a complete, verified snapshot can be one
    // of the N recent ones; a damaged newest snapshot must not push a good one
    // out of the window.
    let recent: Vec<&str> = entries
        .iter()
        .filter(|entry| entry.trusted())
        .take(keep)
        .map(|entry| entry.id.as_str())
        .collect();

    let mut kept = Vec::with_capacity(entries.len());
    let mut deleted = Vec::new();
    for entry in entries {
        let is_current = current == Some(entry.id.as_str());
        let pinned = overlays.overlays_for(&entry.id);
        if !entry.trusted() {
            kept.push(KeptSnapshot {
                id: entry.id.clone(),
                reason: KeepReason::Untrusted,
                pinned_by: entry.pinned_by.clone(),
                problems: entry.problems.clone(),
            });
            result.notes.push(format!(
                "{} is kept but does not verify: {}",
                entry.id,
                entry.problems.join("; ")
            ));
            continue;
        }
        if is_current {
            if !recent.contains(&entry.id.as_str()) {
                result.notes.push(format!(
                    "{} is the current restore point and is kept although it is older than the \
                     {} most recent snapshot(s)",
                    entry.id, keep
                ));
            }
            kept.push(KeptSnapshot {
                id: entry.id.clone(),
                reason: KeepReason::Current,
                pinned_by: entry.pinned_by.clone(),
                problems: Vec::new(),
            });
            continue;
        }
        if recent.contains(&entry.id.as_str()) {
            kept.push(KeptSnapshot {
                id: entry.id.clone(),
                reason: KeepReason::Recent,
                pinned_by: entry.pinned_by.clone(),
                problems: Vec::new(),
            });
            continue;
        }
        if !pinned.is_empty() {
            result.notes.push(format!(
                "{} is past the retention window but an overlay disk uses it as a backing file: \
                 {}",
                entry.id,
                pinned
                    .iter()
                    .map(|path| path.display().to_string())
                    .collect::<Vec<_>>()
                    .join(", ")
            ));
            kept.push(KeptSnapshot {
                id: entry.id.clone(),
                reason: KeepReason::Pinned,
                pinned_by: entry.pinned_by.clone(),
                problems: Vec::new(),
            });
            continue;
        }
        deleted.push(DeletedSnapshot {
            id: entry.id.clone(),
            size_bytes: entry.size_bytes,
        });
    }

    deleted.sort_by(|left, right| left.id.cmp(&right.id));
    kept.sort_by(|left, right| left.id.cmp(&right.id));
    result.reclaimable_bytes = deleted.iter().map(|entry| entry.size_bytes).sum();
    result.deleted = deleted;
    result.kept = kept;
    Ok(result)
}

/// Add the blockers a prune has to refuse on to `plan`.
///
/// A dangling `current` is the one state where retention cannot be sure which
/// snapshot is protected, so it refuses to act and says why. An unreadable
/// overlay is a second: a disk that may name any snapshot as its base cannot
/// be ruled out as a pin.
pub fn blockers(plan: &mut PrunePlan, dangling_current: Option<&str>, overlays: &OverlayScan) {
    if let Some(description) = dangling_current {
        plan.blockers.push(format!(
            "{description}; repair the link (recovery removes a link to a missing snapshot on \
             the next run) or delete snapshots one by one"
        ));
    }
    for problem in &overlays.problems {
        plan.blockers.push(format!(
            "overlay {} cannot be read ({}), so it cannot be ruled out as a backing-file \
             reference",
            problem.path.display(),
            problem.detail
        ));
    }
}

/// Plan and, unless `dry_run`, execute a prune.
///
/// Every deletion is planned before the first one runs, so a refusal removes
/// nothing. Each deletion then goes through [`SnapshotManager::delete`], which
/// refuses `current` a second time independently of the plan, so a change to
/// the link between planning and execution cannot delete the restore point.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the plan carries a blocker or `keep` is
/// zero, and [`Error::Io`] when a snapshot cannot be removed.
pub fn apply(manager: &SnapshotManager, plan: PrunePlan) -> Result<PrunePlan, Error> {
    if !plan.is_safe() {
        return Err(Error::Snapshot(format!(
            "refusing to prune {}: {}",
            manager.cluster(),
            plan.blockers.join("; ")
        )));
    }
    if plan.dry_run {
        return Ok(plan);
    }
    // The plan was computed by a reporter, which always marks it a dry run;
    // executing it makes the report describe what really happened.
    let mut plan = plan;
    plan.dry_run = false;
    for entry in &plan.deleted {
        manager.delete(&entry.id)?;
    }
    let snapshots = manager.layout().snapshots;
    if snapshots.is_dir() {
        // The bytes are only reclaimed once the directory entries are durable.
        super::fsync_dir(&snapshots)?;
    }
    Ok(plan)
}

/// The size of a snapshot directory on disk, including files metadata does not
/// record.
///
/// Used to report the footprint of a snapshot whose metadata cannot be read,
/// where the recorded size is not available.
///
/// # Errors
///
/// Returns [`Error::Io`] when the directory cannot be walked.
pub fn footprint(manager: &SnapshotManager, id: &str) -> Result<u64, Error> {
    super::list::footprint(&manager.layout().snapshot_dir(id))
}

#[cfg(test)]
mod tests;
