//! The restore path: recreate the Kind cluster and serve the snapshotted
//! keyspace.
//!
//! `cluster down` captures `etcd.db`, `kind-pki.tar`, `kind-config.yaml`,
//! `capi-state.yaml`, and every workload VM disk. Restoring is therefore not
//! "replay etcd into a new node": the recreated node mints a new `CN=kubernetes`
//! CA and every object in the restored keyspace was written under the archived
//! one, so the archived PKI has to travel with the keyspace
//! (`docs/etcd-restore-procedure.md` section 5). The procedure verified on this
//! host is:
//!
//! 1. **recreate** — `kind create cluster` from the snapshot's recorded
//!    `kind-config.yaml`, which is the configuration the snapshot was taken
//!    from;
//! 2. **restore** — [`SnapshotManager::restore`] with
//!    [`RestorePath::KindRecreate`]: install the archived PKI, re-point the
//!    recreated address, issue a kubelet credential from the archived CA,
//!    restore the etcd member, and wait for the apiserver inside the node;
//! 3. **reschedule** — delete the CoreDNS and local-path pods, and the CNI
//!    pods, so they are recreated from the restored keyspace. The pods Kind
//!    created before the restore were scheduled against the recreated
//!    cluster's revision and keep its `kube-root-ca.crt` projection, so they
//!    never become Ready on their own (section 5.6);
//! 4. **workload** — re-apply the manifests and addons. Both are idempotent
//!    server-side applies, and running them makes a restore robust against a
//!    snapshot taken before the workload cluster was applied;
//! 5. **kubeconfig** — fetch the workload kubeconfig again, because the copy
//!    `cluster down` left on the host names the pre-restore provider token.
//!
//! [`SnapshotManager::restore`]: crate::snapshot::SnapshotManager::restore
//! [`RestorePath::KindRecreate`]: crate::snapshot::restore::RestorePath::KindRecreate

use std::path::Path;
use std::time::Duration;

use tracing::{info, warn};

use crate::error::Error;
use crate::snapshot::create::{SnapshotRequest, SnapshotTools};
use crate::snapshot::restore::{RestoreOptions, RestorePath};

use crate::exec::CommandSpec;

use super::kind::{self, KindCreate};
use super::{ClusterManager, CommandRunner};

/// Namespace holding the pods a restore has to reschedule.
pub const KUBE_SYSTEM: &str = "kube-system";
/// Namespace holding the local-path provisioner pods.
pub const LOCAL_PATH_NAMESPACE: &str = "local-path-storage";
/// Label selecting the CoreDNS pods.
pub const COREDNS_SELECTOR: &str = "k8s-app=kube-dns";
/// Label selecting the Kind CNI pods.
pub const CNI_SELECTOR: &str = "k8s-app=kindnet";
/// Seconds the reschedule waits for the pods to be deleted.
pub const DELETE_TIMEOUT: Duration = Duration::from_secs(300);
/// How long one restarted controller may take to become Ready.
pub const ROLLOUT_TIMEOUT: Duration = Duration::from_secs(180);

/// The `kubectl delete pod` invocations a restore runs to reschedule the pods
/// created before it.
///
/// Each deletion is `--ignore-not-found` with a `--timeout`: a namespace that a
/// snapshot does not carry (an older snapshot, a cluster without local-path)
/// must not make the restore fail.
#[must_use]
pub fn reschedule_argv(context: &str) -> Vec<Vec<String>> {
    let forced = [
        "--ignore-not-found",
        "--force",
        "--grace-period=0",
        "--wait=false",
    ];
    let mut deletions = Vec::new();
    for (namespace, selector) in [
        (KUBE_SYSTEM, Some(COREDNS_SELECTOR)),
        (KUBE_SYSTEM, Some(CNI_SELECTOR)),
        (LOCAL_PATH_NAMESPACE, None),
    ] {
        let mut args = vec!["--context", context, "-n", namespace, "delete", "pod"];
        if let Some(selector) = selector {
            args.extend(["-l", selector]);
        } else {
            args.push("--all");
        }
        args.extend(forced);
        deletions.push(argv(&args));
    }
    deletions
}

