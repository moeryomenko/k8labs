//! The fresh path: create the Kind management plane, bootstrap it, and bring
//! the workload cluster up.
//!
//! This is the sequence `cluster up` runs when there is nothing to restore, and
//! the sequence [`super::fresh::recreate`] runs for `--force`:
//!
//! 1. **inputs** — the verified cache, the HostAgent settings, `/dev/kvm`, and
//!    the baked base image and firmware. Every one of them is checked before
//!    the first destructive command, so a missing input never leaves a
//!    half-created cluster behind;
//! 2. **agent** — the HostAgent image is imported into Podman if it is missing,
//!    and `k8labs agent install`/`agent start` are invoked when `settings.json`
//!    does not describe a healthy agent;
//! 3. **Kind** — `kind create cluster` from the configured `kind.yaml`, then
//!    the kubeconfig export and the node `Ready` wait;
//! 4. **bootstrap** — [`super::bootstrap`];
//! 5. **workload** — [`super::workload`].

use std::path::Path;
use std::time::Duration;

use tracing::{info, warn};

use crate::error::Error;
use crate::exec::CommandSpec;

use super::bootstrap::{BootstrapPlan, BootstrapSettings};
use super::kind::{self, KindCreate};
use super::state::LifecycleAction;
use super::{ClusterManager, CommandRunner};

/// Seconds the built image and firmware lookups wait per file.
pub const INPUT_CHECK_TIMEOUT: Duration = Duration::from_secs(5);

/// The inputs a fresh `cluster up` needs before it changes the host.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct InputReport {
    /// The verified cache generation directory.
    pub cache: String,
    /// The HostAgent address the provider dials.
    pub agent_address: String,
    /// The base image the workload VMs boot from.
    pub base_image: String,
}

impl ClusterManager {
    /// Bring up the whole cluster through the fresh path.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when an input is missing or a host check
    /// fails, and [`Error::Exec`] when a tool fails.
    pub fn fresh(
        &self,
        runner: &dyn CommandRunner,
        action: LifecycleAction,
    ) -> Result<FreshReport, Error> {
        let mut report = FreshReport::default();
        let inputs = self.check_inputs(runner)?;
        self.ensure_network_progress()?;
        report.network_setup = true;
        report.cache = inputs.cache.clone();
        report.agent_address = inputs.agent_address.clone();

        let agent = super::wait::Phase::Agent.start(&self.progress);
        let settings = match self.ensure_agent(runner, &inputs) {
            Ok(settings) => {
                agent.end("HostAgent is running");
                settings
            }
            Err(error) => {
                agent.fail(&format!("the HostAgent is not ready: {}", error.report()));
                return Err(error);
            }
        };
        report.agent_installed = true;

        let node = create_kind_progress(runner, self, &mut report, action)?;
        report.kind_nodes = vec![node.clone()];

        self.bootstrap_management_plane(runner, &inputs, &settings, &node, &mut report)?;
        // Reservations an earlier generation left behind are resolved once the
        // management plane answers, and before the workload manifests create
        // machines: the provider refuses a port name an orphaned row still
        // holds, and a fresh bring-up must not inherit another attempt's
        // leftovers. Doing this any earlier means `kubectl` has no context yet.
        {
            let mut up = super::UpReport::default();
            self.release_stale_reservations(runner, &mut up);
            report.notes.extend(up.notes);
        }
        self.fresh_workload(runner, &mut report)?;
        Ok(report)
    }

