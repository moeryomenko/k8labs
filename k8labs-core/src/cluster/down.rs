//! `cluster down`: capture the state, stop the workload VMs, and let the Kind
//! management plane go.
//!
//! The order is the one that cannot lose data:
//!
//! 1. **snapshot** — [`SnapshotManager`] writes `etcd.db`, `kind-pki.tar`,
//!    `kind-config.yaml`, `capi-state.yaml`, and every VM disk, and only then
//!    publishes it. A failed snapshot leaves the previous one and `current`
//!    untouched, and `down` stops here rather than deleting anything;
//! 2. **workload** — the HostAgent reservations of the cluster's machines are
//!    released, then the workload `Cluster` object is deleted from the
//!    management plane and its `HypervisorMachine` objects are stopped, which
//!    is what makes the VMs stop writing their disks. The release runs first
//!    because a machine whose delete reconcile never ran keeps its port
//!    reserved against a UID no later cluster can present;
//! 3. **management plane** — the Kind cluster may be deleted once the state is
//!    captured. `cluster up` recreates it from the snapshot's `kind-config.yaml`
//!    and restores the keyspace through the archived PKI;
//! 4. **retention** — with a `keep` count configured, the oldest snapshots are
//!    pruned, never the one `current` names.
//!
//! State is never discarded silently: `--no-snapshot` is what says so, and even
//! then the deletion is refused while a workload cluster exists.
//!
//! [`SnapshotManager`]: crate::snapshot::SnapshotManager

use tracing::{debug, info, warn};

use crate::error::Error;

use super::state::DownAction;
use super::workload::kubectl_spec;
use super::{ClusterManager, CommandRunner};

/// What `cluster down` did.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct DownReport {
    /// The snapshot that was published, when one was.
    pub snapshot: Option<String>,
    /// Whether the workload cluster was deleted.
    pub workload_deleted: bool,
    /// Whether the Kind management plane was deleted.
    pub kind_deleted: bool,
    /// The VM disks the snapshot captured.
    pub machines: Vec<String>,
    /// The snapshots retention pruned.
    pub pruned: Vec<String>,
    /// The HostAgent reservations released before the workload was deleted.
    pub released: Vec<String>,
    /// Anything the operator has to know.
    pub notes: Vec<String>,
}

impl ClusterManager {
    /// Execute `cluster down`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the capture fails, in which case
    /// nothing was deleted.
    pub fn down(
        &self,
        runner: &dyn CommandRunner,
        action: DownAction,
        keep: Option<usize>,
    ) -> Result<DownReport, Error> {
        let mut report = DownReport::default();
        match action {
            DownAction::Nothing => {
                report.notes.push("there is no cluster to stop".to_string());
                return Ok(report);
            }
            DownAction::DeleteWorkloadNoSnapshot => {
                report.notes.push(
                    "--no-snapshot: the workload cluster state is intentionally discarded"
                        .to_string(),
                );
            }
            DownAction::SnapshotAndStop | DownAction::SnapshotAndStopManagement => {
                let snapshot = self.snapshot(runner)?;
                report.snapshot = Some(snapshot);
            }
        }

        if action != DownAction::SnapshotAndStopManagement {
            self.release_reservations(runner, &mut report);
            self.delete_workload(runner, &mut report)?;
        }

        // The Kind cluster is deleted once the state is captured; `cluster up`
        // recreates it and restores the keyspace through the archived PKI.
        if super::kind::cluster_exists(runner, &self.tools)? {
            super::kind::delete(runner, &self.tools)?;
            report.kind_deleted = true;
        }

        if let Some(keep) = keep {
            report.pruned = self.prune(keep)?;
        } else if report.snapshot.is_some() {
            // Retention runs only after a snapshot was actually captured: a
            // `--no-snapshot` run keeps the store as it is. A retention failure
            // is reported, never fatal — the cluster is already down.
            let policy = self.config.snapshots.policy();
            if policy.auto_prune {
                let manager = self.snapshots()?;
                let host_state = crate::snapshot::retention::host_state(&self.config);
                match crate::snapshot::retention::run(
                    &manager,
                    &policy,
                    crate::snapshot::retention::AutoPrune::Configured,
                    Some(&host_state),
                    report.snapshot.as_deref(),
                ) {
                    Ok(retention) => {
                        let deleted = retention.plan.deleted_ids();
                        report.notes.push(retention.summary());
                        report.pruned = deleted;
                    }
                    Err(error) => {
                        warn!(%error, "automatic retention could not run");
                        report.notes.push(format!(
                            "automatic retention could not run: {}",
                            error.report()
                        ));
                    }
                }
            }
        }
        info!(
            snapshot = report.snapshot.as_deref().unwrap_or("<none>"),
            "cluster is down"
        );
        Ok(report)
    }

