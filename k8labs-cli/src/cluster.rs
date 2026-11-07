//! Implementation of the `k8labs cluster` verbs.
//!
//! The commands are thin: they resolve the paths and tools from the
//! configuration, take the per-cluster advisory lock, and call the orchestrator
//! in [`k8labs_core::cluster`]. Everything that decides what to do — the state
//! detection, the fresh-versus-restore decision, the bootstrap, the addons, and
//! the shutdown gate — lives in the library, so the CLI cannot drift from the
//! behaviour the tests assert.
//!
//! The verbs are synchronous and run on the async runtime's blocking pool: the
//! orchestrator drives `kind`, `kubectl`, and `podman` one after another, and a
//! restore takes minutes.

use std::path::{Path, PathBuf};

use k8labs_core::cluster::state::{self, Facts};
use k8labs_core::cluster::wait::Phase;
use k8labs_core::cluster::{
    ClusterManager, ClusterPaths, DownOptions, RestorePrompt, SystemRunner, UpOptions, UpReport,
};
use k8labs_core::error::Error;
use k8labs_core::locking::ClusterLock;
use serde::Serialize;
use tracing::info;

use crate::cli::{
    AdoptArgs, ClusterCommand, DownArgs, KubeconfigArgs, ListArgs, OutputFormat, RestoreMode,
    ShutdownArgs, StatusArgs, UpArgs,
};
use crate::dispatch::Context;
use crate::progress;

/// Every `cluster` verb.
///
/// # Errors
///
/// Returns the first failing step's error; a verb that is not implemented yet
/// answers [`Error::NotImplemented`].
pub fn run(context: &Context, command: &ClusterCommand, json: bool) -> Result<(), Error> {
    match command {
        ClusterCommand::Up(args) => up(context, args, json),
        ClusterCommand::Down(args) => down(context, args, json),
        ClusterCommand::Shutdown(args) => shutdown(context, args, json),
        ClusterCommand::Status(args) => status(context, args, json),
        ClusterCommand::Kubeconfig(args) => kubeconfig(context, args),
        ClusterCommand::List(args) => list(context, args, json),
        ClusterCommand::Adopt(args) => adopt(context, args),
    }
}

/// The manager for the selected cluster.
///
/// # Errors
///
/// Returns [`Error::Validation`] when an `~` path cannot be expanded.
pub fn manager(context: &Context) -> Result<ClusterManager, Error> {
    let config = context.loaded.config.clone();
    let cluster = context.cluster.clone();
    let entry = config
        .clusters
        .get(&cluster)
        .ok_or_else(|| Error::Validation(format!("cluster {cluster:?} is not configured")))?;
    let addons = context
        .resolve(&entry.manifest)?
        .parent()
        .map(|parent| parent.join("addons"))
        .unwrap_or_else(|| std::path::PathBuf::from("addons"));
    let paths = ClusterPaths {
        config_dir: context
            .loaded
            .path
            .parent()
            .map(Path::to_path_buf)
            .unwrap_or_else(|| context.working_dir.clone()),
        kind_config: context.resolve(&config.management.kind_config)?,
        lock_file: context.resolve(&config.management.lock_file)?,
        cache_root: context.resolve(config.cache_root())?,
        manifest: context.resolve(&entry.manifest)?,
        addons_dir: addons,
        addon_output: PathBuf::from(k8labs_core::cluster::workload::ADDON_OUTPUT),
        require_manifest_cluster_name: entry.capi_name.is_some(),
        workload_kubeconfig: entry
            .kubeconfig
            .as_ref()
            .map(|path| context.resolve(path))
            .transpose()?,
        agent_root: context.resolve(&config.global.agent_config_dir)?,
        snapshot_root: context.resolve(&config.global.snapshot_dir)?,
        lock_dir: context.resolve(&config.global.lock_dir)?,
        network: entry.network.clone(),
        base_image: context.resolve(&config.global.base_image)?,
        firmware: context.resolve(&config.global.firmware)?,
    };
    ClusterManager::new(config, &cluster, paths)
        .map(|manager| manager.with_progress(&progress::reporter()))
}