    /// Bootstrap cert-manager, Cluster API, and the provider in `node`.
    ///
    /// Shared by the fresh path and the restore path: a snapshot can predate
    /// the provider (for example one taken before Cluster API was installed),
    /// and a recreated cluster must have the CRDs before any workload manifest
    /// can be applied.
    ///
    /// # Errors
    ///
    /// Returns the bootstrap failure, and reports it on the progress phase.
    pub(crate) fn bootstrap_management_plane(
        &self,
        runner: &dyn CommandRunner,
        inputs: &InputReport,
        settings: &crate::agent::AgentSettings,
        node: &str,
        report: &mut FreshReport,
    ) -> Result<(), Error> {
        let bootstrap = self.bootstrap_settings(settings)?;
        let plan = BootstrapPlan {
            cache: std::path::PathBuf::from(&inputs.cache),
            provider_source: self.provider_source(&inputs.cache)?,
            timeout: Duration::from_secs(600),
        };
        let phase = super::wait::Phase::Bootstrap.start(&self.progress);
        match self.bootstrap(runner, &self.lock()?, &plan, &bootstrap, node) {
            Ok(bootstrapped) => {
                report.host_address = bootstrapped.host_address;
                phase.end("Cluster API bootstrapped");
            }
            Err(error) => {
                phase.fail(&format!("the bootstrap failed: {}", error.report()));
                return Err(error);
            }
        }
        report.bootstrapped = true;
        Ok(())
    }

