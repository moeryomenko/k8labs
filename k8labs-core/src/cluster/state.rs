//! Cluster state detection and the fresh-versus-restore decision.
//!
//! Detection is split in two so the decision can be tested exhaustively without
//! a host:
//!
//! - [`ClusterProbe`] reports the observable facts. [`ShellProbe`] asks
//!   `kind`, `kubectl`, and the filesystem; [`Facts`] is the same data as a
//!   plain value a test can build.
//! - [`detect`] folds a [`ClusterProbe`] into a [`ClusterState`] without
//!   performing any I/O of its own, and [`decide`] turns a [`ClusterState`]
//!   into the [`LifecycleAction`] `cluster up` takes. Both are pure functions.
//!
//! The three states are what an operator can observe:
//!
//! | State | Meaning |
//! | --- | --- |
//! | [`ClusterState::Absent`] | the Kind cluster does not exist |
//! | [`ClusterState::KindUp`] | the Kind cluster exists but the management plane is not bootstrapped |
//! | [`ClusterState::WorkloadUp`] | the management plane is bootstrapped but the workload cluster is not applied (or not Ready) |
//! | [`ClusterState::Complete`] | every workload node is `Ready` |
//!
//! A snapshot being available does not make a cluster restorable: the snapshot
//! has to verify, and it has to carry the Kind PKI archive without which a
//! recreated node rejects the restored keyspace (`docs/etcd-restore-procedure.md`
//! section 5.1). [`SnapshotAvailability`] records exactly that, and
//! [`decide`] refuses to restore from a snapshot that cannot.

use std::time::Duration;

use serde::{Deserialize, Serialize};
use tracing::debug;

use crate::error::Error;
use crate::exec::CommandSpec;

use super::{ClusterManager, ClusterTools, DownOptions, RestorePrompt, UpOptions};

/// Seconds between two readiness polls when detection waits for a node.
pub const NODE_POLL_INTERVAL: u64 = 5;

/// How many workload nodes are expected to be `Ready`.
///
/// The control plane is one machine and each worker deployment adds its
/// replicas; the manifest carries the same counts.
pub fn expected_nodes(manager: &ClusterManager) -> Result<usize, Error> {
    let cluster = manager.cluster_config()?;
    let workers: u32 = cluster.workers.iter().map(|worker| worker.replicas).sum();
    Ok(usize::from(cluster.control_plane_count()) + workers as usize)
}

/// The observable facts `cluster up` needs to choose its path.
#[derive(Debug, Clone, PartialEq, Eq, Default, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub struct Facts {
    /// The Kind cluster exists (its node container is present).
    pub kind_present: bool,
    /// The management apiserver is reachable from the host.
    pub api_reachable: bool,
    /// The five Cluster API CRDs are `Established` and the provider manager
    /// Deployment completed its rollout.
    pub capi_ready: bool,
    /// The workload `Cluster` object exists in the management plane.
    pub workload_applied: bool,
    /// Number of workload nodes reporting `Ready`.
    pub nodes_ready: usize,
    /// Number of workload nodes expected.
    pub nodes_expected: usize,
}

impl Facts {
    /// Whether the management plane is bootstrapped.
    #[must_use]
    pub fn bootstrapped(&self) -> bool {
        self.api_reachable && self.capi_ready
    }
}

/// Reports the facts [`Facts`] holds.
///
/// [`ShellProbe`] implements it against the host; a test implements it as a
/// constant. Detection never inspects the probe beyond these calls.
pub trait ClusterProbe {
    /// Whether the Kind cluster's node container exists.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] only when `kind` could not run at all; a missing
    /// cluster is reported as `false`.
    fn kind_present(&self) -> Result<bool, Error>;

    /// Whether the management apiserver is reachable from the host.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] only when `kubectl` could not run at all.
    fn api_reachable(&self) -> Result<bool, Error>;

    /// Whether the Cluster API CRDs are `Established` and the provider manager
    /// Deployment completed its rollout.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] only when `kubectl` could not run at all.
    fn capi_ready(&self) -> Result<bool, Error>;

    /// Whether the workload `Cluster` object exists.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] only when `kubectl` could not run at all.
    fn workload_applied(&self) -> Result<bool, Error>;

    /// How many workload nodes report `Ready`, and how many are expected.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] only when `kubectl` could not run at all.
    fn ready_nodes(&self) -> Result<(usize, usize), Error>;
}

