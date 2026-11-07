//! Cluster lifecycle: `cluster up`, `cluster down`, `cluster shutdown`, and the
//! read-only verbs around them.
//!
//! The lifecycle is a state machine over three observable facts:
//!
//! - **the Kind management plane** exists and its apiserver answers;
//! - **the Cluster API objects** are bootstrapped in it (the five CRDs the
//!   provider installs are `Established` and the manager Deployment rolls out);
//! - **the workload cluster** is applied and its nodes are `Ready`.
//!
//! [`state`] turns those facts, as reported by an injectable
//! [`state::ClusterProbe`], into a [`state::ClusterState`], and
//! [`state::decide`] turns that state plus the operator's flags into a
//! [`state::LifecycleAction`]. That decision is a pure function over plain
//! data: nothing in it reads the host, so every branch is unit-testable.
//!
//! ```text
//! cluster up ──┬─ absent ──────────────► fresh   (kind create, bootstrap, apply)
//!              ├─ kind-up ─────────────► repair  (bootstrap and apply in place)
//!              ├─ workload-up ─────────► apply   (apply manifests and addons)
//!              ├─ snapshot ─────────────► restore (recreate Kind from the snapshot)
//!              └─ complete ─────────────► none / recreate with --force
//!
//! cluster down     ─► snapshot, stop VMs, (optionally) delete Kind
//! cluster shutdown ─► stop everything, delete every snapshot
//! ```
//!
//! The restore is [`snapshot::restore::RestorePath::KindRecreate`]: the
//! snapshot carries the Kind control-plane PKI (`kind-pki.tar`), so the
//! recreated node serves the restored keyspace with the identity it was
//! written under. That combination is the procedure verified on this host in
//! `test-results/etcd-snapshot-manual-test.md` and
//! `docs/etcd-restore-procedure.md`.
//!
//! The commands run synchronously through a [`CommandRunner`], so the whole
//! sequence is asserted in tests against recorded argv while a production run
//! executes the same argv on the host.

pub mod addons;
pub mod bootstrap;
pub mod diagnose;
pub mod down;
pub mod fresh;
pub mod inventory;
pub mod kind;
pub mod restore;
pub mod shutdown;
pub mod state;
pub mod wait;
pub mod workload;

use std::path::{Path, PathBuf};
use std::time::Duration;

use tracing::debug;

use crate::config::Config;
use crate::error::Error;
use crate::exec::{CommandSpec, ExecOptions, MockRecorder};
use crate::progress::Reporter;

use fresh::InputReport;
use state::{
    ClusterState, Facts, LifecycleAction, RestoreRequest, ShellProbe, SnapshotAvailability,
};

/// Kubernetes context Kind exports for the management plane.
///
/// This mirrors [`crate::config::ManagementConfig::context`]; it is repeated
/// here because every [`ClusterTools`] default needs it before a configuration
/// has been read.
pub const MANAGEMENT_CONTEXT_PREFIX: &str = "kind-";

/// Runs the external tools the lifecycle drives.
///
/// Every method receives a fully rendered [`CommandSpec`], so a test double can
/// record the exact sequence while [`SystemRunner`] executes it for real.
/// Standard input carries the manifests `kubectl apply -f -` consumes, so the
/// `stdin` argument is part of the contract rather than an option.
pub trait CommandRunner {
    /// Run `spec`, feeding `stdin` when it is `Some`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when the tool is missing, times out, or exits
    /// non-zero.
    fn run(
        &self,
        spec: &CommandSpec,
        stdin: Option<&str>,
        options: &ExecOptions,
    ) -> Result<String, Error>;

    /// Copy `source` to `destination` with a reflink where the filesystem
    /// supports it, reporting which mode the copy ended up using.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when `cp` fails.
    fn copy_reflink(
        &self,
        source: &Path,
        destination: &Path,
    ) -> Result<crate::snapshot::CopyMode, Error>;
}

/// A [`CommandRunner`] that executes the tools on the host.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SystemRunner {
    /// Values redacted from logged command lines.
    pub secrets: Vec<String>,
}

impl SystemRunner {
    /// A runner with no extra secrets.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }
}

