//! Implementation of `k8labs snapshot list|prune|delete|verify|restore`.
//!
//! The commands are thin: they resolve the snapshot store and the four host
//! tools from the configuration, then call [`k8labs_core::snapshot`]. Every
//! rule that matters — the directory layout, the atomic `current` replacement,
//! journal completion, rollback, integrity checks, retention, overlay pinning,
//! and the refusal to pretend a recreated Kind cluster is a restore — lives in
//! the library, so `cluster down` and `cluster up` take exactly this code path.
//!
//! Crash recovery runs before every verb that reads or writes the store, so a
//! run interrupted by a crash cannot wedge the next one; `prune` is the one
//! exception, because recovery would silently remove a dangling `current` link
//! that prune has to refuse on.

use k8labs_core::error::Error;
use k8labs_core::snapshot::create::{SnapshotTools, SystemRunner};
use k8labs_core::snapshot::list::{self, ListEntry};
use k8labs_core::snapshot::restore::{RestoreOptions, RestorePath};
use k8labs_core::snapshot::retention::{self, RetentionReport};
use k8labs_core::snapshot::{SnapshotManager, SnapshotSummary};
use serde::Serialize;
use tracing::{debug, info};

use crate::cli::{
    OutputFormat, RestorePathArg, SnapshotDeleteArgs, SnapshotListArgs, SnapshotPruneArgs,
    SnapshotRestoreArgs, SnapshotVerifyArgs,
};
use crate::dispatch::Context;

/// The report printed by `k8labs snapshot list` (also the `--json` shape).
#[derive(Debug, Serialize)]
struct ListReport {
    cluster: String,
    current: Option<String>,
    current_link: String,
    snapshots: Vec<SnapshotSummary>,
    /// The same snapshots with age, integrity, and overlay pins.
    entries: Vec<ListEntry>,
    /// Overlay disks whose base is not a published snapshot.
    dangling_overlays: Vec<String>,
    /// Overlay files that could not be read.
    overlay_problems: Vec<String>,
}

/// The report printed by `k8labs snapshot delete`.
#[derive(Debug, Serialize)]
struct DeleteReport {
    cluster: String,
    snapshot: String,
    deleted: bool,
}

/// The report printed by `k8labs snapshot verify`.
#[derive(Debug, Serialize)]
struct VerifyLine {
    snapshot: String,
    ok: bool,
    verified: bool,
    problems: Vec<String>,
}

/// The store for the selected cluster.
///
/// # Errors
///
/// Returns [`Error::Validation`] when the snapshot directory cannot be
/// expanded.
pub fn manager(context: &Context) -> Result<SnapshotManager, Error> {
    let manager = SnapshotManager::from_config(
        &context.loaded.config,
        &context.cluster,
        &context.working_dir,
    )?;
    debug!(
        cluster = manager.cluster(),
        root = %manager.root().display(),
        "snapshot store selected"
    );
    Ok(manager)
}

/// The retention policy the configuration names for the selected cluster, with
/// `--keep` applied.
///
/// The `snapshots` block is host-wide; the older per-cluster `retention` block
/// still wins when it says something other than the default, so an operator who
/// tuned one cluster keeps that tuning.
///
/// # Errors
///
/// Returns [`Error::Validation`] when the cluster is not configured or `keep`
/// is zero.
pub fn retention_policy(
    context: &Context,
    keep: Option<usize>,
) -> Result<k8labs_core::snapshot::RetentionPolicy, Error> {
    let config = &context.loaded.config;
    let entry = config.clusters.get(&context.cluster).ok_or_else(|| {
        Error::Validation(format!("cluster {:?} is not configured", context.cluster))
    })?;
    let mut policy = config.snapshots.policy();
    if entry.retention.keep != k8labs_core::config::RetentionConfig::default().keep {
        policy.keep = entry.retention.keep;
    }
    policy.with_keep_override(keep)
}