/// Take the per-cluster advisory lock for `verb`.
///
/// The lock is held for the whole command, so two `cluster up` runs on one
/// cluster cannot interleave their Kind operations. It is keyed on the
/// configured cluster and lives under `global.lock_dir`, so two *different*
/// clusters never block each other.
///
/// # Errors
///
/// Returns [`Error::Locking`] when another process holds the lock.
pub fn lock(manager: &ClusterManager, verb: &str) -> Result<ClusterLock, Error> {
    ClusterLock::try_acquire(&manager.paths.lock_dir, &manager.cluster, verb)
}

/// The report printed by `k8labs cluster up`.
#[derive(Debug, Serialize)]
struct UpSummary {
    cluster: String,
    state: String,
    action: String,
    snapshot: Option<String>,
    snapshot_problem: Option<String>,
    cache: String,
    agent_address: String,
    agent_installed: bool,
    network_setup: bool,
    kind_nodes: Vec<String>,
    host_address: String,
    bootstrapped: bool,
    applied: bool,
    restored: bool,
    rescheduled: Vec<String>,
    reschedule_failures: Vec<String>,
    kubeconfig: Option<String>,
    nodes_ready: bool,
    notes: Vec<String>,
}

impl UpSummary {
    fn new(cluster: &str, report: &UpReport) -> Self {
        let mut notes = report.notes.clone();
        notes.extend(report.restore_lines.iter().cloned());
        notes.extend(
            report
                .reschedule_failures
                .iter()
                .map(|failure| format!("rescheduling a pre-restore pod failed: {failure}")),
        );
        Self {
            cluster: cluster.to_string(),
            state: report.state.display().to_string(),
            action: report.action.display().to_string(),
            snapshot: report.snapshot.clone(),
            snapshot_problem: report.snapshot_problem.clone(),
            cache: report.cache.clone(),
            agent_address: report.agent_address.clone(),
            agent_installed: report.agent_installed,
            network_setup: report.network_setup,
            kind_nodes: report.kind_nodes.clone(),
            host_address: report.host_address.clone(),
            bootstrapped: report.bootstrapped,
            applied: report.applied,
            restored: report.restored,
            rescheduled: report.rescheduled.clone(),
            reschedule_failures: report.reschedule_failures.clone(),
            kubeconfig: report
                .kubeconfig
                .as_ref()
                .map(|path| path.display().to_string()),
            nodes_ready: report.nodes_ready,
            notes,
        }
    }
}

/// `k8labs cluster up`.
///
/// # Errors
///
/// Returns the first failing step's error; nothing is rolled back, and the
/// decision is re-derived on the next run.
fn up(context: &Context, args: &UpArgs, json: bool) -> Result<(), Error> {
    let manager = manager(context)?;
    // The lock is the first thing a mutating verb does, and the first phase an
    // operator sees; a contended lock is what makes the run wait.
    let lock_phase = Phase::Inputs.start(&progress::reporter());
    let _lock = match lock(&manager, "cluster up") {
        Ok(lock) => lock,
        Err(error) => {
            lock_phase.fail(&format!(
                "the cluster lock could not be taken: {}",
                error.report()
            ));
            return Err(error);
        }
    };
    lock_phase.end("cluster lock acquired");
    let options = UpOptions {
        force_fresh: args.force_fresh,
        force: args.force,
        from_snapshot: args.from_snapshot.clone(),
        yes: args.yes,
    };
    let prompt = match args.restore {
        RestoreMode::Prompt if args.yes => RestorePrompt::Assume(true),
        RestoreMode::Prompt => RestorePrompt::Ask,
        RestoreMode::Restore => RestorePrompt::Assume(true),
        RestoreMode::Fresh => RestorePrompt::Assume(false),
    };
    let report = manager.up(&SystemRunner::new(), &options, prompt)?;
    let summary = UpSummary::new(&manager.cluster, &report);
    if json {
        let rendered = serde_json::to_string_pretty(&summary)
            .map_err(|error| Error::Cluster(format!("failed to render cluster up: {error}")))?;
        println!("{rendered}");
        return Ok(());
    }
    println!(
        "cluster {}: {} -> {}",
        summary.cluster, summary.state, summary.action
    );
    if let Some(snapshot) = &summary.snapshot {
        println!("  snapshot: {snapshot}");
    }
    if let Some(problem) = &summary.snapshot_problem {
        println!("  snapshot refused: {problem}");
    }
    if !summary.cache.is_empty() {
        println!("  cache: {}", summary.cache);
    }
    if !summary.agent_address.is_empty() {
        println!(
            "  HostAgent: {} ({})",
            summary.agent_address,
            if summary.agent_installed {
                "installed by this run"
            } else {
                "reused"
            }
        );
    }
    if !summary.kind_nodes.is_empty() {
        println!("  Kind nodes: {}", summary.kind_nodes.join(", "));
    }
    if !summary.host_address.is_empty() {
        println!("  lab host endpoint: {}", summary.host_address);
    }
    if summary.network_setup {
        println!("  workload network: up");
    }
    if summary.bootstrapped {
        println!("  management plane: bootstrapped");
    }
    if summary.applied {
        println!("  workload manifests and addons: applied");
    }
    if summary.restored {
        println!("  restored from the snapshot");
    }
    for command in &summary.rescheduled {
        println!("  rescheduled: {command}");
    }
    if let Some(path) = &summary.kubeconfig {
        println!("  kubeconfig: {path}");
    }
    if summary.nodes_ready {
        println!("  workload nodes: Ready");
    }
    for note in &summary.notes {
        println!("  {note}");
    }
    if matches!(
        report.action,
        k8labs_core::cluster::state::LifecycleAction::None
    ) {
        info!("cluster is already complete");
    }
    Ok(())
}

