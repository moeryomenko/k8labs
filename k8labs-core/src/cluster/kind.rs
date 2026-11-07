//! `kind` as the lifecycle drives it: the management cluster, its node
//! container, and its health.
//!
//! Kind is the authority on three things this module never assumes: the name of
//! the cluster's node containers (`kind get nodes`, because the Podman provider
//! names them after the Pod IP), whether the apiserver answers
//! (`kubectl cluster-info`), and whether the node reported `Ready`
//! (`kubectl wait`).

use std::path::{Path, PathBuf};
use std::time::Duration;

use tracing::{debug, info};

use crate::error::Error;
use crate::exec::builders::{KindBuilder, KubectlBuilder};
use crate::exec::{CommandSpec, ExecError};

use super::{ClusterTools, CommandRunner};

/// The Kind configuration file the cluster is created from.
///
/// A fresh create reads the file the configuration names; the restore recreates
/// the cluster from the snapshot's recorded copy, which is what the snapshot was
/// taken from.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct KindCreate {
    /// Kind cluster name.
    pub name: String,
    /// Kind configuration file.
    pub config: PathBuf,
}

/// The result of creating a Kind cluster.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct CreateReport {
    /// Whether the cluster already existed and nothing was created.
    pub reused: bool,
    /// Node containers Kind created, in the order Kind listed them.
    pub nodes: Vec<String>,
}

/// `kind get clusters`.
#[must_use]
pub fn get_clusters_spec(kind: &Path) -> CommandSpec {
    KindBuilder::new()
        .program(kind.as_os_str().to_owned())
        .command(["get", "clusters"])
        .spec()
}

/// `kind get nodes --name <cluster>`.
#[must_use]
pub fn get_nodes_spec(kind: &Path, cluster: &str) -> CommandSpec {
    KindBuilder::new()
        .program(kind.as_os_str().to_owned())
        .command(["get", "nodes", "--name", cluster])
        .spec()
}

/// `kind create cluster --name <cluster> --config <config>`.
#[must_use]
pub fn create_cluster_spec(kind: &Path, create: &KindCreate) -> CommandSpec {
    KindBuilder::new()
        .program(kind.as_os_str().to_owned())
        .create_cluster(create.name.clone(), create.config.as_os_str().to_owned())
        .spec()
}

/// `kind delete cluster --name <cluster>`.
#[must_use]
pub fn delete_cluster_spec(kind: &Path, cluster: &str) -> CommandSpec {
    KindBuilder::new()
        .program(kind.as_os_str().to_owned())
        .delete_cluster(cluster)
        .spec()
}

/// `kind export kubeconfig --name <cluster>`.
#[must_use]
pub fn export_kubeconfig_spec(kind: &Path, cluster: &str) -> CommandSpec {
    KindBuilder::new()
        .program(kind.as_os_str().to_owned())
        .export_kubeconfig(cluster)
        .spec()
}

/// `kubectl --context <context> cluster-info`, which only succeeds against a
/// reachable apiserver.
#[must_use]
pub fn cluster_info_spec(kubectl: &Path, context: &str) -> CommandSpec {
    KubectlBuilder::new()
        .program(kubectl.as_os_str().to_owned())
        .context(context)
        .command(["cluster-info"])
        .spec()
}

/// Whether a `kind get clusters` listing names `cluster`.
///
/// The listing is one bare name per line; blank lines and surrounding spaces do
/// not defeat the comparison.
#[must_use]
pub fn listing_contains(listing: &str, cluster: &str) -> bool {
    listing.lines().map(str::trim).any(|line| line == cluster)
}

/// The first node name in a `kind get nodes` listing.
///
/// `kind` prints one container name per line. An empty listing means the cluster
/// exists but Kind reported no nodes, which is a failure rather than a name to
/// guess.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the listing is empty.
pub fn first_node(listing: &str, cluster: &str) -> Result<String, Error> {
    listing
        .lines()
        .map(str::trim)
        .find(|line| !line.is_empty())
        .map(str::to_string)
        .ok_or_else(|| {
            Error::Cluster(format!(
                "Kind cluster {cluster} reports no node containers; recreate it with \
                 `k8labs cluster up --force-fresh`"
            ))
        })
}

/// The number of node names a `kind get nodes` listing holds.
#[must_use]
pub fn count_nodes(listing: &str) -> usize {
    listing
        .lines()
        .map(str::trim)
        .filter(|line| !line.is_empty())
        .count()
}

/// Whether the cluster's node containers exist.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `kind` cannot run at all; a provider that
/// reports an error because nothing is configured answers `false`.
pub fn cluster_exists(runner: &dyn CommandRunner, tools: &ClusterTools) -> Result<bool, Error> {
    match runner.run(&get_clusters_spec(&tools.kind), None, &tools.exec_options()) {
        Ok(listing) => Ok(listing_contains(&listing, &tools.management)),
        Err(Error::Exec(ExecError::Exit { .. })) => Ok(false),
        Err(error) => Err(error),
    }
}