/// The four host tools with the node container discovered.
///
/// The Podman provider names the node after the Pod IP, so the container is
/// asked for by `kind` instead of assumed.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `kind get nodes` fails.
pub fn tools(context: &Context) -> Result<SnapshotTools, Error> {
    let config = &context.loaded.config;
    let runner = SystemRunner::new();
    let mut tools = SnapshotTools::new(
        &config.global.tools.podman,
        &config.global.tools.kubectl,
        &config.global.tools.kind,
        &config.management.context(),
    )
    .with_timeout(config.global.timeouts.tool());
    tools.discover_node(&runner)?;
    Ok(tools)
}

/// The HostAgent state root the configured path names and the working
/// directory anchors.
fn host_state(context: &Context) -> Option<std::path::PathBuf> {
    context
        .resolve(&context.loaded.config.global.agent_config_dir)
        .ok()
        .map(|root| root.join("state"))
}

/// `k8labs snapshot list`.
///
/// Every entry shows its size, its age, the snapshot `current` names, whether
/// it verifies, and whether an overlay disk pins it. A dangling `current` link
/// is reported on its own line instead of being mistaken for "no current
/// snapshot".
///
/// # Errors
///
/// Returns [`Error::Io`] when the store cannot be read.
pub fn list(context: &Context, args: &SnapshotListArgs, json: bool) -> Result<(), Error> {
    let manager = manager(context)?;
    // The link is inspected before recovery runs: recovery repairs a dangling
    // `current` by removing it, and an operator asking for `snapshot list` has
    // to see that the link was dangling rather than find it silently gone.
    let before_recovery = list::resolve_current(&manager)?;
    manager.recover()?;
    let (entries, overlays, current) =
        list::load(&manager, host_state(context).as_deref(), list::unix_now())?;
    let current_link = if before_recovery.is_dangling() {
        format!("{} (removed by crash recovery)", before_recovery.describe())
    } else {
        current.describe()
    };
    let report = ListReport {
        cluster: manager.cluster().to_string(),
        current: current.id().map(str::to_string),
        current_link,
        snapshots: entries.iter().map(SnapshotSummary::from).collect(),
        entries,
        dangling_overlays: overlays
            .dangling
            .iter()
            .map(|reference| {
                format!(
                    "{} -> {} (no published snapshot)",
                    reference.overlay.display(),
                    reference.backing
                )
            })
            .collect(),
        overlay_problems: overlays
            .problems
            .iter()
            .map(|problem| format!("{}: {}", problem.path.display(), problem.detail))
            .collect(),
    };
    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    if wants_json {
        println!("{}", render(&report)?);
        return Ok(());
    }
    if report.entries.is_empty() {
        println!(
            "no snapshots for {} under {}",
            report.cluster,
            manager.root().display()
        );
        if before_recovery.is_dangling() || current.is_dangling() {
            println!("  warning: {}", report.current_link);
        }
        return Ok(());
    }
    println!(
        "{} snapshot(s) for {} under {}",
        report.entries.len(),
        report.cluster,
        manager.root().display()
    );
    println!(
        "    {:<21}  {:<18}  {:>10}  {:>10}  NOTES",
        "SNAPSHOT", "STATUS", "SIZE", "AGE"
    );
    for entry in &report.entries {
        let mut notes: Vec<String> = Vec::new();
        if entry.current {
            notes.push("current".to_string());
        }
        if entry.pinned() {
            notes.push(format!("pinned by {} overlay(s)", entry.pinned_by.len()));
        }
        if !entry.journal_complete {
            notes.push(
                entry
                    .journal_phase
                    .as_deref()
                    .map_or("journal unreadable".to_string(), |phase| {
                        format!("journal {phase}")
                    }),
            );
        }
        println!(
            "  {} {:<21}  {:<18}  {:>10}  {:>10}  {}",
            if entry.current { "*" } else { " " },
            entry.id,
            entry.status_label(),
            entry.size(),
            entry.age(),
            notes.join(", ")
        );
        for problem in &entry.problems {
            println!("        - {problem}");
        }
    }
    println!("* marks the restore point `current` names");
    println!("  {}", report.current_link);
    for problem in report
        .dangling_overlays
        .iter()
        .chain(&report.overlay_problems)
    {
        println!("  warning: overlay {problem}");
    }
    Ok(())
}