/// The report printed by `k8labs cluster down`.
#[derive(Debug, Serialize)]
struct DownSummary {
    cluster: String,
    snapshot: Option<String>,
    workload_deleted: bool,
    kind_deleted: bool,
    machines: Vec<String>,
    pruned: Vec<String>,
    notes: Vec<String>,
}

/// `k8labs cluster down`.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the capture fails, in which case nothing is
/// deleted.
fn down(context: &Context, args: &DownArgs, json: bool) -> Result<(), Error> {
    let manager = manager(context)?;
    let reporter = progress::reporter();
    let lock_phase = Phase::Inputs.start(&reporter);
    let _lock = match lock(&manager, "cluster down") {
        Ok(lock) => lock,
        Err(error) => {
            lock_phase.fail(&format!(
                "the cluster lock could not be taken: {}",
                error.report()
            ));
            return Err(error);
        }
    };
    lock_phase.end("cluster lock acquired");
    let snapshot_phase = match (args.no_snapshot, args.management_only) {
        (true, _) => None,
        (false, management_only) => Some((
            Phase::Snapshot.start(&reporter),
            if management_only {
                "snapshotting the management plane"
            } else {
                "snapshotting the cluster"
            },
        )),
    };
    if let Some((phase, text)) = &snapshot_phase {
        phase.step(text);
    }
    let _ = args.yes;
    let facts = state::DownFacts {
        kind_present: k8labs_core::cluster::kind::cluster_exists(
            &SystemRunner::new(),
            &manager.tools,
        )?,
        workload_applied: true,
        clone_complete: false,
    };
    let action = state::decide_down(
        &facts,
        &DownOptions {
            management_only: args.management_only,
            no_snapshot: args.no_snapshot,
        },
    );
    let keep = args.keep.or_else(|| {
        manager
            .cluster_config()
            .ok()
            .map(|entry| entry.retention.keep)
    });
    let report = match manager.down(&SystemRunner::new(), action, keep) {
        Ok(report) => {
            match (snapshot_phase, &report.snapshot) {
                (Some((phase, _)), Some(snapshot)) => {
                    phase.end(&format!("snapshot {snapshot} captured"));
                }
                (Some((phase, _)), None) => {
                    phase.end("no snapshot was taken");
                }
                (None, _) => {}
            }
            report
        }
        Err(error) => {
            if let Some((phase, _)) = snapshot_phase {
                phase.fail(&format!("cluster down failed: {}", error.report()));
            }
            return Err(error);
        }
    };
    let summary = DownSummary {
        cluster: manager.cluster.clone(),
        snapshot: report.snapshot.clone(),
        workload_deleted: report.workload_deleted,
        kind_deleted: report.kind_deleted,
        machines: report.machines.clone(),
        pruned: report.pruned.clone(),
        notes: report.notes.clone(),
    };
    if json {
        let rendered = serde_json::to_string_pretty(&summary)
            .map_err(|error| Error::Cluster(format!("failed to render cluster down: {error}")))?;
        println!("{rendered}");
        return Ok(());
    }
    match &summary.snapshot {
        Some(snapshot) => println!("snapshot {snapshot} captured for {}", summary.cluster),
        None => println!("no snapshot taken for {}", summary.cluster),
    }
    if summary.workload_deleted {
        println!("  workload cluster deleted; its VMs are reclaimed");
    }
    if summary.kind_deleted {
        println!("  Kind management plane deleted; `cluster up` recreates it from the snapshot");
    }
    if !summary.pruned.is_empty() {
        println!("  pruned {} snapshot(s)", summary.pruned.len());
    }
    for note in &summary.notes {
        println!("  {note}");
    }
    Ok(())
}

