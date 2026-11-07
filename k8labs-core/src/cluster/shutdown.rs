//! `cluster shutdown`: stop everything and delete every snapshot.
//!
//! Shutdown is the destructive verb, so it asks first and refuses to do
//! anything when the answer is not `yes`:
//!
//! 1. **confirmation** — the prompt names the cluster, the Kind cluster, and
//!    the snapshots that will be deleted; `--force` or `-y` answers it;
//! 2. **workload** — the workload `Cluster` is deleted and its machines are
//!    reclaimed, which stops the VMs;
//! 3. **management plane** — the Kind cluster is deleted;
//! 4. **snapshots** — every snapshot of the cluster is removed together with
//!    the `current` link, so the next `cluster up` cannot restore a state the
//!    operator asked to destroy.

use tracing::info;

use crate::error::Error;

use super::{ClusterManager, CommandRunner};

/// What `cluster shutdown` did, or would do.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ShutdownReport {
    /// Whether the operator confirmed the deletion.
    pub confirmed: bool,
    /// Whether the workload cluster was deleted.
    pub workload_deleted: bool,
    /// Whether the Kind management plane was deleted.
    pub kind_deleted: bool,
    /// The snapshots that were removed.
    pub snapshots: Vec<String>,
    /// The HostAgent reservations released before the workload was deleted.
    pub released: Vec<String>,
    /// Every step, for the report.
    pub steps: Vec<String>,
}

impl ClusterManager {
    /// The snapshots shutdown would delete, newest first.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the store cannot be read.
    pub fn snapshot_ids(&self) -> Result<Vec<String>, Error> {
        let manager = self.snapshots()?;
        let mut ids = manager.ids()?;
        ids.reverse();
        Ok(ids)
    }

    /// Execute `cluster shutdown`.
    ///
    /// `confirmed` is the answer to the prompt: `--force` and `-y` set it
    /// without asking. A run that is not confirmed changes nothing and returns
    /// a report saying so, which the CLI turns into an error exit.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when `kind` or `kubectl` fails and
    /// [`Error::Io`] when a snapshot cannot be removed.
    pub fn shutdown(
        &self,
        runner: &dyn CommandRunner,
        confirmed: bool,
    ) -> Result<ShutdownReport, Error> {
        self.shutdown_answering(runner, confirmed, |_| confirmed)
    }

    /// Execute `cluster shutdown`, asking `ask` for the confirmation.
    ///
    /// The prompt runs before anything is inspected, so a run that is answered
    /// `no` does not even read the snapshot store.
    ///
    /// # Errors
    ///
    /// See [`Self::shutdown`].
    pub fn shutdown_answering<F>(
        &self,
        runner: &dyn CommandRunner,
        confirmed: bool,
        ask: F,
    ) -> Result<ShutdownReport, Error>
    where
        F: FnOnce(&[String]) -> bool,
    {
        let ids = self.snapshot_ids()?;
        let confirmed = confirmed || ask(&ids);
        let mut report = ShutdownReport {
            confirmed,
            snapshots: ids,
            ..ShutdownReport::default()
        };
        if !confirmed {
            report
                .steps
                .push("shutdown was not confirmed; nothing was changed".to_string());
            return Ok(report);
        }

        let mut down = super::down::DownReport::default();
        if super::kind::cluster_exists(runner, &self.tools)? {
            self.release_reservations(runner, &mut down);
            report.released.clone_from(&down.released);
            report.steps.extend(down.notes.iter().cloned());
            self.delete_workload(runner, &mut down)?;
            report.workload_deleted = down.workload_deleted;
            if report.workload_deleted {
                report
                    .steps
                    .push("workload cluster deleted; its VMs are reclaimed".to_string());
            }
            super::kind::delete(runner, &self.tools)?;
            report.kind_deleted = true;
            report.steps.push(format!(
                "Kind management plane {} deleted",
                self.tools.management
            ));
        } else {
            report
                .steps
                .push("no Kind management plane exists".to_string());
        }

        let manager = self.snapshots()?;
        let removed = crate::snapshot::restore::remove_all(&manager)?;
        report.snapshots = removed.clone();
        report.steps.push(format!(
            "{} snapshot(s) of {} deleted",
            removed.len(),
            self.cluster
        ));
        info!(count = removed.len(), "cluster shut down");
        Ok(report)
    }
}

#[cfg(test)]
#[path = "tests/shutdown.rs"]
mod tests;