/// The management-plane controllers the restore restarts.
const ROLLOUTS: [(&str, &str); 3] = [
    ("cert-manager", "cert-manager"),
    ("cert-manager", "cert-manager-webhook"),
    ("capi-system", "capi-controller-manager"),
];

fn argv(values: &[&str]) -> Vec<String> {
    values.iter().map(|value| (*value).to_string()).collect()
}

impl ClusterManager {
    /// Recreate the Kind cluster from `snapshot` and bring the workload back.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the snapshot cannot be restored and
    /// [`Error::Exec`] when `kind`, `kubectl`, or `podman` fails.
    pub fn restore(
        &self,
        runner: &dyn CommandRunner,
        snapshot: &str,
    ) -> Result<RestoreOutcome, Error> {
        let mut outcome = RestoreOutcome {
            snapshot: snapshot.to_string(),
            ..RestoreOutcome::default()
        };
        let manager = self.snapshots()?;
        let directory = manager.layout().snapshot_dir(snapshot);
        if !directory.is_dir() {
            return Err(Error::Snapshot(format!(
                "snapshot {snapshot} does not exist under {}; run `k8labs snapshot list`",
                manager.layout().snapshots.display()
            )));
        }
        let metadata = crate::snapshot::SnapshotMetadata::read(&directory)?;
        if !metadata.supports_kind_recreate() {
            return Err(Error::Snapshot(format!(
                "cannot restore {snapshot}: {}",
                crate::snapshot::restore::KIND_RECREATE_LIMITATION
            )));
        }

        // The snapshot's own Kind configuration is what the keyspace was
        // written under; the configured file may have moved on since.
        let kind_config = directory.join(crate::snapshot::KIND_CONFIG_FILE);
        let config = if kind_config.is_file() {
            kind_config
        } else {
            self.paths.kind_config.clone()
        };
        if kind::cluster_exists(runner, &self.tools)? {
            info!(cluster = %self.tools.management, "deleting the existing Kind cluster");
            kind::delete(runner, &self.tools)?;
        }
        let create = KindCreate {
            name: self.tools.management.clone(),
            config,
        };
        let created = kind::create(runner, &self.tools, &create)?;
        outcome.kind_nodes = created.nodes;
        if let Some(ready) = kind::export_and_wait(runner, &self.tools)? {
            outcome.kind_ready = ready;
        }

        let mut tools = SnapshotTools::new(
            &self.tools.podman,
            &self.tools.kubectl,
            &self.tools.kind,
            &self.tools.context,
        )
        .with_timeout(self.tools.timeout);
        tools.discover_node(&crate::snapshot::create::SystemRunner::new())?;
        let options = RestoreOptions {
            path: RestorePath::KindRecreate,
            kind_ready_timeout: self.tools.kind_ready.as_secs(),
        };
        let mut report = manager.restore(
            Some(snapshot),
            &options,
            &crate::snapshot::create::SystemRunner::new(),
            &tools,
        )?;
        outcome.restored = report.applied;
        outcome.restore_lines = report.lines.clone();

        // `kind export kubeconfig` wrote the `kind-<cluster>` context before
        // the restore, but that certificate was issued by the recreated
        // cluster's CA. The restored keyspace was written under the archived
        // CA, so the context has to be re-issued against it: `kubectl
        // --context` would otherwise fail with `unknown authority` (or, when
        // the export was lost, `context does not exist`).
        let restored_kubeconfig = directory.join(crate::snapshot::restore::KIND_KUBECONFIG_FILE);
        if !restored_kubeconfig.is_file() {
            return Err(Error::Cluster(format!(
                "the restore did not write {}, so the {} context cannot be re-issued against the \
                 archived CA",
                restored_kubeconfig.display(),
                self.tools.context
            )));
        }
        let authority = super::workload::kubeconfig_authority(&restored_kubeconfig)?;
        let mut node = String::new();
        if let Err(error) = kind::export_and_wait(runner, &self.tools) {
            // The node answers its own probe; the export is what re-adds the
            // context the operator's kubeconfig names.
            report.lines.push(format!(
                "warning: re-exporting the Kind kubeconfig failed: {}",
                error.report()
            ));
        }
        match super::kind::node_name(runner, &self.tools) {
            Ok(name) => node = name,
            Err(error) => report.lines.push(format!(
                "warning: the Kind node could not be discovered: {}",
                error.report()
            )),
        }
        // Kind publishes the apiserver on the loopback and exports a context
        // for the published port, which works where the host routes the
        // container network away. Where it exports the container address, the
        // restore keeps the CA the keyspace was written under.
        let address = if node.is_empty() {
            None
        } else {
            super::kind::published_address(runner, &self.tools, &node)
                .unwrap_or_default()
                .and_then(|published| super::kind::parse_published(&published))
        };
        let target = match std::env::var_os("KUBECONFIG").filter(|value| !value.is_empty()) {
            Some(path) => std::path::PathBuf::from(path),
            None => super::diagnose::default_host_kubeconfig(),
        };
        if let Some(parent) = target.parent() {
            std::fs::create_dir_all(parent)
                .map_err(|source| Error::io(crate::error::IoOp::CreateDir, parent, source))?;
        }
        super::workload::install_kind_context(&target, &authority, &self.tools.context, address)?;
        outcome.kubeconfig = Some(target);
        info!(
            path = %outcome.kubeconfig.as_deref().unwrap_or(Path::new(".")).display(),
            "host kubeconfig points at the restored management plane"
        );

        // `kind export` wrote a context for the recreated cluster; the restore
        // replaced its CA, so the host-side steps only make sense once the
        // host can reach the restored apiserver.
        let probe = self.probe_management_plane(runner, Some(&tools.node))?;
        if probe.host_route() {
            outcome.notes.extend(probe.render());
            outcome.restored = report.applied;
            return Ok(outcome);
        }
        self.reschedule_pods(runner, &mut outcome)?;
        // A restore leaves the control-plane Deployments running against the
        // pods Kind created *before* the keyspace was replaced: their
        // ReplicaSets and Endpoints point at pod names that no longer exist, so
        // every admission webhook answers `EOF` and no workload manifest can be
        // applied. Rolling the controllers restarts them against the restored
        // Deployment objects, which is what makes the webhook backends valid
        // again.
        self.roll_controllers(runner, &mut outcome);
        // A snapshot can predate the provider — one taken before Cluster API
        // was installed restores a keyspace without the CRDs it needs — so the
        // management plane is bootstrapped before any workload manifest is
        // applied. A bootstrap that is already in place is a no-op.
        if !self.detect(runner)?.bootstrapped() {
            outcome.restore_lines.push(
                "the restored management plane is not bootstrapped; bootstrapping".to_string(),
            );
            let inputs = self.check_inputs(runner)?;
            let settings = crate::agent::read_settings(&self.paths.agent_root)?;
            let mut bootstrap_report = super::fresh::FreshReport::default();
            self.bootstrap_management_plane(
                runner,
                &inputs,
                &settings,
                &tools.node,
                &mut bootstrap_report,
            )?;
            outcome.bootstrapped = true;
            outcome.notes.extend(bootstrap_report.notes);
        }
        self.apply_workload(runner)?;
        outcome.workload_applied = true;
        // The manifests of this cluster were applied again; the Secret wait
        // runs against the live object rather than the snapshot.
        self.wait_for_cluster(runner)?;
        let kubeconfig = self.write_kubeconfig_within(runner, self.tools.cluster_ready)?;
        if let Some(path) = &kubeconfig.path {
            self.wait_for_nodes(runner, path)?;
            outcome.nodes_ready = true;
            outcome.workload_kubeconfig = Some(path.clone());
        } else {
            warn!("no clusters.*.kubeconfig is configured; the workload nodes were not waited for");
        }
        info!("cluster restored");
        Ok(outcome)
    }