impl CommandRunner for SystemRunner {
    fn run(
        &self,
        spec: &CommandSpec,
        stdin: Option<&str>,
        options: &ExecOptions,
    ) -> Result<String, Error> {
        let options = match stdin {
            Some(text) => options.clone().with_stdin(text),
            None => options.clone(),
        };
        crate::snapshot::create::CommandRunner::run(
            &crate::snapshot::create::SystemRunner {
                secrets: self.secrets.clone(),
            },
            spec,
            &options,
        )
    }

    fn copy_reflink(
        &self,
        source: &Path,
        destination: &Path,
    ) -> Result<crate::snapshot::CopyMode, Error> {
        crate::snapshot::create::SystemRunner::copy_with_mode(source, destination)
    }
}

/// A [`CommandRunner`] that records every invocation and answers from a script.
///
/// The answers — standard output, failures, and copies — are keyed by the
/// command line, exactly as [`crate::snapshot::create::RecordingRunner`] does
/// for the snapshot pipeline.
#[derive(Debug, Clone)]
pub struct RecordingRunner {
    recorder: std::rc::Rc<std::cell::RefCell<MockRecorder>>,
    stdout: std::collections::BTreeMap<String, String>,
    failing: std::collections::BTreeMap<String, String>,
    stdin: std::rc::Rc<std::cell::RefCell<Vec<String>>>,
    copy_mode: crate::snapshot::CopyMode,
    copies: std::rc::Rc<std::cell::RefCell<Vec<(PathBuf, PathBuf)>>>,
}

impl Default for RecordingRunner {
    fn default() -> Self {
        Self::new()
    }
}

impl RecordingRunner {
    /// A runner that answers every invocation with empty output.
    #[must_use]
    pub fn new() -> Self {
        Self {
            recorder: std::rc::Rc::default(),
            stdout: std::collections::BTreeMap::new(),
            failing: std::collections::BTreeMap::new(),
            stdin: std::rc::Rc::default(),
            copy_mode: crate::snapshot::CopyMode::Reflink,
            copies: std::rc::Rc::default(),
        }
    }

    /// Answer every invocation whose joined argv contains `key` with `stdout`.
    #[must_use]
    pub fn with_stdout(mut self, key: impl Into<String>, stdout: impl Into<String>) -> Self {
        self.stdout.insert(key.into(), stdout.into());
        self
    }

    /// Fail every invocation whose joined argv contains `key`.
    #[must_use]
    pub fn failing(mut self, key: impl Into<String>, reason: impl Into<String>) -> Self {
        self.failing.insert(key.into(), reason.into());
        self
    }

    /// Record every standard input the run was given.
    #[must_use]
    pub fn stdin(&self) -> Vec<String> {
        self.stdin.borrow().clone()
    }

    /// Recorded copies, in order.
    #[must_use]
    pub fn copies(&self) -> Vec<(PathBuf, PathBuf)> {
        self.copies.borrow().clone()
    }

    /// The recorded invocations, in order, each as `program` followed by its
    /// arguments.
    #[must_use]
    pub fn argv(&self) -> Vec<Vec<String>> {
        self.recorder
            .borrow()
            .commands()
            .iter()
            .map(|command| {
                std::iter::once(command.program.clone())
                    .chain(command.args.iter().cloned())
                    .collect()
            })
            .collect()
    }

    /// The recorded command lines, redacted and space-joined.
    #[must_use]
    pub fn commands(&self) -> Vec<String> {
        self.argv().into_iter().map(|argv| argv.join(" ")).collect()
    }

    /// The recorded invocations of `program`, in order.
    ///
    /// The program is compared by its file name, so `/usr/bin/kubectl` and
    /// `kubectl` both answer to `kubectl`.
    #[must_use]
    pub fn argv_of(&self, program: &str) -> Vec<Vec<String>> {
        self.argv()
            .into_iter()
            .filter(|argv| {
                argv.first()
                    .and_then(|first| Path::new(first).file_name())
                    .and_then(|name| name.to_str())
                    == Some(program)
            })
            .collect()
    }
}

/// Answer for `arguments`: an exact match first, then the longest matching
/// needle, which is what lets a test answer `crictl` and `nsenter` calls
/// separately.
fn lookup<'a>(
    answers: &'a std::collections::BTreeMap<String, String>,
    arguments: &str,
) -> Option<&'a String> {
    answers.get(arguments).or_else(|| {
        answers
            .iter()
            .filter(|(needle, _)| arguments.contains(needle.as_str()))
            .max_by_key(|(needle, _)| needle.len())
            .map(|(_, value)| value)
    })
}

