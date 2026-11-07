//! The retention policy: how `snapshot prune` and `cluster down` decide what to
//! keep.
//!
//! Two knobs describe the policy, and a third says whether `cluster down` runs
//! it at all:
//!
//! ```yaml
//! snapshots:
//!   retention:
//!     keep: 3                  # snapshots kept per cluster
//!     staging_retention_days: 7
//!   auto_prune: true           # prune after a successful `cluster down`
//!   on_down: snapshot          # snapshot, or skip
//! ```
//!
//! `keep` is the number of recent complete snapshots that survive; the meaning
//! of "recent", and the two snapshots that are never deleted whatever `keep`
//! says, are defined in [`super::prune`]. This module adds the three things the
//! planner cannot know on its own:
//!
//! - **where the overlays are** — `<cluster>/overlay` and the HostAgent's
//!   `vms/` directory both hold disks that may name a snapshot as their backing
//!   file, so both are scanned before anything is removed;
//! - **which `keep` applies** — `--keep` overrides the configuration for one
//!   run, and never lets a typo turn into "keep everything" or "keep nothing":
//!   zero is refused by both layers;
//! - **whether to run at all** — [`AutoPrune`] carries the `auto_prune` decision
//!   and the override from `cluster down --keep`, so the CLI does not have to
//!   re-derive policy.
//!
//! ```no_run
//! use k8labs_core::snapshot::retention::{self, AutoPrune, OnDown, RetentionPolicy};
//!
//! # fn example(manager: &k8labs_core::snapshot::SnapshotManager) -> Result<(), k8labs_core::Error> {
//! let policy = RetentionPolicy::configured(3, true, OnDown::Snapshot);
//! let _report = retention::run(manager, &policy, AutoPrune::Configured, None, None)?;
//! # Ok(())
//! # }
//! ```

use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};

use super::list;
use super::prune::{self, PrunePlan};
use super::SnapshotManager;
use crate::config::RetentionConfig;
use crate::error::Error;

/// What `cluster down` does when it stops a cluster.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize, Default)]
#[serde(rename_all = "kebab-case")]
pub enum OnDown {
    /// Take a snapshot, publish it, and point `current` at it.
    #[default]
    Snapshot,
    /// Take no snapshot: the management-plane state is intentionally dropped.
    Skip,
}

impl OnDown {
    /// Lower-case name used in configuration and reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Snapshot => "snapshot",
            Self::Skip => "skip",
        }
    }

    /// Whether `cluster down` should capture the cluster.
    #[must_use]
    pub fn snapshots(self) -> bool {
        matches!(self, Self::Snapshot)
    }
}

/// The effective retention policy for one run.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetentionPolicy {
    /// Recent complete snapshots to keep.
    pub keep: usize,
    /// Whether `cluster down` prunes after a successful snapshot.
    pub auto_prune: bool,
    /// Whether `cluster down` snapshots at all.
    pub on_down: OnDown,
}

impl RetentionPolicy {
    /// A policy from its three settings.
    #[must_use]
    pub fn configured(keep: usize, auto_prune: bool, on_down: OnDown) -> Self {
        Self {
            keep,
            auto_prune,
            on_down,
        }
    }

    /// Allow a `--keep` override to replace the configured `keep`.
    ///
    /// Zero is refused here as well as by the planner and by the configuration
    /// validator: a `--keep 0` that reached the planner through a path this
    /// function does not guard must not be able to delete every snapshot.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when `keep` is zero.
    pub fn with_keep_override(self, keep: Option<usize>) -> Result<Self, Error> {
        match keep {
            None => Ok(self),
            Some(0) => Err(Error::Validation(
                "--keep must be greater than zero; use `snapshot delete <id>` to remove a \
                 specific snapshot"
                    .to_string(),
            )),
            Some(keep) => Ok(Self { keep, ..self }),
        }
    }
}

impl From<&RetentionConfig> for RetentionPolicy {
    fn from(config: &RetentionConfig) -> Self {
        Self::configured(config.keep, true, OnDown::default())
    }
}

/// Whether `cluster down` prunes after it snapshots.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum AutoPrune {
    /// Prune with the configured `keep`.
    Configured,
    /// Prune with `keep` from `cluster down --keep`.
    Override(usize),
}

impl AutoPrune {
    /// The plan, or `Ok(None)` when `auto_prune` is off or nothing was
    /// snapshotted.
    ///
    /// `snapshot` is the id `cluster down` published, or `None` when it took no
    /// snapshot (`--no-snapshot`, `on_down: skip`). Nothing is pruned in either
    /// case: pruning without a fresh restore point would run retention against
    /// a store whose newest entry is a snapshot the operator may be about to
    /// restore, and the whole point of pruning after `down` is to make room for
    /// the snapshot that was just taken.
    #[must_use]
    pub fn requested(policy: RetentionPolicy, snapshot: Option<&str>) -> Option<AutoPrune> {
        match (policy.auto_prune, snapshot) {
            (true, Some(_)) => match policy.keep {
                0 => None,
                _ => Some(Self::Configured),
            },
            _ => None,
        }
    }

