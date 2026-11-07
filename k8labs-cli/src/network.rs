//! Implementation of `k8labs network setup|teardown|status`.
//!
//! The commands resolve the selected cluster's network block and delegate to
//! [`k8labs_core::network::NetworkManager`], which renders every `ip` and `nft`
//! invocation. Bridge creation and NAT require `CAP_NET_ADMIN`, so running as a
//! user without it fails with the tool's own error instead of silently
//! reporting success.
//!
//! `teardown` refuses while interfaces are still attached to the bridge unless
//! `--force` is given, so a stray teardown cannot pull the segment out from
//! under running workload VMs.

use k8labs_core::error::Error;
use k8labs_core::network::{K8netd, NetworkManager, NetworkStatus, SystemRunner};
use serde::Serialize;
use tracing::info;

use crate::cli::{NetworkSetupArgs, NetworkStatusArgs, NetworkTeardownArgs, OutputFormat};
use crate::dispatch::Context;

/// The report printed by `k8labs network setup`.
#[derive(Debug, Serialize)]
struct SetupReport {
    bridge: String,
    gateway: String,
    k8netd: String,
    created: bool,
}

/// The report printed by `k8labs network teardown`.
#[derive(Debug, Serialize)]
struct TeardownReport {
    bridge: String,
    k8netd: String,
    detached: Vec<String>,
}

/// The report printed by `k8labs network status`.
#[derive(Debug, Serialize)]
struct StatusReport {
    healthy: bool,
    bridge: String,
    present: bool,
    gateway: String,
    attached: Vec<String>,
    nat: bool,
    k8netd_unit: String,
    k8netd_active: bool,
    k8netd_socket: String,
    k8netd_socket_present: bool,
}

/// Build the manager for the selected cluster.
fn manager(context: &Context) -> Result<NetworkManager, Error> {
    let (name, cluster) = context
        .loaded
        .config
        .resolve_cluster(Some(&context.cluster))?;
    let k8netd = K8netd::from_environment(None);
    let manager = NetworkManager::new(&cluster.network, k8netd)?;
    info!(cluster = name, bridge = %manager.bridge().spec(), "network selected");
    Ok(manager)
}

/// `k8labs network setup`.
///
/// # Errors
///
/// Returns [`Error::Network`] when the configuration is unusable or a step
/// fails, and [`Error::Exec`] when `ip`, `nft`, or `systemctl` cannot run.
pub fn setup(context: &Context, args: &NetworkSetupArgs) -> Result<(), Error> {
    let manager = manager(context)?;
    let runner = SystemRunner::new();
    let report = manager.setup(&runner, args.force)?;
    let summary = SetupReport {
        bridge: manager.bridge().spec().name.clone(),
        gateway: manager.bridge().spec().gateway_cidr(),
        k8netd: manager.k8netd().unit.clone(),
        created: report.state == k8labs_core::network::BridgeState::Created,
    };
    let verb = if summary.created {
        "created"
    } else {
        "reconciled"
    };
    println!(
        "network ready: bridge {} {verb} with gateway {}",
        summary.bridge, summary.gateway
    );
    println!("  {} started", summary.k8netd);
    for line in report.status.lines() {
        println!("  {line}");
    }
    info!(
        bridge = %summary.bridge,
        k8netd = %summary.k8netd,
        "network setup complete"
    );
    Ok(())
}

/// `k8labs network teardown`.
///
/// # Errors
///
/// Returns [`Error::Network`] when interfaces are still attached and `--force`
/// was not given, and any error raised by a step.
pub fn teardown(context: &Context, args: &NetworkTeardownArgs) -> Result<(), Error> {
    let manager = manager(context)?;
    let runner = SystemRunner::new();
    let report = manager.teardown(&runner, args.force)?;
    let summary = TeardownReport {
        bridge: report.bridge,
        k8netd: report.k8netd,
        detached: report.detached,
    };
    println!(
        "network removed: bridge {} and {} stopped",
        summary.bridge, summary.k8netd
    );
    if !summary.detached.is_empty() {
        println!(
            "  forced past {} attached interface(s): {}",
            summary.detached.len(),
            summary.detached.join(", ")
        );
    }
    info!(bridge = %summary.bridge, "network teardown complete");
    Ok(())
}

/// `k8labs network status`.
///
/// # Errors
///
/// Returns [`Error::Io`] when sysfs cannot be read.
pub fn status(context: &Context, args: &NetworkStatusArgs, json: bool) -> Result<(), Error> {
    let manager = manager(context)?;
    let runner = SystemRunner::new();
    let status: NetworkStatus = manager.status(&runner)?;
    let report = StatusReport {
        healthy: status.healthy(),
        bridge: status.bridge.bridge.clone(),
        present: status.bridge.present,
        gateway: status.bridge.gateway.clone(),
        attached: status.bridge.members.clone(),
        nat: status.bridge.nat,
        k8netd_unit: status.k8netd.unit.clone(),
        k8netd_active: status.k8netd.active,
        k8netd_socket: status.k8netd.socket.display().to_string(),
        k8netd_socket_present: status.k8netd.socket_present,
    };
    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    if wants_json {
        let rendered = serde_json::to_string_pretty(&report)
            .map_err(|error| Error::Network(format!("failed to render network status: {error}")))?;
        println!("{rendered}");
    } else {
        for line in status.lines() {
            println!("{line}");
        }
        if !status.bridge.present && status.bridge.members.is_empty() && status.k8netd.active {
            println!(
                "  note: {} is active but no bridge interface is visible here; \
                 run this as a user that can read the host network namespace",
                status.k8netd.unit
            );
        }
    }
    Ok(())
}