impl CommandRunner for RecordingRunner {
    fn run(
        &self,
        spec: &CommandSpec,
        stdin: Option<&str>,
        options: &ExecOptions,
    ) -> Result<String, Error> {
        self.recorder.borrow_mut().record(spec, options);
        if let Some(text) = stdin {
            self.stdin.borrow_mut().push(text.to_string());
        }
        let arguments = spec.argv()[1..].join(" ");
        if let Some(reason) = lookup(&self.failing, &arguments) {
            return Err(Error::Exec(crate::exec::ExecError::Exit {
                command: spec.redacted(),
                status: "exit code 1".to_string(),
                code: Some(1),
                captured: format!("\n  stderr:\n    {reason}\n"),
            }));
        }
        Ok(lookup(&self.stdout, &arguments)
            .cloned()
            .unwrap_or_default())
    }

    fn copy_reflink(
        &self,
        source: &Path,
        destination: &Path,
    ) -> Result<crate::snapshot::CopyMode, Error> {
        self.copies
            .borrow_mut()
            .push((source.to_path_buf(), destination.to_path_buf()));
        Ok(self.copy_mode)
    }
}

/// Where the lifecycle reads its inputs from and writes its outputs to.
///
/// Every path is already resolved against the working directory, so the
/// lifecycle never has to know where the configuration file lives.
#[derive(Debug, Clone)]
pub struct ClusterPaths {
    /// Path of `k8labs.yaml`, after resolving symlinks to its directory.
    pub config_dir: PathBuf,
    /// Kind configuration file used on a fresh create.
    pub kind_config: PathBuf,
    /// Immutable dependency lock.
    pub lock_file: PathBuf,
    /// Verified artifact cache root (`global.cache_root`, or the management
    /// override).
    pub cache_root: PathBuf,
    /// Multi-document workload manifest.
    pub manifest: PathBuf,
    /// Directory of addon manifest sets (`capi/addons`), applied in name order.
    pub addons_dir: PathBuf,
    /// Directory the addon resource-set Secrets are generated into, relative to
    /// [`Self::config_dir`] (the Taskfile uses `build/capi-addons`).
    pub addon_output: PathBuf,
    /// Whether the workload manifest's `Cluster` must be named
    /// [`ClusterManager::capi_name`].
    ///
    /// The shipped `capi/cluster.yaml` is the template twin both clusters
    /// reuse, and it declares `k8labs`. A `capi_name` override renames the
    /// object the provider's controller reads while the manifest still creates
    /// the old name, so the CLI requires a naming agreement exactly when that
    /// override is used.
    pub require_manifest_cluster_name: bool,
    /// Where `cluster kubeconfig` writes the workload admin kubeconfig.
    pub workload_kubeconfig: Option<PathBuf>,
    /// HostAgent configuration and state root.
    pub agent_root: PathBuf,
    /// Root holding the snapshots of this cluster.
    pub snapshot_root: PathBuf,
    /// Directory holding per-cluster lock files.
    pub lock_dir: PathBuf,
    /// Host network presented to the workload VMs, as configured for the
    /// cluster. `cluster up` brings it up before the VMs are asked for.
    pub network: crate::config::NetworkConfig,
    /// Baked base image the workload VMs boot from.
    pub base_image: PathBuf,
    /// UEFI firmware the workload VMs boot with.
    pub firmware: PathBuf,
}

/// The tools and timeouts every lifecycle step runs with.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ClusterTools {
    /// `kind`.
    pub kind: PathBuf,
    /// `kubectl`.
    pub kubectl: PathBuf,
    /// `podman`.
    pub podman: PathBuf,
    /// `tar`, used to read the provider source archive.
    pub tar: PathBuf,
    /// Kind cluster name of the management plane.
    pub management: String,
    /// Kubectl context of the management plane (`kind-<management>`).
    pub context: String,
    /// Ceiling for one ordinary tool invocation.
    pub timeout: Duration,
    /// Waiting for the Kind node to report `Ready`.
    pub kind_ready: Duration,
    /// Waiting for the CAPI controllers to be available.
    pub capi_ready: Duration,
    /// Waiting for the workload Cluster to report `Available`.
    pub cluster_ready: Duration,
    /// Waiting for every workload node to report `Ready`.
    pub nodes_ready: Duration,
}