/// `k8labs snapshot prune`.
///
/// `--keep N` overrides the configured retention for this run. `--dry-run`
/// computes the same plan and reports what would be deleted and the bytes it
/// would reclaim, without removing anything. A dangling `current` link, or an
/// overlay that cannot be read, blocks the run: retention cannot know which
/// snapshot is protected, so it refuses rather than guess.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the store is unsafe to prune and
/// [`Error::Io`] when a snapshot cannot be removed.
pub fn prune(context: &Context, args: &SnapshotPruneArgs, json: bool) -> Result<(), Error> {
    let manager = manager(context)?;
    let policy = retention_policy(context, args.keep)?;
    let dry_run = args.dry_run || crate::dispatch::global_dry_run();
    let report = retention::prune(
        &manager,
        &policy,
        args.keep,
        dry_run,
        host_state(context).as_deref(),
    )?;
    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    if wants_json {
        println!("{}", render(&report)?);
    } else {
        print_prune(&report);
    }
    if !report.plan.is_safe() {
        return Err(Error::Snapshot(format!(
            "refusing to prune {}: {}",
            report.cluster,
            report.plan.blockers.join("; ")
        )));
    }
    Ok(())
}

/// `k8labs snapshot delete`.
///
/// A snapshot that `current` names is refused. A snapshot an overlay disk uses
/// as a backing file is refused too unless `--force` says the overlay is known
/// to be disposable: the overlay holds only the extents written since the
/// snapshot, so deleting the base corrupts the VM that runs on it.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the snapshot is `current`, pinned, or
/// missing, and [`Error::Io`] when removal fails.
pub fn delete(context: &Context, args: &SnapshotDeleteArgs, json: bool) -> Result<(), Error> {
    let _ = args.yes;
    let manager = manager(context)?;
    manager.recover()?;
    // `--force` is the documented way past an overlay pin. It is never a way
    // past `current`, which the manager refuses on its own.
    let result = if args.force {
        let layout = manager.layout();
        let directory = layout.snapshot_dir(&args.snapshot);
        if manager.current_id().as_deref() == Some(args.snapshot.as_str()) {
            return Err(Error::Snapshot(format!(
                "refusing to delete snapshot {}: it is the current restore point; \
                 move `current` to another snapshot first",
                args.snapshot
            )));
        }
        if !directory.is_dir() {
            return Err(Error::Snapshot(format!(
                "snapshot {} does not exist",
                args.snapshot
            )));
        }
        k8labs_core::snapshot::remove_tree(&directory)
            .and_then(|()| k8labs_core::snapshot::fsync_dir(&layout.snapshots))
    } else {
        manager.delete(&args.snapshot)
    };
    result.map_err(|error| match error {
        Error::Snapshot(detail) if detail.contains("backing file") && !args.force => {
            Error::Snapshot(format!(
                "{detail}; pass --force only when the overlay is known to be disposable"
            ))
        }
        other => other,
    })?;
    let report = DeleteReport {
        cluster: manager.cluster().to_string(),
        snapshot: args.snapshot.clone(),
        deleted: true,
    };
    if json {
        println!("{}", render(&report)?);
    } else {
        println!(
            "deleted snapshot {} for {}",
            report.snapshot, report.cluster
        );
    }
    Ok(())
}

/// `k8labs snapshot verify`.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when any snapshot fails verification.
pub fn verify(context: &Context, args: &SnapshotVerifyArgs, json: bool) -> Result<(), Error> {
    let manager = manager(context)?;
    manager.recover()?;
    let reports = manager.verify(args.snapshot.as_deref())?;
    let lines: Vec<VerifyLine> = reports
        .iter()
        .map(|report| VerifyLine {
            snapshot: report.snapshot.clone(),
            ok: report.verified,
            verified: report.verified,
            problems: report.problems.clone(),
        })
        .collect();
    if json {
        println!("{}", render(&lines)?);
    } else {
        for line in &lines {
            println!(
                "{}: {}",
                line.snapshot,
                if line.ok { "verified" } else { "DAMAGED" }
            );
            for problem in &line.problems {
                println!("  - {problem}");
            }
        }
    }
    let damaged: Vec<String> = lines
        .iter()
        .filter(|line| !line.ok)
        .map(|line| line.snapshot.clone())
        .collect();
    if damaged.is_empty() {
        info!(count = lines.len(), "every snapshot verified");
        Ok(())
    } else {
        Err(Error::Snapshot(format!(
            "{} damaged snapshot(s): {}",
            damaged.len(),
            damaged.join(", ")
        )))
    }
}