/// Detect what exists, asking `probe` for each fact once.
///
/// The probe is consulted in dependency order and stops at the first fact that
/// makes the later ones meaningless: an absent Kind cluster has no nodes to
/// count, and an unreachable apiserver has no CRDs to wait for. That keeps
/// detection cheap on a stopped lab and identical in outcome to asking every
/// question.
///
/// # Errors
///
/// Returns whatever the probe returns when a tool could not run at all.
pub fn detect(probe: &dyn ClusterProbe) -> Result<Facts, Error> {
    let mut facts = Facts {
        kind_present: probe.kind_present()?,
        ..Facts::default()
    };
    if !facts.kind_present {
        debug!("no Kind management plane exists");
        return Ok(facts);
    }
    facts.api_reachable = probe.api_reachable()?;
    if !facts.api_reachable {
        debug!("the Kind management plane exists but its apiserver does not answer");
        return Ok(facts);
    }
    facts.capi_ready = probe.capi_ready()?;
    if !facts.bootstrapped() {
        debug!(
            capi = facts.capi_ready,
            "the management plane is not bootstrapped"
        );
        return Ok(facts);
    }
    facts.workload_applied = probe.workload_applied()?;
    if facts.workload_applied {
        let (ready, expected) = probe.ready_nodes()?;
        facts.nodes_ready = ready;
        facts.nodes_expected = expected;
    }
    Ok(facts)
}

/// What `cluster up` observes.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum ClusterState {
    /// The Kind cluster does not exist.
    #[default]
    Absent,
    /// The Kind cluster exists; the management plane is not bootstrapped.
    KindUp,
    /// The management plane is bootstrapped; the workload cluster is not Ready.
    WorkloadUp,
    /// Every workload node is `Ready`.
    Complete,
}

impl ClusterState {
    /// The short name used in reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Absent => "absent",
            Self::KindUp => "kind-up",
            Self::WorkloadUp => "workload-up",
            Self::Complete => "complete",
        }
    }

    /// Classify the facts.
    ///
    /// `Complete` needs the expected node count, because a workload cluster
    /// whose nodes are still booting is `WorkloadUp` even though every node
    /// that exists is `Ready`.
    #[must_use]
    pub fn classify(facts: &Facts) -> Self {
        if !facts.kind_present {
            return Self::Absent;
        }
        if !facts.bootstrapped() || !facts.workload_applied {
            return Self::KindUp;
        }
        if facts.nodes_expected > 0 && facts.nodes_ready >= facts.nodes_expected {
            Self::Complete
        } else {
            Self::WorkloadUp
        }
    }

    /// Whether the workload nodes are all `Ready`.
    #[must_use]
    pub fn nodes_ready(self) -> bool {
        matches!(self, Self::Complete)
    }
}

/// What is known about the newest restorable snapshot.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum SnapshotAvailability {
    /// No snapshot is published for the cluster.
    None,
    /// A snapshot is published but cannot be restored into a recreated Kind
    /// cluster; `reason` says why in operator terms.
    Unusable {
        /// The snapshot id.
        id: String,
        /// Why `cluster up` must not restore it.
        reason: String,
    },
    /// A snapshot is published, verifies, and carries the Kind PKI archive.
    Restorable {
        /// The snapshot id.
        id: String,
        /// Why this snapshot is the one `up` would restore.
        reason: String,
    },
}

impl SnapshotAvailability {
    /// The snapshot id, when one is published.
    #[must_use]
    pub fn id(&self) -> Option<&str> {
        match self {
            Self::None => None,
            Self::Unusable { id, .. } | Self::Restorable { id, .. } => Some(id),
        }
    }

    /// Whether [`decide`] may choose the restore path for it.
    #[must_use]
    pub fn restorable(&self) -> bool {
        matches!(self, Self::Restorable { .. })
    }
}

/// What `cluster up` must do.
#[derive(Debug, Clone, Default, PartialEq, Eq, Serialize, Deserialize)]
pub enum LifecycleAction {
    /// Create the Kind cluster, bootstrap the management plane, and apply the
    /// workload cluster.
    #[default]
    Fresh,
    /// The Kind cluster exists but nothing is bootstrapped: bootstrap and apply
    /// in place, then create the Kind cluster again only if the apiserver never
    /// answers.
    Repair,
    /// Bootstrap, then apply the workload manifests and addons.
    Apply,
    /// Apply the workload manifests and addons; the nodes still have to come
    /// up.
    Wait,
    /// Nothing to do.
    None,
    /// The cluster is complete and `--force` was given: answer with [`Fresh`]
    /// once the caller deleted the existing Kind cluster.
    Recreate,
    /// Recreate the Kind cluster and restore `snapshot`.
    Restore {
        /// Snapshot to restore.
        snapshot: String,
    },
}