    /// Release the HostAgent reservations the workload machines hold.
    ///
    /// The release has to run while the management plane still lists the
    /// machines, and before the `Cluster` is deleted: a machine whose delete
    /// reconcile never ran — a half-provisioned bring-up — keeps its
    /// `network_resources` row against its own UID, and the provider refuses
    /// the same port name for any later cluster.
    ///
    /// A release that cannot run is reported, never fatal: the operator asked
    /// to stop the cluster, and the VMs and the Kind cluster are deleted next
    /// either way.
    pub fn release_reservations(&self, runner: &dyn CommandRunner, report: &mut DownReport) {
        match super::inventory::release_workload(runner, self) {
            Ok(released) => {
                report.released = released.released.clone();
                report.notes.push(released.summary());
                report.notes.extend(
                    released.problems.into_iter().map(|problem| {
                        format!("releasing a HostAgent reservation failed: {problem}")
                    }),
                );
            }
            Err(error) => {
                warn!(%error, "the HostAgent reservations could not be released");
                report.notes.push(format!(
                    "the HostAgent reservations could not be released: {}",
                    error.report()
                ));
            }
        }
    }

    /// Release reservations whose owning `HypervisorMachine` no longer exists,
    /// before the workload manifests are applied.
    ///
    /// A `Cluster` that is deleted while its machines are half-provisioned
    /// leaves `network_resources` rows behind that no machine will ever delete,
    /// and the provider refuses the same port name for the cluster created
    /// next. Resolving them here means a bring-up never inherits an earlier
    /// attempt's reservations. A failure is reported, never fatal: the apply
    /// then fails on its own terms, if it fails at all.
    pub fn release_stale_reservations(
        &self,
        runner: &dyn CommandRunner,
        report: &mut super::UpReport,
    ) {
        match super::inventory::release_workload(runner, self) {
            Ok(released) => {
                report.notes.push(released.summary());
                report.notes.extend(
                    released.problems.into_iter().map(|problem| {
                        format!("releasing a HostAgent reservation failed: {problem}")
                    }),
                );
            }
            Err(error) => {
                debug!(%error, "the HostAgent reservations could not be inspected");
                report.notes.push(format!(
                    "the HostAgent reservations could not be inspected: {}",
                    error.report()
                ));
            }
        }
    }

    /// Take the snapshot through the snapshot module.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the pipeline fails; the previous
    /// snapshot and `current` are untouched in that case.
    pub fn snapshot(&self, runner: &dyn CommandRunner) -> Result<String, Error> {
        self.snapshot_with(runner, &crate::progress::Reporter::quiet())
    }

    /// [`Self::snapshot`] rendering its progress through `progress`.
    ///
    /// # Errors
    ///
    /// As [`Self::snapshot`].
    pub fn snapshot_with(
        &self,
        runner: &dyn CommandRunner,
        progress: &crate::progress::Reporter,
    ) -> Result<String, Error> {
        let _ = runner;
        let manager = self.snapshots()?;
        manager.recover()?;
        manager.ensure_layout()?;
        let request = self.snapshot_request()?;
        let inputs = crate::snapshot::create::SnapshotInputs::resolve(&request)?;
        let mut tools = crate::snapshot::create::SnapshotTools::new(
            &self.tools.podman,
            &self.tools.kubectl,
            &self.tools.kind,
            &self.tools.context,
        )
        .with_timeout(self.tools.timeout);
        let system = crate::snapshot::create::SystemRunner::new();
        tools.discover_node(&system)?;
        let staging = crate::snapshot::create::StagingArea {
            directory: manager.layout().staging_dir(&inputs.snapshot_id),
        };
        crate::snapshot::create::build_with(&manager, staging, &inputs, &system, &tools, progress)?;
        info!(snapshot = %inputs.snapshot_id, "cluster state captured");
        Ok(inputs.snapshot_id)
    }