/// Create the cluster when it does not exist, then discover its node containers.
///
/// `kind create cluster` is not idempotent: it refuses a name that already
/// exists, so the existence check is what makes `cluster up` repeatable.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `kind` fails and [`Error::Cluster`] when the
/// created cluster reports no node.
pub fn create(
    runner: &dyn CommandRunner,
    tools: &ClusterTools,
    create: &KindCreate,
) -> Result<CreateReport, Error> {
    let exists = cluster_exists(runner, tools)?;
    if !exists {
        let options = tools
            .exec_options()
            .with_timeout(tools.kind_ready + Duration::from_secs(60));
        info!(
            cluster = %create.name,
            config = %create.config.display(),
            "creating the Kind management plane"
        );
        runner.run(&create_cluster_spec(&tools.kind, create), None, &options)?;
    } else {
        debug!(cluster = %create.name, "Kind cluster already exists");
    }
    let listing = runner.run(
        &get_nodes_spec(&tools.kind, &create.name),
        None,
        &tools.exec_options(),
    )?;
    let nodes = listing
        .lines()
        .map(str::trim)
        .filter(|line| !line.is_empty())
        .map(str::to_string)
        .collect::<Vec<_>>();
    if nodes.is_empty() {
        first_node(&listing, &create.name)?;
    }
    Ok(CreateReport {
        reused: exists,
        nodes,
    })
}

/// The first node container of the management cluster.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `kind` fails and [`Error::Cluster`] when the
/// cluster has no node.
pub fn node_name(runner: &dyn CommandRunner, tools: &ClusterTools) -> Result<String, Error> {
    let listing = runner.run(
        &get_nodes_spec(&tools.kind, &tools.management),
        None,
        &tools.exec_options(),
    )?;
    first_node(&listing, &tools.management)
}

/// Export the Kind kubeconfig and wait for the node to report `Ready`.
///
/// The exported kubeconfig is what makes the `kind-<cluster>` context current;
/// without it `kubectl --context` fails even though the cluster is up.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `kind` or `kubectl` fails, including when the
/// node does not report `Ready` within `tools.kind_ready`.
pub fn export_and_wait(
    runner: &dyn CommandRunner,
    tools: &ClusterTools,
) -> Result<Option<String>, Error> {
    runner.run(
        &export_kubeconfig_spec(&tools.kind, &tools.management),
        None,
        &tools.exec_options(),
    )?;
    let options = tools.wait_options(tools.kind_ready);
    let argv = [
        "wait",
        "--for=condition=Ready",
        "node",
        "--all",
        "--timeout",
        &format!("{}s", tools.kind_ready.as_secs()),
    ];
    let spec = KubectlBuilder::new()
        .program(tools.kubectl.as_os_str().to_owned())
        .context(tools.context.clone())
        .command(argv)
        .spec();
    match runner.run(&spec, None, &options) {
        Ok(output) => Ok(Some(output.trim().to_string())),
        Err(error) => Err(Error::Cluster(format!(
            "the Kind node did not report Ready within {}s: {}",
            tools.kind_ready.as_secs(),
            error.report()
        ))),
    }
}

/// Whether the management apiserver answers.
///
/// # Errors
///
/// Returns [`Error::Exec`] only when `kubectl` could not run at all.
pub fn api_reachable(runner: &dyn CommandRunner, tools: &ClusterTools) -> Result<bool, Error> {
    match runner.run(
        &cluster_info_spec(&tools.kubectl, &tools.context),
        None,
        &tools.exec_options(),
    ) {
        Ok(_) => Ok(true),
        Err(Error::Exec(ExecError::Exit { .. })) => Ok(false),
        Err(error) => Err(error),
    }
}

/// Delete the cluster. A cluster that does not exist is already deleted.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `kind delete` fails.
pub fn delete(runner: &dyn CommandRunner, tools: &ClusterTools) -> Result<(), Error> {
    let options = tools
        .exec_options()
        .with_timeout(tools.kind_ready + Duration::from_secs(60));
    runner.run(
        &delete_cluster_spec(&tools.kind, &tools.management),
        None,
        &options,
    )?;
    info!(cluster = %tools.management, "deleted the Kind management plane");
    Ok(())
}

#[cfg(test)]
#[path = "tests/kind.rs"]
mod tests;

/// `podman port <node> 6443`, the host address the apiserver is published on.
///
/// Kind publishes the apiserver on the loopback by default; the printed form is
/// `<address>:<port>` (or an empty string when nothing is published).
///
/// # Errors
///
/// Returns [`Error::Exec`] when `podman` fails.
pub fn published_address(
    runner: &dyn CommandRunner,
    tools: &ClusterTools,
    node: &str,
) -> Result<Option<String>, Error> {
    let spec = CommandSpec::new(
        tools.podman.as_os_str().to_owned(),
        [
            std::ffi::OsString::from("port"),
            std::ffi::OsString::from(node),
            std::ffi::OsString::from("6443"),
        ],
    );
    let output = runner.run(&spec, None, &tools.exec_options())?;
    let published = output
        .lines()
        .map(str::trim)
        .find(|line| !line.is_empty())
        .map(str::to_string);
    Ok(published)
}

/// Split a `podman port` line into the host and port it publishes.
///
/// The address may be IPv6 in brackets, so the split is on the last colon.
#[must_use]
pub fn parse_published(published: &str) -> Option<String> {
    let published = published.trim();
    if published.is_empty() {
        return None;
    }
    let (host, port) = published.rsplit_once(':')?;
    let host = host.trim_start_matches('[').trim_end_matches(']');
    port.parse::<u16>().ok()?;
    Some(format!("https://{host}:{port}"))
}