impl ClusterTools {
    /// Tools for `config`, with every timeout taken from it.
    #[must_use]
    pub fn from_config(config: &Config) -> Self {
        Self {
            kind: config.global.tools.kind.clone(),
            kubectl: config.global.tools.kubectl.clone(),
            podman: config.global.tools.podman.clone(),
            tar: PathBuf::from("tar"),
            management: config.management.name.clone(),
            context: config.management.context(),
            timeout: config.global.timeouts.tool(),
            kind_ready: Duration::from_secs(config.global.timeouts.kind_ready),
            capi_ready: config.global.timeouts.capi_ready(),
            cluster_ready: config.global.timeouts.cluster_ready(),
            nodes_ready: config.global.timeouts.nodes_ready(),
        }
    }

    /// The options an ordinary invocation runs with.
    #[must_use]
    pub fn exec_options(&self) -> ExecOptions {
        ExecOptions::new().with_timeout(self.timeout)
    }

    /// The options a wait runs with: the wait's own timeout plus a minute, so
    /// the tool reports its own deadline before the process is killed.
    #[must_use]
    pub fn wait_options(&self, wait: Duration) -> ExecOptions {
        ExecOptions::new().with_timeout(wait + Duration::from_secs(60))
    }

    /// The node container name Kind assigns to the management plane.
    ///
    /// The Podman provider names the container after the Pod IP, so this is
    /// only the conventional name; [`kind::node_name`] discovers the real one.
    #[must_use]
    pub fn conventional_node(&self) -> String {
        format!("{}-control-plane", self.management)
    }
}

/// The operators and inputs `cluster up` takes.
#[derive(Debug, Clone, Default)]
pub struct UpOptions {
    /// Run the fresh path even when a restorable snapshot exists.
    pub force_fresh: bool,
    /// Run the path that is already at the requested state instead of returning
    /// without doing anything (`--force`): a complete cluster is recreated and
    /// the workload manifests are applied again.
    pub force: bool,
    /// Restore from this snapshot instead of `current`.
    pub from_snapshot: Option<String>,
    /// Skip the interactive restore prompt.
    pub yes: bool,
}

/// How the operator wants `cluster down` to behave.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct DownOptions {
    /// Snapshot the management plane only; keep the workload VMs running.
    pub management_only: bool,
    /// Skip the snapshot; the state is intentionally discarded.
    pub no_snapshot: bool,
}

/// How the operator asked for the restore decision to be made.
///
/// The prompt is interactive in the CLI and answered by the caller here, which
/// keeps the decision itself pure.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum RestorePrompt {
    /// Ask the operator; [`ask_restore`] reads the terminal.
    Ask,
    /// Answer without asking.
    Assume(bool),
}

/// Read the restore question from standard input.
///
/// An empty answer or `y`/`yes` restores; anything else starts fresh. A closed
/// standard input is treated as `no`, so a non-interactive run never hangs.
#[must_use]
pub fn ask_restore(snapshot: &str) -> bool {
    use std::io::Write as _;
    print!("a snapshot of {snapshot} is available; restore it? [Y/n] ",);
    if std::io::stdout().flush().is_err() {
        return false;
    }
    let mut answer = String::new();
    match std::io::stdin().read_line(&mut answer) {
        Ok(0) | Err(_) => false,
        Ok(_) => matches!(
            answer.trim().to_ascii_lowercase().as_str(),
            "" | "y" | "yes"
        ),
    }
}

/// The cluster lifecycle orchestrator.
///
/// The manager holds only configuration: every step takes the [`CommandRunner`]
/// it should use, so a test drives the real decision logic against recorded
/// argv while a production run executes the same sequence.
#[derive(Debug, Clone)]
pub struct ClusterManager {
    /// The parsed configuration.
    pub config: Config,
    /// Configured cluster name (`--cluster` or `default_cluster`).
    pub cluster: String,
    /// Resolved paths.
    pub paths: ClusterPaths,
    /// Tools and timeouts.
    pub tools: ClusterTools,
    /// Where phase and wait progress is rendered; quiet when the operator asked
    /// for none.
    pub progress: Reporter,
}