/// `k8labs snapshot restore`.
///
/// `--path check` never needs a running cluster, so it discovers no node
/// container; `--path kind-recreate` and `--path etcd` operate on the Kind node
/// that exists now.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the snapshot is missing or fails
/// verification, when a snapshot written without the Kind PKI archive is asked
/// to restore into a recreated cluster (see
/// [`k8labs_core::snapshot::restore::KIND_RECREATE_LIMITATION`]), and
/// [`Error::Exec`] when a tool fails.
pub fn restore_command(
    context: &Context,
    args: &SnapshotRestoreArgs,
    json: bool,
) -> Result<(), Error> {
    let _ = args.yes;
    let manager = manager(context)?;
    manager.recover()?;
    let tools = match args.path {
        RestorePathArg::Etcd | RestorePathArg::KindRecreate => tools(context)?,
        RestorePathArg::Check => {
            let config = &context.loaded.config;
            SnapshotTools::new(
                &config.global.tools.podman,
                &config.global.tools.kubectl,
                &config.global.tools.kind,
                &config.management.context(),
            )
        }
    };
    let report = manager.restore(
        args.snapshot.as_deref(),
        &RestoreOptions {
            path: match args.path {
                RestorePathArg::Etcd => RestorePath::Etcd,
                RestorePathArg::Check => RestorePath::Check,
                RestorePathArg::KindRecreate => RestorePath::KindRecreate,
            },
            kind_ready_timeout: context.loaded.config.global.timeouts.kind_ready,
        },
        &SystemRunner::new(),
        &tools,
    )?;
    if json {
        println!("{}", render(&report)?);
    } else {
        println!("restored snapshot {} via {}", report.snapshot, report.path);
        for line in &report.lines {
            println!("  {line}");
        }
    }
    Ok(())
}

/// Render a value as pretty JSON.
fn render<T: Serialize>(value: &T) -> Result<String, Error> {
    serde_json::to_string_pretty(value)
        .map_err(|error| Error::Snapshot(format!("failed to render report: {error}")))
}

/// Print a retention report the way `snapshot prune` does.
fn print_prune(report: &RetentionReport) {
    let plan = &report.plan;
    let verb = if plan.dry_run { "would keep" } else { "kept" };
    println!(
        "{verb} {} recent snapshot(s) of {} ({}; {} overlay reference(s) scanned)",
        plan.keep, report.cluster, report.current, report.overlays_scanned
    );
    if plan.deleted.is_empty() {
        println!("  nothing to delete");
    } else {
        let verb = if plan.dry_run {
            "would delete"
        } else {
            "deleted"
        };
        println!(
            "  {verb} {} snapshot(s), {} reclaimable",
            plan.deleted.len(),
            list::render_size(plan.reclaimable_bytes)
        );
        for entry in &plan.deleted {
            println!("    {}  {}", entry.id, list::render_size(entry.size_bytes));
        }
    }
    for entry in &plan.kept {
        let mut suffix = String::new();
        if !entry.pinned_by.is_empty() {
            suffix.push_str(&format!("; pinned by {}", entry.pinned_by.join(", ")));
        }
        if !entry.problems.is_empty() {
            suffix.push_str(&format!("; {}", entry.problems.join("; ")));
        }
        println!("  keep {} ({}){suffix}", entry.id, entry.reason.display());
    }
    for blocker in &plan.blockers {
        println!("  blocked: {blocker}");
    }
    for note in &plan.notes {
        println!("  note: {note}");
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn sizes_render_with_binary_units() {
        assert_eq!(list::render_size(0), "0 B");
        assert_eq!(list::render_size(512), "512 B");
        assert_eq!(list::render_size(1024), "1.0 KiB");
        assert_eq!(list::render_size(1_572_864), "1.5 MiB");
        assert_eq!(list::render_size(2 * 1024 * 1024 * 1024), "2.0 GiB");
    }
}
