//! Diagnosis of a management plane the host cannot reach, and of a stalled
//! bring-up.
//!
//! A fetch that fails against the CAPI objects is ambiguous: the apiserver may
//! be down, or the *host route* to it may be missing. The distinction matters
//! because only one of them is a cluster problem. The lab host reaches a Kind
//! container through the published port on the loopback; when the host routes
//! the container network somewhere else (a VPN or a point-to-point interface
//! that owns the same subnet), every `kubectl` invocation times out while the
//! node itself is perfectly healthy.
//!
//! The management plane is also reachable *inside the node*, where the kubelet,
//! the controllers, and the CNI clients live, so a probe from there says what
//! the host cannot:
//!
//! ```text
//! podman exec <node> sh -c 'KUBECONFIG=/etc/kubernetes/super-admin.conf kubectl get --raw /healthz'
//! ```
//!
//! This module turns a failing host-side call into the one actionable line the
//! operator needs, and classifies the provider events of a stalled bring-up.

use std::path::{Path, PathBuf};

use tracing::warn;

use crate::error::Error;
use crate::exec::CommandSpec;
use crate::lock::LockFile;

use super::workload::kubectl_spec;
use super::{ClusterManager, CommandRunner};

/// Message the provider publishes when it cannot reach the agent's network
/// controller.
pub const NETWORK_UNREACHABLE: &str = "connection refused";
/// Substring of the event the provider publishes when the pinned image probes
/// the workload apiserver on its own loopback.
pub const LOOPBACK_SYMPTOM: &str = "PublishedPort";
/// Script that installs the loopback sidecar.
pub const LOOPBACK_SCRIPT: &str = "scripts/provider_loopback_forward.py";
/// Seconds the event query waits for an apiserver response.
pub const EVENT_TIMEOUT_SECONDS: u64 = 30;
/// The admin kubeconfig inside the node, used for the probe.
pub const NODE_ADMIN_KUBECONFIG: &str = "/etc/kubernetes/super-admin.conf";

/// What the host-side probe found.
#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ApiProbe {
    /// The apiserver answered the host.
    Reachable,
    /// The host could not reach it, and the node answered its own probe: the
    /// cluster is healthy and the host route is the problem.
    UnreachableButHealthy {
        /// The URL the host was pointed at.
        server: String,
    },
    /// Neither the host nor the node could answer.
    Unreachable {
        /// Why the host failed, in one line.
        reason: String,
    },
}

/// Classify a failed `kubectl` invocation against the management plane.
///
/// The host is only blamed when the node proves the cluster is up; otherwise
/// the failure is reported as the cluster's own.
#[must_use]
pub fn classify_failure(reason: &str, node_healthy: bool, server: &str) -> ApiProbe {
    if node_healthy {
        ApiProbe::UnreachableButHealthy {
            server: server.to_string(),
        }
    } else {
        ApiProbe::Unreachable {
            reason: reason.to_string(),
        }
    }
}

impl ApiProbe {
    /// Whether the failure is the host's route rather than the cluster's.
    #[must_use]
    pub fn host_route(&self) -> bool {
        matches!(self, Self::UnreachableButHealthy { .. })
    }

    /// The operator-facing lines for a failure.
    #[must_use]
    pub fn render(&self) -> Vec<String> {
        match self {
            Self::Reachable => Vec::new(),
            Self::UnreachableButHealthy { server } => vec![
                format!(
                    "the kind management plane is healthy inside its node, but this host cannot \
                     reach {server}"
                ),
                "the host routes the Kind container network somewhere other than the published \
                 port; check `ip route get <node address>` for a VPN or point-to-point interface \
                 that owns 10.89.0.0/24"
                    .to_string(),
                "run the kubectl commands from inside the node for now: podman exec <node> env \
                 KUBECONFIG=/etc/kubernetes/super-admin.conf kubectl ..."
                    .to_string(),
            ],
            Self::Unreachable { reason } => vec![format!(
                "the management apiserver did not answer from the host or from its node: {reason}"
            )],
        }
    }
}

/// What the provider events say about a stalled bring-up.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ClusterApiDiagnosis {
    /// Whether a HypervisorControlPlane reported a network it could not reach.
    pub network_unreachable: bool,
    /// Whether the workload kubeconfig Secret was never published.
    pub kubeconfig_missing: bool,
    /// Whether the HostAgent refused a port its owner still holds.
    pub port_conflict: bool,
    /// The relevant event messages, most recent last.
    pub messages: Vec<String>,
}