impl ClusterManager {
    /// Build the manager for `cluster` from a configuration and resolved paths.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when `cluster` is not configured.
    pub fn new(config: Config, cluster: &str, paths: ClusterPaths) -> Result<Self, Error> {
        if !config.clusters.contains_key(cluster) {
            return Err(Error::Validation(format!(
                "unknown cluster {cluster:?}; defined clusters: {}",
                config.cluster_names().join(", ")
            )));
        }
        let tools = ClusterTools::from_config(&config);
        debug!(cluster, context = %tools.context, "cluster manager selected");
        Ok(Self {
            config,
            cluster: cluster.to_string(),
            paths,
            tools,
            progress: Reporter::quiet(),
        })
    }

    /// Render this manager's phase and wait progress through `progress`.
    ///
    /// The CLI sets this from the global flags; the tests and the library
    /// default keep it quiet, so a caller that has not asked for progress never
    /// sees a bar.
    #[must_use]
    pub fn with_progress(mut self, progress: &Reporter) -> Self {
        self.progress = progress.clone();
        self
    }

    /// The workload cluster's configuration entry.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when the cluster disappeared from the
    /// configuration, which cannot happen after [`Self::new`] succeeded.
    pub fn cluster_config(&self) -> Result<&crate::config::ClusterConfig, Error> {
        self.config.clusters.get(&self.cluster).ok_or_else(|| {
            Error::Validation(format!("cluster {:?} is not configured", self.cluster))
        })
    }

    /// The CAPI object name of the workload cluster.
    ///
    /// # Errors
    ///
    /// See [`Self::cluster_config`].
    pub fn capi_name(&self) -> Result<String, Error> {
        Ok(self.cluster_config()?.capi_name(&self.cluster).to_string())
    }

    /// The snapshot store for this cluster.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when the configured snapshot directory
    /// cannot be expanded.
    pub fn snapshots(&self) -> Result<crate::snapshot::SnapshotManager, Error> {
        Ok(crate::snapshot::SnapshotManager::new(
            self.paths.snapshot_root.clone(),
            self.cluster.clone(),
        ))
    }

    /// Detect, decide, and execute `cluster up`.
    ///
    /// The order is deliberate: the inputs are checked first, so a missing cache
    /// or image fails before anything is deleted; the snapshot is classified
    /// next, so the operator's restore request is answered before a decision is
    /// made; detection then reports what exists and [`state::decide`] chooses.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when an input is missing, and any error the
    /// chosen path raises.
    pub fn up(
        &self,
        runner: &dyn CommandRunner,
        options: &UpOptions,
        prompt: RestorePrompt,
    ) -> Result<UpReport, Error> {
        let span = crate::progress::Span::start("cluster up");
        let started = std::time::Instant::now();
        // Both the configured Kind file and the confirmed base image are
        // checked before anything is looked up or deleted.
        let inputs_phase = wait::Phase::Inputs.start(&self.progress);
        let checked = if !self.paths.kind_config.is_file() {
            Err(Error::Cluster(format!(
                "the Kind configuration does not exist: {}; a fresh cluster is created from it",
                self.paths.kind_config.display()
            )))
        } else {
            self.check_inputs(runner)
        };
        let checked = match checked {
            Ok(checked) => {
                inputs_phase.end(&format!("inputs ready: cache {}", checked.cache));
                checked
            }
            Err(error) => {
                inputs_phase.fail(&format!("an input is missing: {}", error.report()));
                span.end();
                return Err(error);
            }
        };
        let snapshot = self.snapshot_availability(options)?;
        let facts = self.detect(runner)?;
        let state = ClusterState::classify(&facts);
        let action = state::decide(
            state,
            &snapshot,
            options,
            &RestoreRequest::from_options(options, prompt),
        );
        let report = self.execute(runner, options, facts, state, snapshot, action, &checked);
        match &report {
            Ok(report) => {
                span.end();
                if !self.progress.is_quiet() {
                    self.progress.event(
                        &crate::progress::json::JsonEvent::end(
                            crate::progress::json::Operation::new("cluster").step("up"),
                            started.elapsed(),
                            &format!("cluster {} is {}", self.cluster, report.state.display()),
                        )
                        .with_origin("k8labs"),
                    );
                }
            }
            Err(_) => {
                span.end();
            }
        }
        report
    }