/// The report printed by `k8labs cluster shutdown`.
#[derive(Debug, Serialize)]
struct ShutdownSummary {
    cluster: String,
    confirmed: bool,
    workload_deleted: bool,
    kind_deleted: bool,
    snapshots: Vec<String>,
    steps: Vec<String>,
}

/// `k8labs cluster shutdown`.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the operator did not confirm, so a script
/// can tell "nothing was done" from success.
fn shutdown(context: &Context, args: &ShutdownArgs, json: bool) -> Result<(), Error> {
    let manager = manager(context)?;
    let _lock = lock(&manager, "cluster shutdown")?;
    let confirmed = args.force || args.yes;
    let report = manager.shutdown_answering(&SystemRunner::new(), confirmed, |ids| {
        confirm_shutdown(&manager.cluster, &manager.tools.management, ids)
    })?;
    let summary = ShutdownSummary {
        cluster: manager.cluster.clone(),
        confirmed: report.confirmed,
        workload_deleted: report.workload_deleted,
        kind_deleted: report.kind_deleted,
        snapshots: report.snapshots.clone(),
        steps: report.steps.clone(),
    };
    if json {
        let rendered = serde_json::to_string_pretty(&summary).map_err(|error| {
            Error::Cluster(format!("failed to render cluster shutdown: {error}"))
        })?;
        println!("{rendered}");
    } else {
        for step in &summary.steps {
            println!("{step}");
        }
    }
    if summary.confirmed {
        Ok(())
    } else {
        Err(Error::Cluster(
            "shutdown was not confirmed; nothing was changed (pass --force to skip the prompt)"
                .to_string(),
        ))
    }
}

/// Ask whether the cluster and every snapshot may be deleted.
fn confirm_shutdown(cluster: &str, kind: &str, snapshots: &[String]) -> bool {
    use std::io::Write as _;
    println!(
        "delete cluster {cluster}, the Kind cluster {kind}, and {} snapshot(s)?",
        snapshots.len()
    );
    for snapshot in snapshots {
        println!("  - {snapshot}");
    }
    print!("this cannot be undone; continue? [y/N] ");
    if std::io::stdout().flush().is_err() {
        return false;
    }
    let mut answer = String::new();
    match std::io::stdin().read_line(&mut answer) {
        Ok(0) | Err(_) => false,
        Ok(_) => matches!(answer.trim().to_ascii_lowercase().as_str(), "y" | "yes"),
    }
}

/// The report printed by `k8labs cluster status`.
#[derive(Debug, Serialize)]
struct StatusSummary {
    cluster: String,
    context: String,
    state: String,
    facts: Facts,
    snapshots: Vec<String>,
    current: Option<String>,
    #[serde(skip_serializing_if = "Option::is_none")]
    nodes: Option<String>,
}