impl ClusterApiDiagnosis {
    /// Whether anything is worth reporting.
    #[must_use]
    pub fn stalled(&self) -> bool {
        self.network_unreachable || self.kubeconfig_missing || self.port_conflict
    }

    /// The lines `cluster up` adds to its error.
    #[must_use]
    pub fn render(&self, context: &str) -> Vec<String> {
        let mut lines = Vec::new();
        if self.network_unreachable {
            lines.push(
                "the provider could not reach k8netd's control socket, so no control-plane VM \
                 was created: run `k8labs network setup` and make sure k8netd.service is active \
                 for the user that owns /run/user/<uid>/k8snet/control.sock"
                    .to_string(),
            );
        }
        if self.port_conflict {
            lines.push(
                "the HostAgent refused a port because its inventory still records another owner: \
                 the record survives the object that created it, so a cluster deleted and \
                 re-created under the same name is refused. Recreate with a fresh name \
                 (`clusters.<name>.capi_name`) or clear the record from the HostAgent inventory"
                    .to_string(),
            );
        }
        if self.kubeconfig_missing {
            lines.push(format!(
                "the provider did not publish the workload kubeconfig: a control-plane VM must \
                 start and answer first. The pinned provider image also probes the workload \
                 apiserver on its own loopback ({LOOPBACK_SYMPTOM}); the committed workaround is \
                 `python3 {LOOPBACK_SCRIPT} --context {context}`, run once the control-plane VM \
                 has published its ports"
            ));
        }
        lines.extend(self.messages.iter().map(|message| format!("  {message}")));
        lines
    }
}

/// Classify the management plane's events.
///
/// The events are the cheapest place the provider explains a stall: the
/// controller logs are aggregated by RPC and the Machine conditions only say
/// `provisioned: false`.
#[must_use]
pub fn classify_events(events: &str) -> ClusterApiDiagnosis {
    let mut diagnosis = ClusterApiDiagnosis::default();
    for line in events.lines() {
        let mut relevant = false;
        if line.contains("ensure network") && line.contains(NETWORK_UNREACHABLE) {
            diagnosis.network_unreachable = true;
            relevant = true;
        }
        if line.contains("no control-plane machine with an internal IP") {
            diagnosis.kubeconfig_missing = true;
            relevant = true;
        }
        if line.contains("is owned by") {
            diagnosis.port_conflict = true;
            relevant = true;
        }
        if relevant {
            diagnosis.messages.push(line.trim().to_string());
        }
    }
    diagnosis
}

impl ClusterManager {
    /// Read the management plane's events for this cluster's objects.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when `kubectl` fails; an unreadable event list is
    /// not a bring-up failure, so the caller decides whether to care.
    pub fn diagnose(&self, runner: &dyn CommandRunner) -> Result<ClusterApiDiagnosis, Error> {
        let namespace = self.cluster_config()?.namespace.clone();
        let spec = events_spec(&self.tools.kubectl, &self.tools.context, &namespace);
        let events = runner.run(&spec, None, &self.tools.exec_options())?;
        let mut diagnosis = classify_events(&events);
        if super::workload::workload_kubeconfig_secret(
            runner,
            &self.tools,
            &namespace,
            &self.capi_name()?,
        )
        .is_err()
        {
            diagnosis.kubeconfig_missing = true;
        }
        Ok(diagnosis)
    }