    /// Delete the pods Kind created before the restore so the scheduler
    /// recreates them from the restored keyspace.
    ///
    /// A deletion that fails is reported and kept in the outcome, not turned
    /// into an error: the restore itself succeeded, and the operator has the
    /// exact commands to repeat.
    fn reschedule_pods(
        &self,
        runner: &dyn CommandRunner,
        outcome: &mut RestoreOutcome,
    ) -> Result<(), Error> {
        let mut deleted = false;
        for argv in reschedule_argv(&self.tools.context) {
            // `reschedule_argv` already carries `--context`, so the spec is
            // built from the argv alone; adding the context again would pass it
            // twice.
            let spec = crate::exec::CommandSpec::new(
                self.tools.kubectl.as_os_str().to_owned(),
                argv.iter()
                    .map(std::ffi::OsString::from)
                    .collect::<Vec<_>>(),
            );
            match runner.run(&spec, None, &self.tools.wait_options(DELETE_TIMEOUT)) {
                Ok(_) => {
                    deleted = true;
                    outcome.rescheduled.push(argv.join(" "));
                }
                Err(error) => {
                    warn!(%error, argv = %argv.join(" "), "rescheduling a pre-restore pod failed");
                    outcome.reschedule_failures.push(format!(
                        "{}: {}",
                        argv.join(" "),
                        error.report()
                    ));
                }
            }
        }
        if deleted {
            // A forced delete only removes the API object; the container and
            // its sandbox stay behind. Removing them is what lets the
            // scheduler create the replacement pods, which is the treatment
            // `docs/etcd-restore-procedure.md` section 5.6 documents.
            self.prune_stale_sandboxes(runner, outcome);
            info!(
                count = outcome.rescheduled.len(),
                "rescheduled the pods created before the restore"
            );
        }
        Ok(())
    }