    /// Bring the workload cluster up once the management plane is bootstrapped.
    ///
    /// This is the tail of [`Self::fresh`]: it probes the host route to the
    /// management plane, applies the workload when the route exists, and waits
    /// for the nodes.
    ///
    /// # Errors
    ///
    /// Returns the first failing step's error.
    fn fresh_workload(
        &self,
        runner: &dyn CommandRunner,
        report: &mut FreshReport,
    ) -> Result<(), Error> {
        let node = report.kind_nodes.first().cloned().unwrap_or_default();

        // The bootstrap reaches the apiserver through the same host context a
        // kind export wrote; if this host cannot route to it, the workload
        // steps cannot run and the operator has to know why.
        let probe = self.probe_management_plane(runner, Some(&node))?;
        if probe.host_route() {
            report.notes.extend(probe.render());
            return Ok(());
        }

        let workload = super::wait::Phase::Workload.start(&self.progress);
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
        } else {
            // Without a configured path there is nothing to point kubectl at,
            // and the nodes cannot be checked from the host; say so instead of
            // claiming a readiness nobody observed.
            warn!("no clusters.*.kubeconfig is configured; the workload nodes were not waited for");
        }
        report.nodes_ready = kubeconfig.path.is_some();
        info!("cluster is up");
        Ok(())
    }

    /// Recreate the Kind cluster while the workload cluster already exists.
    ///
    /// This is `cluster down` followed by `cluster up` in one command: the
    /// state is snapshotted, the Kind cluster deleted, and the cluster brought
    /// back through the fresh path.
    ///
    /// # Errors
    ///
    /// See [`Self::fresh`], plus any error raised by the snapshot.
    pub fn recreate(&self, runner: &dyn CommandRunner) -> Result<FreshReport, Error> {
        let snapshot = self.snapshot(runner)?;
        info!(snapshot = %snapshot, "state captured before the recreate");
        self.fresh(runner, LifecycleAction::Recreate)
    }

    /// Bring the workload network up when it is not already healthy.
    ///
    /// The VMs meet the lab on `network.bridge_name`: k8netd owns the
    /// vhost-user sockets and the DHCP, DNS, and IPAM services, and the bridge
    /// carries the gateway. A provider that cannot reach k8netd refuses to
    /// create the network and no VM starts, so this runs before any VM is
    /// asked for and is a no-op once the bridge and k8netd are healthy.
    ///
    /// Bridge creation and the NAT table need `CAP_NET_ADMIN`; the operations
    /// are documented as root-only, and a user without the capability sees the
    /// tool's own refusal rather than a silent failure.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when the bridge or k8netd cannot be brought
    /// up.
    pub fn ensure_network(&self) -> Result<(), Error> {
        let manager = self.network_manager()?;
        let runner = crate::network::SystemRunner::new();
        if manager.k8netd().is_active(&runner) && manager.bridge().exists() {
            info!(
                bridge = %manager.bridge().spec(),
                "workload network is up"
            );
            return Ok(());
        }
        let report = manager.setup(&runner, false)?;
        info!(
            bridge = %manager.bridge().spec(),
            k8netd = %manager.k8netd().unit,
            state = ?report.state,
            "workload network is up"
        );
        Ok(())
    }

    /// The network manager for the selected cluster.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when the configured CIDR or gateway is
    /// unusable.
    pub fn network_manager(&self) -> Result<crate::network::NetworkManager, Error> {
        let network = self.cluster_config()?.network.clone();
        let k8netd = crate::network::K8netd::from_environment(None);
        crate::network::NetworkManager::new(&network, k8netd)
    }

    /// Check every input the fresh path needs.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] naming the first missing input, with the
    /// command that produces it.
    pub fn check_inputs(&self, runner: &dyn CommandRunner) -> Result<InputReport, Error> {
        let lock = self.lock()?;
        let cache = crate::agent::verify_cache(&self.paths.cache_root, &lock)
            .map_err(|error| {
                Error::Cluster(format!("{}; run `k8labs cache populate`", error.report()))
            })?
            .directory()
            .to_path_buf();
        let settings = crate::agent::read_settings(&self.paths.agent_root)?;
        let secrets = BootstrapSettings::from_agent_settings(&settings)?;
        let _ = runner;
        if !Path::new("/dev/kvm").exists() {
            return Err(Error::Cluster(
                "/dev/kvm is required: the workload VMs are hardware accelerated".to_string(),
            ));
        }
        if !self.paths.base_image.is_file() {
            return Err(Error::Cluster(format!(
                "the baked base image is missing: {}; build it first with `k8labs image build` \
                 (or `task base` while the image build entrypoint does not exist)",
                self.paths.base_image.display()
            )));
        }
        if !self.paths.firmware.is_file() {
            return Err(Error::Cluster(format!(
                "the UEFI firmware is missing: {}; build it first with `k8labs image build` \
                 (or `task base`)",
                self.paths.firmware.display()
            )));
        }
        Ok(InputReport {
            cache: cache.display().to_string(),
            agent_address: secrets.agent_address,
            base_image: self.paths.base_image.display().to_string(),
        })
    }

    /// Start the HostAgent, installing it first when it is not ready.
    ///
    /// An installed, active agent with every TLS input in place is reused: the
    /// provider dials it at the address recorded at install time, and
    /// reinstalling would mint a new CA and invalidate the Secret the manager
    /// already mounts.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Agent`] when the install or start step fails.
    pub fn ensure_agent(
        &self,
        runner: &dyn CommandRunner,
        inputs: &InputReport,
    ) -> Result<crate::agent::AgentSettings, Error> {
        let _ = inputs;
        let lock = self.lock()?;
        let agent_runner = crate::agent::SystemRunner::new();
        // The socket root is under `/tmp` and the unit binds it, so it is
        // recreated before the agent is checked: an agent that is "healthy"
        // with no root still cannot create a single VM socket directory.
        let socket_root = crate::agent::ensure_recorded_api_socket_root(&self.paths.agent_root)?;
        let health = crate::agent::check(&agent_runner, &self.paths.agent_root).ok();
        let healthy = health.as_ref().is_some_and(|health| health.healthy());
        if healthy {
            info!(root = %self.paths.agent_root.display(), "HostAgent is already healthy");
            return crate::agent::read_settings(&self.paths.agent_root);
        }
        let options = crate::agent::InstallOptions {
            root: self.paths.agent_root.clone(),
            cache_root: self.paths.cache_root.clone(),
            build_root: self.paths.config_dir.clone(),
            socket_root,
            address_override: std::env::var(crate::agent::ADDRESS_VARIABLE).ok(),
            force_tls: false,
        };
        let installed = crate::agent::install(&agent_runner, &self.config, &lock, &options)?;
        crate::agent::start(&agent_runner, &self.paths.agent_root)?;
        info!(address = %installed.address, "HostAgent installed and started");
        let _ = runner;
        crate::agent::read_settings(&self.paths.agent_root)
    }

    /// The settings the bootstrap patches the manager with.
    ///
    /// # Errors
    ///
    /// See [`BootstrapSettings::from_agent_settings`].
    pub fn bootstrap_settings(
        &self,
        settings: &crate::agent::AgentSettings,
    ) -> Result<BootstrapSettings, Error> {
        BootstrapSettings::from_agent_settings(settings)
    }

    /// The provider source archive inside the verified cache.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the lock does not name it.
    pub fn provider_source(&self, cache: &str) -> Result<std::path::PathBuf, Error> {
        let lock = self.lock()?;
        let id = format!(
            "cluster-api-hypervisor-{}-source",
            lock.cluster_api_hypervisor.version
        );
        self.cache_file(&lock, Path::new(cache), &id)
    }
}