    /// The `keep` count this override names.
    #[must_use]
    pub fn keep(self, policy: RetentionPolicy) -> usize {
        match self {
            Self::Configured => policy.keep,
            Self::Override(keep) => keep,
        }
    }
}

/// What a retention run did.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RetentionReport {
    /// The cluster whose store was pruned.
    pub cluster: String,
    /// The plan that was computed.
    pub plan: PrunePlan,
    /// The `current` link as it was found.
    pub current: String,
    /// The snapshot that was just taken, when the run follows `cluster down`.
    pub snapshot: Option<String>,
    /// The overlays that were scanned.
    pub overlays_scanned: usize,
}

impl RetentionReport {
    /// Whether anything was removed.
    #[must_use]
    pub fn pruned(&self) -> bool {
        !self.plan.deleted.is_empty()
    }

    /// One operator-facing line describing what retention did.
    #[must_use]
    pub fn summary(&self) -> String {
        let deleted = self.plan.deleted.len();
        let kept = self.plan.kept.len();
        format!(
            "retention kept {kept} snapshot(s) and removed {deleted} ({} reclaimed); current: {}",
            self.plan.reclaimable_bytes, self.current
        )
    }
}

/// Run the retention policy against `manager`.
///
/// The overlays are scanned first, so a snapshot any disk still reads from is
/// pinned before anything is removed. `host_state` is the HostAgent state root:
/// its `vms/` directory holds the live disks that may carry an overlay.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the store is unsafe to prune, `keep` is
/// zero, or the configuration refuses the override, and [`Error::Io`] when the
/// store or a snapshot cannot be read or removed.
pub fn run(
    manager: &SnapshotManager,
    policy: &RetentionPolicy,
    auto: AutoPrune,
    host_state: Option<&Path>,
    snapshot: Option<&str>,
) -> Result<RetentionReport, Error> {
    let keep = auto.keep(*policy);
    if keep == 0 {
        return Err(Error::Validation(
            "retention keep must be greater than zero".to_string(),
        ));
    }
    let now = list::unix_now();
    let (entries, overlays, current) = list::load(manager, host_state, now)?;
    let mut plan = prune::plan(&entries, &overlays, current.id(), keep, false)?;
    prune::blockers(
        &mut plan,
        current.is_dangling().then(|| current.describe()).as_deref(),
        &overlays,
    );
    let plan = prune::apply(manager, plan)?;
    Ok(RetentionReport {
        cluster: manager.cluster().to_string(),
        plan,
        current: current.describe(),
        snapshot: snapshot.map(str::to_string),
        overlays_scanned: overlays.references.len(),
    })
}

/// Plan a prune without executing it, the way `snapshot prune --dry-run` does.
///
/// # Errors
///
/// See [`run`]; the plan may also carry blockers, which the caller reports.
pub fn plan_only(
    manager: &SnapshotManager,
    policy: &RetentionPolicy,
    keep: Option<usize>,
    host_state: Option<&Path>,
) -> Result<RetentionReport, Error> {
    let policy = policy.with_keep_override(keep)?;
    let now = list::unix_now();
    let (entries, overlays, current) = list::load(manager, host_state, now)?;
    let mut plan = prune::plan(&entries, &overlays, current.id(), policy.keep, true)?;
    prune::blockers(
        &mut plan,
        current.is_dangling().then(|| current.describe()).as_deref(),
        &overlays,
    );
    Ok(RetentionReport {
        cluster: manager.cluster().to_string(),
        plan,
        current: current.describe(),
        snapshot: None,
        overlays_scanned: overlays.references.len(),
    })
}

/// Prune the store, honoring `--dry-run` and `--keep`.
///
/// This is the whole of `k8labs snapshot prune`: it scans, plans, and — unless
/// `dry_run` — executes, and it refuses a store it cannot reason about.
///
/// # Errors
///
/// See [`plan_only`] and [`prune::apply`].
pub fn prune(
    manager: &SnapshotManager,
    policy: &RetentionPolicy,
    keep: Option<usize>,
    dry_run: bool,
    host_state: Option<&Path>,
) -> Result<RetentionReport, Error> {
    let mut report = plan_only(manager, policy, keep, host_state)?;
    report.plan.dry_run = dry_run;
    if dry_run {
        return Ok(report);
    }
    report.plan = prune::apply(manager, report.plan.clone())?;
    Ok(report)
}

/// The HostAgent state root from a configuration.
#[must_use]
pub fn host_state(config: &crate::config::Config) -> PathBuf {
    config.global.agent_config_dir.join("state")
}

#[cfg(test)]
mod tests;