    /// Delete the workload `Cluster` and wait for its infrastructure to be
    /// reclaimed.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when `kubectl` fails.
    pub fn delete_workload(
        &self,
        runner: &dyn CommandRunner,
        report: &mut DownReport,
    ) -> Result<(), Error> {
        let name = self.capi_name()?;
        let namespace = self.cluster_config()?.namespace.clone();
        let target = format!("cluster.cluster.x-k8s.io/{name}");
        let exists = runner
            .run(
                &kubectl_spec(
                    &self.tools.kubectl,
                    &self.tools.context,
                    &["-n", &namespace, "get", &target, "-o", "name"],
                ),
                None,
                &self.tools.exec_options(),
            )
            .is_ok();
        if !exists {
            info!(cluster = %name, "no workload cluster is applied");
            return Ok(());
        }
        // The HypervisorMachines are deleted explicitly: a half-provisioned
        // cluster can keep them past the Cluster's own deletion, and the VMs
        // they own are what still writes to the disks.
        for kind in [
            "hypervisormachines.infrastructure.cluster.x-k8s.io",
            "hypervisormachinetemplates.infrastructure.cluster.x-k8s.io",
        ] {
            let selector = format!("cluster.x-k8s.io/cluster-name={name}");
            let spec = kubectl_spec(
                &self.tools.kubectl,
                &self.tools.context,
                &[
                    "-n",
                    &namespace,
                    "delete",
                    kind,
                    "-l",
                    &selector,
                    "--ignore-not-found",
                    "--wait=false",
                ],
            );
            if let Err(error) = runner.run(&spec, None, &self.tools.exec_options()) {
                warn!(%error, kind, "deleting the workload machines failed");
            }
        }
        let timeout = format!("{}s", self.tools.cluster_ready.as_secs());
        let spec = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "-n",
                &namespace,
                "delete",
                &target,
                "--ignore-not-found",
                "--timeout",
                &timeout,
            ],
        );
        match runner.run(
            &spec,
            None,
            &self.tools.wait_options(self.tools.cluster_ready),
        ) {
            Ok(_) => report.workload_deleted = true,
            // A management plane whose own networking is degraded cannot run
            // the Cluster's validating webhook, so the object cannot be
            // removed. The Kind cluster and every VM are deleted next anyway,
            // so refusing to continue would only trap the operator with a
            // cluster they asked to stop. The failure is reported.
            Err(error) => {
                warn!(%error, cluster = %name, "the workload cluster could not be deleted");
                report.notes.push(format!(
                    "the workload Cluster {name} could not be deleted (its webhook is                      unreachable); it disappears with the Kind management plane"
                ));
                return Ok(());
            }
        }
        info!(cluster = %name, "workload cluster deleted");
        Ok(())
    }

    /// Delete every snapshot except the newest `keep`, never `current`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the store cannot be read and
    /// [`Error::Io`] when a snapshot cannot be removed.
    /// Prune the snapshot store to `keep` snapshots.
    ///
    /// Delegates to [`crate::snapshot::retention::prune`], which refuses to
    /// delete the point `current` names, refuses a snapshot an overlay still
    /// uses as its backing file, and refuses a store it cannot reason about.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] or [`Error::Validation`] when the store is
    /// unsafe to prune.
    pub fn prune(&self, keep: usize) -> Result<Vec<String>, Error> {
        let manager = self.snapshots()?;
        let policy = crate::snapshot::retention::RetentionPolicy::configured(
            keep,
            false,
            crate::snapshot::retention::OnDown::Snapshot,
        );
        let host_state = crate::snapshot::retention::host_state(&self.config);
        let report = crate::snapshot::retention::prune(
            &manager,
            &policy,
            Some(keep),
            false,
            Some(&host_state),
        )?;
        Ok(report.plan.deleted_ids())
    }
}

// `DownAction` is re-exported through `state`; this alias keeps the module's
// public surface readable at the call site.
#[cfg(test)]
#[path = "tests/down.rs"]
mod tests;