impl LifecycleAction {
    /// The short name used in reports.
    #[must_use]
    pub fn display(&self) -> &'static str {
        match self {
            Self::Fresh => "fresh",
            Self::Repair => "repair",
            Self::Apply => "apply",
            Self::Wait => "wait",
            Self::None => "none",
            Self::Recreate => "recreate",
            Self::Restore { .. } => "restore",
        }
    }
}

/// What the operator asked for when `cluster up` started.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum RestoreRequest {
    /// `--force-fresh`: never restore.
    Fresh,
    /// `--from-snapshot <id>`: restore that snapshot.
    Named(String),
    /// The default: restore `current` if the operator agrees.
    Prompt {
        /// `-y`/`--yes` was given, so the prompt was answered `yes`.
        assume: Option<bool>,
    },
}

impl RestoreRequest {
    /// The request the CLI flags describe.
    #[must_use]
    pub fn from_options(options: &UpOptions, prompt: RestorePrompt) -> Self {
        if options.force_fresh {
            return Self::Fresh;
        }
        if let Some(id) = &options.from_snapshot {
            return Self::Named(id.clone());
        }
        Self::Prompt {
            assume: match prompt {
                RestorePrompt::Ask => None,
                RestorePrompt::Assume(answer) => Some(answer),
            },
        }
    }
}

/// Choose the action for [`ClusterState`] and the operator's request.
///
/// The rules, in order:
///
/// 1. A complete cluster is left alone, unless the operator asked to recreate
///    it (`--force`, or a restore request, which needs the Kind cluster to be
///    recreated).
/// 2. `WorkloadUp` only waits for the nodes: the manifests are already applied.
/// 3. `KindUp` applies the workload manifests; the management plane is
///    bootstrapped, and a half-bootstrapped one is bootstrapped again first.
/// 4. `Absent` restores when a restorable snapshot is at hand and the operator
///    wants it, and creates a fresh cluster otherwise.
///
/// A snapshot that does not verify, or that cannot be restored into a recreated
/// Kind cluster, is never chosen: [`SnapshotAvailability::Unusable`] forces the
/// fresh path, which is what the operator has to do anyway.
#[must_use]
pub fn decide(
    state: ClusterState,
    snapshot: &SnapshotAvailability,
    options: &UpOptions,
    request: &RestoreRequest,
) -> LifecycleAction {
    let restore = match request {
        RestoreRequest::Fresh => None,
        RestoreRequest::Named(id) => Some(id.clone()),
        RestoreRequest::Prompt { assume } => match snapshot {
            SnapshotAvailability::Restorable { id, .. } => match assume {
                Some(true) => Some(id.clone()),
                Some(false) => None,
                None => Some(id.clone()),
            },
            _ => None,
        },
    };
    let can_restore = request_is_restorable(snapshot, request);
    let restore = restore.filter(|_| can_restore);

    match state {
        ClusterState::Complete => match request {
            RestoreRequest::Fresh if options.force => LifecycleAction::Recreate,
            RestoreRequest::Fresh => LifecycleAction::None,
            RestoreRequest::Named(_) | RestoreRequest::Prompt { .. } => match restore {
                Some(snapshot) => LifecycleAction::Restore { snapshot },
                None => LifecycleAction::Recreate,
            },
        },
        ClusterState::WorkloadUp => LifecycleAction::Wait,
        ClusterState::KindUp => LifecycleAction::Apply,
        ClusterState::Absent => match restore {
            Some(snapshot) => LifecycleAction::Restore { snapshot },
            None => LifecycleAction::Fresh,
        },
    }
}