/// Create the Kind cluster when it does not exist, export its kubeconfig, and
/// wait for the node to report `Ready`.
fn create_kind(
    runner: &dyn CommandRunner,
    manager: &ClusterManager,
    config: &Path,
    report: &mut FreshReport,
) -> Result<String, Error> {
    let create = KindCreate {
        name: manager.tools.management.clone(),
        config: config.to_path_buf(),
    };
    let created = kind::create(runner, &manager.tools, &create)?;
    report.kind_reused = created.reused;
    if let Some(ready) = kind::export_and_wait(runner, &manager.tools)? {
        report.kind_ready = ready;
    }
    kind::node_name(runner, &manager.tools)
}

/// [`create_kind`] as one reported phase, deleting the old Kind cluster first
/// when the action asks for a recreation.
fn create_kind_progress(
    runner: &dyn CommandRunner,
    manager: &ClusterManager,
    report: &mut FreshReport,
    action: LifecycleAction,
) -> Result<String, Error> {
    let phase = super::wait::Phase::Kind.start(&manager.progress);
    if matches!(action, LifecycleAction::Recreate) {
        phase.step("deleting the Kind management plane");
        if let Err(error) = kind::delete(runner, &manager.tools) {
            phase.fail(&format!(
                "deleting the Kind cluster failed: {}",
                error.report()
            ));
            return Err(error);
        }
    }
    phase.step(&format!(
        "creating the Kind management plane {}",
        manager.tools.management
    ));
    let config = manager.paths.kind_config.clone();
    match create_kind(runner, manager, &config, report) {
        Ok(node) => {
            phase.end(&format!("Kind management plane ready ({node})"));
            Ok(node)
        }
        Err(error) => {
            phase.fail(&format!(
                "creating the Kind cluster failed: {}",
                error.report()
            ));
            Err(error)
        }
    }
}

/// What a fresh `cluster up` did.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct FreshReport {
    /// The verified cache generation used.
    pub cache: String,
    /// The HostAgent address the provider dials.
    pub agent_address: String,
    /// Whether the HostAgent was installed by this run.
    pub agent_installed: bool,
    /// Whether the workload network was brought up by this run.
    pub network_setup: bool,
    /// Whether an existing Kind cluster was reused.
    pub kind_reused: bool,
    /// The Kind `Ready` wait output.
    pub kind_ready: String,
    /// The Kind node containers.
    pub kind_nodes: Vec<String>,
    /// The lab host address management pods reach the agent at.
    pub host_address: String,
    /// Whether the management plane was bootstrapped.
    pub bootstrapped: bool,
    /// Whether the workload manifests were applied.
    pub applied: bool,
    /// Where the workload kubeconfig was written.
    pub kubeconfig: Option<std::path::PathBuf>,
    /// Whether every workload node was observed `Ready`.
    pub nodes_ready: bool,
    /// Lines the fresh path left the operator.
    pub notes: Vec<String>,
}

impl ClusterManager {
    /// The parsed dependency lock.
    ///
    /// # Errors
    ///
    /// Returns [`Error::LockFile`] when the lock cannot be read.
    pub fn lock(&self) -> Result<crate::lock::LockFile, Error> {
        crate::lock::LockFile::load(&self.paths.lock_file)
    }
}

/// A `kubectl get nodes` listing rendered for a report line.
#[must_use]
pub fn summarize_nodes(listing: &str) -> String {
    let (ready, total) = super::workload::count_nodes(listing);
    format!("{ready}/{total} node(s) Ready")
}

/// The `podman image exists` check, used before importing the agent image.
#[must_use]
pub fn image_exists_spec(podman: &Path, reference: &str) -> CommandSpec {
    CommandSpec::new(
        podman.as_os_str().to_owned(),
        [
            std::ffi::OsString::from("image"),
            std::ffi::OsString::from("exists"),
            std::ffi::OsString::from(reference),
        ],
    )
}

#[cfg(test)]
#[path = "tests/fresh.rs"]
mod tests;