    /// Remove the sandboxes a forced pod delete left behind.
    ///
    /// Restart the management-plane controllers against the restored objects.
    ///
    /// The Deployments are restored from the snapshot; the pods running them
    /// were created by the recreated cluster, and their ReplicaSets name pods
    /// that no longer exist. Until the controllers are restarted, the
    /// admission webhooks the CRDs install answer `EOF`, so no workload
    /// manifest can be applied. A restart failure is reported, not fatal.
    fn roll_controllers(&self, runner: &dyn CommandRunner, outcome: &mut RestoreOutcome) {
        for (namespace, deployment) in ROLLOUTS {
            let spec = super::workload::kubectl_spec(
                &self.tools.kubectl,
                &self.tools.context,
                &[
                    "-n",
                    namespace,
                    "rollout",
                    "restart",
                    &format!("deployment/{deployment}"),
                ],
            );
            match runner.run(&spec, None, &self.tools.wait_options(DELETE_TIMEOUT)) {
                Ok(_) => {
                    outcome.restore_lines.push(format!(
                        "restarted {namespace}/deployment/{deployment} against the restored objects"
                    ));
                }
                Err(error) => {
                    warn!(%error, namespace, deployment, "rolling a controller failed");
                    outcome.reschedule_failures.push(format!(
                        "rollout restart {namespace}/deployment/{deployment}: {}",
                        error.report()
                    ));
                }
            }
            // The restart only schedules a new ReplicaSet; until the new pods
            // are Ready the admission webhooks still point at the old ones and
            // the workload apply that follows is rejected with
            // `connect: connection refused`.
            let ready = super::workload::kubectl_spec(
                &self.tools.kubectl,
                &self.tools.context,
                &[
                    "-n",
                    namespace,
                    "rollout",
                    "status",
                    &format!("deployment/{deployment}"),
                    &format!("--timeout={}s", ROLLOUT_TIMEOUT.as_secs()),
                ],
            );
            match runner.run(&ready, None, &self.tools.wait_options(ROLLOUT_TIMEOUT)) {
                Ok(_) => outcome.restore_lines.push(format!(
                    "{namespace}/deployment/{deployment} is rolling out against the restored objects"
                )),
                Err(error) => {
                    warn!(%error, namespace, deployment, "waiting for a controller rollout failed");
                    outcome.reschedule_failures.push(format!(
                        "rollout status {namespace}/deployment/{deployment}: {}",
                        error.report()
                    ));
                }
            }
        }
    }