/// Whether `request` names a snapshot that may actually be restored.
///
/// A named snapshot is honoured only when it is the one whose availability was
/// classified; otherwise the caller has to look at a different snapshot, and
/// silently restoring `current` instead would be the wrong cluster.
#[must_use]
fn request_is_restorable(snapshot: &SnapshotAvailability, request: &RestoreRequest) -> bool {
    match request {
        RestoreRequest::Fresh => false,
        RestoreRequest::Named(id) => snapshot.restorable() && snapshot.id() == Some(id.as_str()),
        RestoreRequest::Prompt { assume } => match assume {
            Some(false) => false,
            Some(true) | None => snapshot.restorable(),
        },
    }
}

/// A [`ClusterProbe`] that asks the host.
#[derive(Clone)]
pub struct ShellProbe<'a> {
    /// The runner every tool invocation goes through.
    pub runner: &'a dyn super::CommandRunner,
    /// Tools and timeouts.
    pub tools: ClusterTools,
    /// Namespace of the workload `Cluster` object.
    pub namespace: String,
    /// Name of the workload `Cluster` object.
    pub cluster: String,
    /// Number of nodes that must be `Ready`.
    pub expected_nodes: usize,
    /// Seconds to wait for the node listing to match `expected_nodes`.
    pub nodes_timeout: Duration,
    /// Seconds between two node polls.
    pub poll_interval: u64,
}

impl ShellProbe<'_> {
    /// Whether `spec` exits zero.
    ///
    /// A non-zero exit answers `false` — that is the question — while a tool
    /// that cannot run at all is returned as the error it is.
    fn succeeded(
        &self,
        spec: &CommandSpec,
        options: &crate::exec::ExecOptions,
    ) -> Result<bool, Error> {
        match self.runner.run(spec, None, options) {
            Ok(_) => Ok(true),
            Err(Error::Exec(crate::exec::ExecError::Exit { .. })) => Ok(false),
            Err(error) => Err(error),
        }
    }

    /// How many workload nodes report `Ready`, out of how many exist.
    fn count_nodes(&self) -> Result<(usize, usize), Error> {
        let secret = match super::workload::workload_kubeconfig_secret(
            self.runner,
            &self.tools,
            &self.namespace,
            &self.cluster,
        ) {
            Ok(document) => document,
            Err(error) => {
                debug!(error = %error, "workload kubeconfig is not published yet");
                return Ok((0, 0));
            }
        };
        let kubeconfig = super::workload::decode_kubeconfig(&secret)?;
        let path =
            std::env::temp_dir().join(format!("k8labs-detect-{}-kubeconfig", std::process::id()));
        crate::snapshot::write_synced(&path, kubeconfig.as_bytes())?;
        let spec = super::workload::kubectl_kubeconfig_spec(
            &self.tools.kubectl,
            &path,
            &["get", "nodes", "--no-headers"],
        );
        let listing = self.runner.run(&spec, None, &self.tools.exec_options());
        let _ = std::fs::remove_file(&path);
        match listing {
            Ok(listing) => Ok(super::workload::count_nodes(&listing)),
            Err(Error::Exec(crate::exec::ExecError::Exit { .. })) => Ok((0, 0)),
            Err(error) => Err(error),
        }
    }
}