    /// Execute the decision `state::decide` made.
    ///
    /// # Errors
    ///
    /// Returns the first failing step's error; nothing is rolled back, because
    /// every step is safe to repeat and the decision is re-derived on the next
    /// run.
    #[allow(clippy::too_many_arguments)]
    fn execute(
        &self,
        runner: &dyn CommandRunner,
        options: &UpOptions,
        facts: Facts,
        state: ClusterState,
        snapshot: SnapshotAvailability,
        action: LifecycleAction,
        inputs: &InputReport,
    ) -> Result<UpReport, Error> {
        let mut report = UpReport {
            state,
            action: action.clone(),
            facts,
            cache: inputs.cache.clone(),
            agent_address: inputs.agent_address.clone(),
            ..UpReport::default()
        };
        match action {
            LifecycleAction::None => {
                report.notes.push(
                    "the cluster is already complete; use --force-fresh to recreate it".to_string(),
                );
            }
            LifecycleAction::Wait => {
                let kubeconfig = self.write_kubeconfig(runner)?;
                if let Some(path) = &kubeconfig.path {
                    let waiter = self.waiter("node wait");
                    self.wait_for_nodes_reporting(runner, path, &waiter)?;
                    report.kubeconfig = Some(path.clone());
                    report.nodes_ready = true;
                }
            }
            LifecycleAction::Apply | LifecycleAction::Repair => {
                self.ensure_network_progress()?;
                report.network_setup = true;
                self.ensure_agent(runner, inputs)?;
                self.release_stale_reservations(runner, &mut report);
                let workload = self.phase(wait::Phase::Workload);
                workload.step("applying the workload manifests and addons");
                match self.apply_workload(runner) {
                    Ok(()) => {
                        workload.end("workload manifests and addons applied");
                    }
                    Err(error) => {
                        workload.fail(&format!("applying the workload failed: {}", error.report()));
                        return Err(error);
                    }
                }
                report.applied = true;
                let cluster_waiter = self.waiter("cluster wait");
                self.wait_for_cluster_reporting(runner, &cluster_waiter)?;
                let kubeconfig = self.write_kubeconfig(runner)?;
                if let Some(path) = &kubeconfig.path {
                    let waiter = self.waiter("node wait");
                    self.wait_for_nodes_reporting(runner, path, &waiter)?;
                    report.kubeconfig = Some(path.clone());
                    report.nodes_ready = true;
                }
            }
            LifecycleAction::Fresh | LifecycleAction::Recreate => {
                let fresh = self.fresh(runner, action.clone())?;
                report.agent_installed = fresh.agent_installed;
                report.kind_nodes = fresh.kind_nodes;
                report.host_address = fresh.host_address;
                report.bootstrapped = fresh.bootstrapped;
                report.applied = fresh.applied;
                report.kubeconfig = fresh.kubeconfig;
                report.nodes_ready = fresh.nodes_ready;
                report.notes.extend(fresh.notes);
            }
            LifecycleAction::Restore { snapshot: id } => {
                let restored = self.restore(runner, &id)?;
                report.restored = restored.restored;
                report.restore_lines = restored.restore_lines;
                report.rescheduled = restored.rescheduled;
                report.reschedule_failures = restored.reschedule_failures;
                report.rescheduled.extend(
                    restored
                        .pruned
                        .iter()
                        .map(|entry| format!("pruned sandbox {entry}")),
                );
                report.bootstrapped = restored.bootstrapped;
                report.applied = restored.workload_applied;
                report.kubeconfig = restored.workload_kubeconfig;
                report.nodes_ready = restored.nodes_ready;
                report.kind_nodes = restored.kind_nodes;
                report.notes.extend(restored.notes);
            }
        }
        report.snapshot = snapshot.id().map(str::to_string);
        report.snapshot_problem = match &snapshot {
            SnapshotAvailability::Unusable { reason, .. } => Some(reason.clone()),
            _ => None,
        };
        match &options.from_snapshot {
            Some(named)
                if !matches!(report.action, LifecycleAction::Restore { .. })
                    && report.snapshot.as_deref() == Some(named.as_str()) =>
            {
                report.notes.push(format!(
                    "--from-snapshot {named} was not honoured: the snapshot cannot be restored"
                ));
            }
            _ => {}
        }
        Ok(report)
    }