/// `k8labs cluster status`.
///
/// Status is read-only, so it takes no lock: an operator watching a bring-up
/// must be able to run it while `cluster up` holds the cluster, which is
/// exactly when the report matters.
///
/// # Errors
///
/// Returns [`Error::Exec`] when a probe cannot run and [`Error::Snapshot`] when
/// the store cannot be read.
fn status(context: &Context, args: &StatusArgs, json: bool) -> Result<(), Error> {
    let manager = manager(context)?;
    let facts = manager.detect(&SystemRunner::new())?;
    let store = manager.snapshots()?;
    store.recover()?;
    let mut nodes = None;
    let kubeconfig = manager
        .paths
        .workload_kubeconfig
        .as_ref()
        .filter(|path| path.is_file());
    if args.nodes {
        if let Some(path) = kubeconfig {
            let spec = k8labs_core::cluster::workload::kubectl_kubeconfig_spec(
                &manager.tools.kubectl,
                path,
                &["get", "nodes"],
            );
            if let Ok(listing) = k8labs_core::cluster::CommandRunner::run(
                &SystemRunner::new(),
                &spec,
                None,
                &manager.tools.exec_options(),
            ) {
                nodes = Some(listing.trim().to_string());
            }
        }
    }
    let summary = StatusSummary {
        cluster: manager.cluster.clone(),
        context: manager.tools.context.clone(),
        state: k8labs_core::cluster::state::ClusterState::classify(&facts)
            .display()
            .to_string(),
        facts,
        snapshots: store.ids()?,
        current: store.current_id(),
        nodes,
    };
    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    if wants_json {
        let rendered = serde_json::to_string_pretty(&summary)
            .map_err(|error| Error::Cluster(format!("failed to render cluster status: {error}")))?;
        println!("{rendered}");
        return Ok(());
    }
    println!("cluster {}: {}", summary.cluster, summary.state);
    println!("  context: {}", summary.context);
    println!(
        "  Kind cluster: {}",
        if summary.facts.kind_present {
            "present"
        } else {
            "absent"
        }
    );
    println!(
        "  management apiserver: {}",
        if summary.facts.api_reachable {
            "reachable"
        } else {
            "unreachable"
        }
    );
    println!(
        "  CAPI controllers: {}",
        if summary.facts.capi_ready {
            "ready"
        } else {
            "not ready"
        }
    );
    println!(
        "  workload cluster: {}",
        if summary.facts.workload_applied {
            "applied"
        } else {
            "not applied"
        }
    );
    println!(
        "  workload nodes: {}/{} Ready",
        summary.facts.nodes_ready, summary.facts.nodes_expected
    );
    match (&summary.current, summary.snapshots.len()) {
        (Some(current), count) => println!("  snapshots: {count} ({current} is current)"),
        (None, 0) => println!("  snapshots: none"),
        (None, count) => println!("  snapshots: {count} (no current link)"),
    }
    if let Some(nodes) = &summary.nodes {
        println!("{nodes}");
    }
    Ok(())
}

/// `k8labs cluster kubeconfig`.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the workload kubeconfig Secret is missing
/// and [`Error::Io`] when it cannot be written.
fn kubeconfig(context: &Context, args: &KubeconfigArgs) -> Result<(), Error> {
    let mut manager = manager(context)?;
    if let Some(path) = &args.path {
        manager.paths.workload_kubeconfig = Some(context.resolve(path)?);
    }
    let _lock = lock(&manager, "cluster kubeconfig")?;
    let report = manager.write_kubeconfig(&SystemRunner::new())?;
    if args.stdout {
        print!("{}", report.kubeconfig);
        return Ok(());
    }
    match report.path {
        Some(path) => {
            println!("workload kubeconfig written to {}", path.display());
            Ok(())
        }
        None => Err(Error::Cluster(
            "no clusters.*.kubeconfig is configured; pass --path or --stdout".to_string(),
        )),
    }
}

/// The report printed by `k8labs cluster list`.
#[derive(Debug, Serialize)]
struct ListEntry {
    name: String,
    default: bool,
    namespace: String,
    capi_name: String,
    kubernetes_version: String,
    workers: usize,
    manifest: String,
}

/// `k8labs cluster list`.
///
/// # Errors
///
/// Returns [`Error::Validation`] when a configured path cannot be expanded.
fn list(context: &Context, args: &ListArgs, json: bool) -> Result<(), Error> {
    let config = &context.loaded.config;
    let mut entries = Vec::new();
    for (name, entry) in &config.clusters {
        entries.push(ListEntry {
            name: name.clone(),
            default: config.default_cluster.as_deref() == Some(name.as_str()),
            namespace: entry.namespace.clone(),
            capi_name: entry.capi_name(name).to_string(),
            kubernetes_version: entry.kubernetes_version.clone(),
            workers: entry
                .workers
                .iter()
                .map(|worker| worker.replicas as usize)
                .sum(),
            manifest: context.resolve(&entry.manifest)?.display().to_string(),
        });
    }
    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    if wants_json {
        let rendered = serde_json::to_string_pretty(&entries)
            .map_err(|error| Error::Cluster(format!("failed to render cluster list: {error}")))?;
        println!("{rendered}");
        return Ok(());
    }
    println!("{} cluster(s) configured:", entries.len());
    for entry in &entries {
        println!(
            "  {}{} ({}/{}) kubernetes {} workers {}",
            if entry.default { "* " } else { "  " },
            entry.name,
            entry.namespace,
            entry.capi_name,
            entry.kubernetes_version,
            entry.workers
        );
        println!("      manifest: {}", entry.manifest);
    }
    println!("* marks default_cluster");
    Ok(())
}