    /// Probe the management plane from the host, then from inside its node.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] only when neither probe could run at all.
    pub fn probe_management_plane(
        &self,
        runner: &dyn CommandRunner,
        node: Option<&str>,
    ) -> Result<ApiProbe, Error> {
        let spec = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &["get", "--raw", "/healthz"],
        );
        let options = self.tools.exec_options();
        let reason = match runner.run(&spec, None, &options) {
            Ok(_) => return Ok(ApiProbe::Reachable),
            Err(error) => one_line(&error.report()),
        };
        let server = self.host_server();
        let node_healthy = node
            .map(|node| self.node_api_answers(runner, node))
            .unwrap_or(false);
        let probe = classify_failure(&reason, node_healthy, &server);
        for line in probe.render() {
            warn!("{line}");
        }
        Ok(probe)
    }

    /// Whether the apiserver answers from inside `node`.
    #[must_use]
    pub fn node_api_answers(&self, runner: &dyn CommandRunner, node: &str) -> bool {
        let script = format!(
            "KUBECONFIG={NODE_ADMIN_KUBECONFIG} kubectl --kubeconfig={NODE_ADMIN_KUBECONFIG} \
             get --raw /healthz"
        );
        let spec = CommandSpec::new(
            self.tools.podman.as_os_str().to_owned(),
            [
                std::ffi::OsString::from("exec"),
                std::ffi::OsString::from(node),
                std::ffi::OsString::from("sh"),
                std::ffi::OsString::from("-c"),
                std::ffi::OsString::from(script),
            ],
        );
        runner.run(&spec, None, &self.tools.exec_options()).is_ok()
    }

    /// The server URL the host kubeconfig points the management context at.
    #[must_use]
    pub fn host_server(&self) -> String {
        let path = std::env::var_os("KUBECONFIG")
            .filter(|value| !value.is_empty())
            .map(PathBuf::from)
            .unwrap_or_else(default_host_kubeconfig);
        let Ok(source) = std::fs::read_to_string(&path) else {
            return format!("<{} unreadable>", path.display());
        };
        let Ok(document) = serde_yaml::from_str::<serde_yaml::Value>(&source) else {
            return format!("<{} unparsable>", path.display());
        };
        let current = document
            .get("current-context")
            .and_then(serde_yaml::Value::as_str)
            .unwrap_or_default();
        document
            .get("contexts")
            .and_then(serde_yaml::Value::as_sequence)
            .and_then(|contexts| {
                contexts.iter().find(|context| {
                    context.get("name").and_then(serde_yaml::Value::as_str) == Some(current)
                })
            })
            .and_then(|context| context.get("context"))
            .and_then(|context| context.get("cluster"))
            .and_then(serde_yaml::Value::as_str)
            .map(|cluster| {
                document
                    .get("clusters")
                    .and_then(serde_yaml::Value::as_sequence)
                    .and_then(|clusters| {
                        clusters.iter().find(|entry| {
                            entry.get("name").and_then(serde_yaml::Value::as_str) == Some(cluster)
                        })
                    })
                    .and_then(|entry| entry.get("cluster"))
                    .and_then(|cluster| cluster.get("server"))
                    .and_then(serde_yaml::Value::as_str)
                    .unwrap_or_default()
                    .to_string()
            })
            .filter(|server| !server.is_empty())
            .unwrap_or_else(|| format!("<no server for context {current}>"))
    }

    /// The fix the diagnosis names, when the committed script is present.
    #[must_use]
    pub fn loopback_script_path(&self) -> Option<PathBuf> {
        let candidate = self.paths.config_dir.join(LOOPBACK_SCRIPT);
        script_exists(&candidate).then_some(candidate)
    }

    /// Whether the lock pins a provider image the workaround is known to apply
    /// to.
    #[must_use]
    pub fn provider_needs_loopback_workaround(lock: &LockFile) -> bool {
        lock.cluster_api_hypervisor.version == KNOWN_AFFECTED_PROVIDER
    }
}

/// Where the host kubeconfig lives when `KUBECONFIG` is unset.
#[must_use]
pub fn default_host_kubeconfig() -> PathBuf {
    std::env::var_os("HOME")
        .filter(|home| !home.is_empty())
        .map(PathBuf::from)
        .unwrap_or_else(|| PathBuf::from("/root"))
        .join(".kube")
        .join("config")
}

/// The first line of a multi-line report.
fn one_line(report: &str) -> String {
    report.lines().next().unwrap_or_default().trim().to_string()
}

/// The provider release the committed workaround was written for.
pub const KNOWN_AFFECTED_PROVIDER: &str = "v0.3.17";

/// Whether `path` is readable, for a message that names a script.
#[must_use]
pub fn script_exists(path: &Path) -> bool {
    path.is_file()
}

/// The `kubectl get events` invocation the diagnosis runs.
#[must_use]
pub fn events_spec(kubectl: &Path, context: &str, namespace: &str) -> CommandSpec {
    kubectl_spec(
        kubectl,
        context,
        &["-n", namespace, "get", "events", "--sort-by=.lastTimestamp"],
    )
}

#[cfg(test)]
#[path = "tests/diagnose.rs"]
mod tests;