impl ClusterProbe for ShellProbe<'_> {
    fn kind_present(&self) -> Result<bool, Error> {
        let spec = super::kind::get_clusters_spec(&self.tools.kind);
        let listing = match self.runner.run(&spec, None, &self.tools.exec_options()) {
            Ok(listing) => listing,
            // `kind get clusters` fails when no provider is configured at all;
            // that is "no cluster", not a broken host.
            Err(Error::Exec(crate::exec::ExecError::Exit { .. })) => return Ok(false),
            Err(error) => return Err(error),
        };
        Ok(super::kind::listing_contains(
            &listing,
            &self.tools.management,
        ))
    }

    fn api_reachable(&self) -> Result<bool, Error> {
        self.succeeded(
            &super::kind::cluster_info_spec(&self.tools.kubectl, &self.tools.context),
            &self.tools.exec_options(),
        )
    }

    fn capi_ready(&self) -> Result<bool, Error> {
        let definitions: Vec<String> = super::bootstrap::REQUIRED_CRDS
            .iter()
            .map(|crd| format!("customresourcedefinition/{crd}"))
            .collect();
        let argv = super::workload::wait_argv(&definitions, "Established", "1s");
        let references: Vec<&str> = argv.iter().map(String::as_str).collect();
        let spec =
            super::workload::kubectl_spec(&self.tools.kubectl, &self.tools.context, &references);
        if !self.succeeded(&spec, &self.tools.exec_options())? {
            return Ok(false);
        }
        self.succeeded(
            &super::workload::kubectl_spec(
                &self.tools.kubectl,
                &self.tools.context,
                &[
                    "-n",
                    super::bootstrap::PROVIDER_NAMESPACE,
                    "wait",
                    "--for=condition=Available",
                    "deployment/controller-manager",
                    "--timeout",
                    "1s",
                ],
            ),
            &self.tools.exec_options(),
        )
    }

    fn workload_applied(&self) -> Result<bool, Error> {
        let name = format!("cluster.cluster.x-k8s.io/{}", self.cluster);
        self.succeeded(
            &super::workload::kubectl_spec(
                &self.tools.kubectl,
                &self.tools.context,
                &["-n", &self.namespace, "get", &name, "-o", "name"],
            ),
            &self.tools.exec_options(),
        )
    }

    fn ready_nodes(&self) -> Result<(usize, usize), Error> {
        let (mut ready, mut total) = self.count_nodes()?;
        if ready >= self.expected_nodes {
            return Ok((ready, self.expected_nodes.max(total)));
        }
        // Nodes take minutes to boot: poll instead of reporting a half-booted
        // cluster as complete.
        let attempts = (self.nodes_timeout.as_secs() / self.poll_interval.max(1)).max(1);
        for _ in 0..attempts {
            std::thread::sleep(Duration::from_secs(self.poll_interval.max(1)));
            (ready, total) = self.count_nodes()?;
            if ready >= self.expected_nodes {
                break;
            }
        }
        Ok((ready, self.expected_nodes.max(total)))
    }
}

/// Classify one snapshot listing for [`SnapshotAvailability`].
///
/// A snapshot is unusable when it does not verify or when it lacks the Kind
/// PKI archive; both are refused by the restore itself, so detecting them here
/// keeps `cluster up` from destroying a running Kind cluster for a restore that
/// cannot work.
#[must_use]
pub fn classify_snapshot(id: &str, problems: &[String], carries_pki: bool) -> SnapshotAvailability {
    if !problems.is_empty() {
        return SnapshotAvailability::Unusable {
            id: id.to_string(),
            reason: format!("snapshot {id} fails verification: {}", problems.join("; ")),
        };
    }
    if !carries_pki {
        return SnapshotAvailability::Unusable {
            id: id.to_string(),
            reason: format!(
                "snapshot {id} does not carry kind-pki.tar, so a recreated Kind cluster cannot \
                 serve it ({}); recreate the cluster fresh",
                crate::snapshot::restore::KIND_RECREATE_LIMITATION
            ),
        };
    }
    SnapshotAvailability::Restorable {
        id: id.to_string(),
        reason: format!(
            "snapshot {id} verifies and carries the Kind PKI archive, so a recreated cluster \
             serves its keyspace"
        ),
    }
}

/// The `cluster down` observation set.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct DownFacts {
    /// The Kind cluster exists.
    pub kind_present: bool,
    /// The workload `Cluster` object exists on the management plane.
    pub workload_applied: bool,
    /// The HostAgent background clone finished writing every VM disk it was
    /// asked for.
    pub clone_complete: bool,
}

/// What `cluster down` must do.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub enum DownAction {
    /// Snapshot, then stop the workload VMs.
    SnapshotAndStop,
    /// Snapshot the management plane, then stop it; nothing else runs.
    SnapshotAndStopManagement,
    /// Delete the workload `Cluster` without a snapshot.
    DeleteWorkloadNoSnapshot,
    /// There is nothing to stop.
    Nothing,
}

/// Choose what `cluster down` does.
///
/// `--no-snapshot` is refused while the workload cluster exists, because
/// deleting it would discard the only record of it; the operator has to pass
/// `--management-only` or accept the snapshot.
#[must_use]
pub fn decide_down(facts: &DownFacts, options: &DownOptions) -> DownAction {
    if !facts.kind_present && !facts.workload_applied && !facts.clone_complete {
        return DownAction::Nothing;
    }
    if options.no_snapshot {
        return if options.management_only {
            DownAction::SnapshotAndStopManagement
        } else {
            DownAction::DeleteWorkloadNoSnapshot
        };
    }
    if options.management_only {
        DownAction::SnapshotAndStopManagement
    } else {
        DownAction::SnapshotAndStop
    }
}

#[cfg(test)]
#[path = "tests/state.rs"]
mod tests;