    /// The kubelet cannot garbage-collect them itself: the sandbox is stopped
    /// on the CNI the restore replaced, so the kubelet's network teardown never
    /// completes. A failure is reported, never fatal.
    fn prune_stale_sandboxes(&self, runner: &dyn CommandRunner, outcome: &mut RestoreOutcome) {
        let Ok(node) = kind::node_name(runner, &self.tools) else {
            return;
        };
        for name in ["coredns", "kindnet"] {
            let list = CommandSpec::new(
                self.tools.podman.as_os_str().to_owned(),
                [
                    std::ffi::OsString::from("exec"),
                    std::ffi::OsString::from(&node),
                    std::ffi::OsString::from("crictl"),
                    std::ffi::OsString::from("pods"),
                    std::ffi::OsString::from("-q"),
                    std::ffi::OsString::from("--name"),
                    std::ffi::OsString::from(name),
                ],
            );
            let Ok(listing) = runner.run(&list, None, &self.tools.exec_options()) else {
                continue;
            };
            for sandbox in listing.split_whitespace() {
                let remove = CommandSpec::new(
                    self.tools.podman.as_os_str().to_owned(),
                    [
                        std::ffi::OsString::from("exec"),
                        std::ffi::OsString::from(&node),
                        std::ffi::OsString::from("crictl"),
                        std::ffi::OsString::from("rmp"),
                        std::ffi::OsString::from("-f"),
                        std::ffi::OsString::from(sandbox),
                    ],
                );
                match runner.run(&remove, None, &self.tools.exec_options()) {
                    Ok(_) => outcome.pruned.push(format!("{name} {sandbox}")),
                    Err(error) => outcome
                        .reschedule_failures
                        .push(format!("crictl rmp -f {sandbox}: {}", error.report())),
                }
            }
        }
    }

    /// The snapshot request a `cluster down` builds.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the machine list cannot be read.
    pub fn snapshot_request(&self) -> Result<SnapshotRequest, Error> {
        let request = SnapshotRequest::new(
            self.cluster.clone(),
            self.tools.management.clone(),
            self.paths.kind_config.clone(),
            self.paths.agent_root.clone(),
        )
        .with_machines(self.machine_names()?);
        Ok(request)
    }

    /// The workload machines whose disks a snapshot captures.
    ///
    /// The live list comes from the management plane; a HostAgent directory is
    /// scanned as a fallback, because a disk on disk is a disk worth keeping.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the HostAgent state directory cannot be read.
    pub fn machine_names(&self) -> Result<Vec<String>, Error> {
        let mut machines = Vec::new();
        let vms = self.paths.agent_root.join("state/vms");
        match std::fs::read_dir(&vms) {
            Ok(entries) => {
                for entry in entries.flatten() {
                    let name = entry.file_name().to_string_lossy().into_owned();
                    if let Some(machine) = name.strip_suffix("-root.qcow2") {
                        machines.push(machine.to_string());
                    }
                }
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
            Err(source) => return Err(Error::io(crate::error::IoOp::Read, &vms, source)),
        }
        machines.sort();
        machines.dedup();
        Ok(machines)
    }
}

/// What a restore did.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct RestoreOutcome {
    /// The snapshot that was restored.
    pub snapshot: String,
    /// The Kind node containers of the recreated cluster.
    pub kind_nodes: Vec<String>,
    /// The Kind `Ready` wait output.
    pub kind_ready: String,
    /// Whether the restore changed the host.
    pub restored: bool,
    /// The lines the restore reported.
    pub restore_lines: Vec<String>,
    /// Where the host kubeconfig for the management plane was written.
    pub kubeconfig: Option<std::path::PathBuf>,
    /// The pod deletions that ran.
    pub rescheduled: Vec<String>,
    /// The pod deletions that failed, with the reason.
    pub reschedule_failures: Vec<String>,
    /// The stale sandboxes that were removed, as `name id`.
    pub pruned: Vec<String>,
    /// Whether the management plane had to be bootstrapped after the restore.
    pub bootstrapped: bool,
    /// Whether the workload manifests were applied again.
    pub workload_applied: bool,
    /// Whether every workload node was observed `Ready`.
    pub nodes_ready: bool,
    /// Lines the restore left the operator, beyond its own report.
    pub notes: Vec<String>,
    /// Where the workload kubeconfig was written.
    pub workload_kubeconfig: Option<std::path::PathBuf>,
}

/// The note a successful restore leaves the operator with.
pub const RESTORE_NOTE: &str = "\
the keyspace and the Kind control-plane PKI are restored. The CoreDNS, CNI, and local-path \
pods created before the restore were deleted so the scheduler recreates them from the \
restored keyspace; `cluster up` re-applied the manifests and addons as well, which is \
idempotent.";

#[cfg(test)]
#[path = "tests/restore.rs"]
mod tests;