    /// What is known about the snapshot `up` would restore.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the store cannot be read.
    pub fn snapshot_availability(
        &self,
        options: &UpOptions,
    ) -> Result<SnapshotAvailability, Error> {
        let manager = self.snapshots()?;
        manager.recover()?;
        let id = match &options.from_snapshot {
            Some(id) => {
                if !manager.exists(id) {
                    return Err(Error::Snapshot(format!(
                        "snapshot {id} does not exist under {}; run `k8labs snapshot list`",
                        manager.layout().snapshots.display()
                    )));
                }
                id.clone()
            }
            None => match manager.current_id().or(manager.latest()?) {
                Some(id) => id,
                None => return Ok(SnapshotAvailability::None),
            },
        };
        let directory = manager.layout().snapshot_dir(&id);
        let metadata = crate::snapshot::SnapshotMetadata::read(&directory)?;
        let problems: Vec<String> = metadata
            .verify(&directory)?
            .iter()
            .map(|problem| problem.render())
            .collect();
        Ok(state::classify_snapshot(
            &id,
            &problems,
            metadata.supports_kind_recreate(),
        ))
    }

    /// Detect the cluster state through the host.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when a probe cannot run.
    pub fn detect(&self, runner: &dyn CommandRunner) -> Result<Facts, Error> {
        let probe = ShellProbe {
            runner,
            tools: self.tools.clone(),
            namespace: self.cluster_config()?.namespace.clone(),
            cluster: self.capi_name()?,
            expected_nodes: state::expected_nodes(self)?,
            nodes_timeout: Duration::from_secs(30),
            poll_interval: state::NODE_POLL_INTERVAL,
        };
        state::detect(&probe)
    }

    /// [`Self::ensure_network`] as one reported phase.
    ///
    /// # Errors
    ///
    /// As [`Self::ensure_network`].
    pub fn ensure_network_progress(&self) -> Result<(), Error> {
        let phase = self.phase(wait::Phase::Network);
        phase.step("bringing the workload network up");
        match self.ensure_network() {
            Ok(()) => {
                phase.end("workload network is up");
                Ok(())
            }
            Err(error) => {
                phase.fail(&format!("the workload network failed: {}", error.report()));
                Err(error)
            }
        }
    }

    /// [`Self::snapshot`] as one reported phase.
    ///
    /// # Errors
    ///
    /// As [`Self::snapshot`].
    pub fn snapshot_progress(&self, runner: &dyn CommandRunner) -> Result<String, Error> {
        self.snapshot_with(runner, &self.progress)
    }

    /// Detect the state without touching the host, for reports.
    #[must_use]
    pub fn describe(&self, facts: &Facts) -> String {
        ClusterState::classify(facts).display().to_string()
    }
}

/// What `cluster up` observed and did.
#[derive(Debug, Clone, Default, PartialEq, Eq, serde::Serialize, serde::Deserialize)]
pub struct UpReport {
    /// The state detection observed.
    pub state: ClusterState,
    /// The action the decision chose.
    pub action: LifecycleAction,
    /// The facts detection collected.
    pub facts: Facts,
    /// The verified cache generation used.
    pub cache: String,
    /// The HostAgent address the provider dials.
    pub agent_address: String,
    /// Whether the workload network was brought up by this run.
    pub network_setup: bool,
    /// The snapshot that was considered, when one exists.
    pub snapshot: Option<String>,
    /// Why that snapshot cannot be restored, when it cannot.
    pub snapshot_problem: Option<String>,
    /// Whether the HostAgent was installed by this run.
    pub agent_installed: bool,
    /// The Kind node containers.
    pub kind_nodes: Vec<String>,
    /// The lab host address management pods reach the agent at.
    pub host_address: String,
    /// Whether the management plane was bootstrapped.
    pub bootstrapped: bool,
    /// Whether the workload manifests were applied.
    pub applied: bool,
    /// Whether a snapshot was restored.
    pub restored: bool,
    /// The lines the restore reported.
    pub restore_lines: Vec<String>,
    /// The pod deletions the restore ran.
    pub rescheduled: Vec<String>,
    /// The pod deletions that failed.
    pub reschedule_failures: Vec<String>,
    /// Where the workload kubeconfig was written.
    pub kubeconfig: Option<PathBuf>,
    /// Whether every workload node was observed `Ready`.
    pub nodes_ready: bool,
    /// Anything the operator has to know.
    pub notes: Vec<String>,
}

#[cfg(test)]
#[path = "tests/mod.rs"]
mod tests;