/// `k8labs cluster adopt`.
///
/// Adoption is not implemented: taking ownership of a cluster created outside
/// k8labs needs an ownership marker the management plane does not carry yet, and
/// a half-implemented takeover that silently overwrites another tool's cluster
/// is worse than none.
///
/// # Errors
///
/// Always returns [`Error::NotImplemented`].
fn adopt(_context: &Context, args: &AdoptArgs) -> Result<(), Error> {
    Err(Error::Cluster(format!(
        "`cluster adopt {}` is not implemented: taking ownership of a cluster created outside \
         k8labs needs an ownership record the management plane does not carry yet",
        args.name
    )))
}

#[cfg(test)]
mod tests {
    use std::path::PathBuf;

    use super::*;

    #[test]
    fn up_summary_renders_the_decision_as_json() {
        let report = UpReport {
            state: k8labs_core::cluster::state::ClusterState::Absent,
            action: k8labs_core::cluster::state::LifecycleAction::Fresh,
            cache: "/cache/locks/abc".to_string(),
            agent_address: "10.89.0.2".to_string(),
            ..UpReport::default()
        };
        let summary = UpSummary::new("k8labs", &report);
        let rendered = serde_json::to_string(&summary).expect("renders");
        assert!(rendered.contains("\"state\":\"absent\""), "{rendered}");
        assert!(rendered.contains("\"action\":\"fresh\""), "{rendered}");
        assert!(rendered.contains("\"nodes_ready\":false"), "{rendered}");
    }

    #[test]
    fn up_summary_merges_the_restore_lines_into_the_notes() {
        let report = UpReport {
            action: k8labs_core::cluster::state::LifecycleAction::Restore {
                snapshot: "2026-11-02T21-12-29Z".to_string(),
            },
            restored: true,
            restore_lines: vec!["installed the archived PKI".to_string()],
            reschedule_failures: vec!["delete pods: failed".to_string()],
            ..UpReport::default()
        };
        let summary = UpSummary::new("k8labs", &report);
        assert!(summary
            .notes
            .iter()
            .any(|note| note.contains("archived PKI")));
        assert!(summary
            .notes
            .iter()
            .any(|note| note.contains("rescheduling a pre-restore pod failed")));
        assert_eq!(summary.action, "restore");
    }

    #[test]
    fn describe_names_the_context() {
        let config = k8labs_core::config::Config::from_yaml_str(
            "\
schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
",
        )
        .expect("configuration");
        let paths = ClusterPaths {
            config_dir: PathBuf::from("."),
            kind_config: PathBuf::from("kind.yaml"),
            lock_file: PathBuf::from("versions.lock.yaml"),
            cache_root: PathBuf::from("cache"),
            manifest: PathBuf::from("capi/cluster.yaml"),
            addons_dir: PathBuf::from("capi/addons"),
            addon_output: PathBuf::from("build/capi-addons"),
            require_manifest_cluster_name: false,
            workload_kubeconfig: None,
            agent_root: PathBuf::from("/tmp/agent"),
            snapshot_root: PathBuf::from("/tmp/snapshots"),
            lock_dir: PathBuf::from("/tmp/locks"),
            network: k8labs_core::config::NetworkConfig::default(),
            base_image: PathBuf::from("build/base.qcow2"),
            firmware: PathBuf::from("build/CLOUDHV.fd"),
        };
        let manager = ClusterManager::new(config, "k8labs", paths).expect("manager");
        assert_eq!(manager.cluster, "k8labs");
        assert_eq!(manager.tools.context, "kind-k8labs-mgmt");
        assert_eq!(manager.paths.snapshot_root, PathBuf::from("/tmp/snapshots"));
    }
}
