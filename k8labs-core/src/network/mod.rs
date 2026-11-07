//! The workload L2 segment presented to the VMs.
//!
//! The network has two halves that are configured together and torn down in
//! reverse order:
//!
//! 1. the **bridge** ([`bridge`]) gives the VMs a real L2 segment and carries
//!    the gateway address;
//! 2. **k8netd** ([`k8netd`]) is the userspace switch that owns the vhost-user
//!    sockets the VMs attach to, and the DHCP, DNS, IPAM, and NAT services the
//!    segment needs.
//!
//! ```text
//! k8labs network setup     -> bridge exists, NAT table loaded, k8netd active
//! k8labs network status    -> inspect only, never mutates
//! k8labs network teardown  -> k8netd stopped, NAT table and bridge removed
//! ```
//!
//! Teardown refuses while interfaces are still attached to the bridge, so a
//! stray `teardown` cannot pull the segment out from under running VMs. The
//! check reads `/sys/class/net/<bridge>/brif`, so it needs no privileges.
//!
//! Bridge creation, address assignment, and nftables changes require
//! `CAP_NET_ADMIN`; k8netd management needs a running user systemd instance.
//! [`NetworkManager`] takes a [`CommandRunner`], so the whole lifecycle is
//! exercisable without either.

pub mod bridge;
pub mod k8netd;

use std::path::PathBuf;

use tracing::{debug, info, warn};

use crate::config::NetworkConfig;
use crate::error::Error;
use crate::exec::CommandSpec;
use crate::exec::MockRecorder;

pub use bridge::{
    discover_wan, parse_default_interface, read_attachments, Bridge, BridgeAttachments, BridgeSpec,
    BridgeState, BridgeStatus,
};
pub use k8netd::{K8netd, K8netdStatus, K8NETD_UNIT};

/// Runs the external tools the network lifecycle needs.
///
/// Implementations receive a fully rendered [`CommandSpec`], so tests assert
/// the exact argv while an operator changes the host.
pub trait CommandRunner {
    /// Run `spec` and return its captured standard output.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when the tool is missing or exits non-zero.
    fn output(&self, spec: &CommandSpec) -> Result<String, Error>;

    /// Run `spec` for its side effects.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when the tool is missing or exits non-zero.
    fn run(&self, spec: &CommandSpec) -> Result<(), Error> {
        self.output(spec).map(|_| ())
    }
}

/// A [`CommandRunner`] that executes the tools.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SystemRunner;

impl SystemRunner {
    /// A runner that executes every invocation.
    #[must_use]
    pub fn new() -> Self {
        Self
    }
}

impl CommandRunner for SystemRunner {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        crate::agent::tls::execute(spec, &[])
    }
}

/// A [`CommandRunner`] that records invocations and can fail them on demand.
///
/// `failing` names a program whose every invocation returns an error carrying
/// `reason`, which is how the teardown refusal and interrupted setup are
/// exercised without privileges.
#[derive(Debug, Clone, Default)]
pub struct RecordingRunner {
    recorder: std::rc::Rc<std::cell::RefCell<MockRecorder>>,
    stdout: std::collections::BTreeMap<String, String>,
    failing: std::collections::BTreeMap<String, String>,
    once: std::cell::RefCell<std::collections::BTreeMap<String, String>>,
    by_verb: std::collections::BTreeMap<String, String>,
}

impl RecordingRunner {
    /// A runner that answers every invocation with empty output.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Answer `program` with `stdout`.
    #[must_use]
    pub fn with_stdout(mut self, program: impl Into<String>, stdout: impl Into<String>) -> Self {
        self.stdout.insert(program.into(), stdout.into());
        self
    }

    /// Fail every invocation of `program` with `reason`.
    #[must_use]
    pub fn failing(mut self, program: impl Into<String>, reason: impl Into<String>) -> Self {
        self.failing.insert(program.into(), reason.into());
        self
    }

    /// Fail only the first invocation of `program` with `reason`.
    #[must_use]
    pub fn failing_first(self, program: impl Into<String>, reason: impl Into<String>) -> Self {
        self.once.borrow_mut().insert(program.into(), reason.into());
        self
    }

    /// Fail the invocation of `program` whose first argument is `verb`.
    #[must_use]
    pub fn failing_address(
        mut self,
        program: impl Into<String>,
        verb: impl Into<String>,
        reason: impl Into<String>,
    ) -> Self {
        self.by_verb
            .insert(format!("{} {}", program.into(), verb.into()), reason.into());
        self
    }

    /// The recorded invocations, in order.
    #[must_use]
    pub fn argv(&self) -> Vec<Vec<String>> {
        self.recorder.borrow().argv()
    }

    /// The recorded argv of `program`, in order.
    #[must_use]
    pub fn argv_of(&self, program: &str) -> Vec<Vec<String>> {
        self.recorder
            .borrow()
            .commands()
            .iter()
            .filter(|command| command.program == program)
            .map(|command| command.args.clone())
            .collect()
    }

    /// The recorded command lines, in order.
    #[must_use]
    pub fn redacted(&self) -> Vec<String> {
        self.recorder
            .borrow()
            .commands()
            .iter()
            .map(|command| command.redacted.clone())
            .collect()
    }
}

impl CommandRunner for RecordingRunner {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        let program = spec.program.to_string_lossy().into_owned();
        self.recorder.borrow_mut().record(
            spec,
            &crate::exec::ExecOptions::new().into_spec(spec.clone()),
        );
        let verb = spec
            .args
            .first()
            .map(|argument| argument.to_string_lossy().into_owned())
            .unwrap_or_default();
        let reason = self
            .failing
            .get(&program)
            .or_else(|| self.by_verb.get(&format!("{program} {verb}")))
            .cloned();
        if let Some(reason) = reason {
            return Err(failure(spec, &reason));
        }
        if let Some(reason) = self.once.borrow_mut().remove(&program) {
            return Err(failure(spec, &reason));
        }
        Ok(self.stdout.get(&program).cloned().unwrap_or_default())
    }
}

/// The error a scripted failure returns.
fn failure(spec: &CommandSpec, reason: &str) -> Error {
    Error::Exec(crate::exec::ExecError::Exit {
        command: spec.redacted(),
        status: "exit code 1".to_string(),
        code: Some(1),
        captured: format!("\n  stderr:\n    {reason}\n"),
    })
}

/// One complete network: the bridge, its NAT table, and k8netd.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NetworkManager {
    bridge: Bridge,
    k8netd: K8netd,
}

impl NetworkManager {
    /// Build the manager for a cluster's network configuration.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when the CIDR or gateway is unusable.
    pub fn new(network: &NetworkConfig, k8netd: K8netd) -> Result<Self, Error> {
        Ok(Self {
            bridge: Bridge::new(BridgeSpec::from_config(network)?),
            k8netd,
        })
    }

    /// Build the manager from an explicit bridge specification.
    #[must_use]
    pub fn with_spec(spec: BridgeSpec, k8netd: K8netd) -> Self {
        Self {
            bridge: Bridge::new(spec),
            k8netd,
        }
    }

    /// Read bridge membership from a different sysfs root, as tests do.
    #[must_use]
    pub fn with_sys_class_net(mut self, root: impl Into<PathBuf>) -> Self {
        self.bridge = self.bridge.with_sys_class_net(root);
        self
    }

    /// The managed bridge.
    #[must_use]
    pub fn bridge(&self) -> &Bridge {
        &self.bridge
    }

    /// The managed k8netd unit.
    #[must_use]
    pub fn k8netd(&self) -> &K8netd {
        &self.k8netd
    }

    /// Create the bridge with its gateway and NAT rules, then start k8netd.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when the bridge cannot be detached before a
    /// forced recreate, and any error raised by the bridge or k8netd steps.
    pub fn setup(&self, runner: &dyn CommandRunner, force: bool) -> Result<SetupReport, Error> {
        if force {
            debug!(bridge = %self.bridge.spec(), "force requested; detach check skipped");
        }
        let state = self.bridge.ensure(runner, force)?;
        self.k8netd.start(runner)?;
        let status = self.status(runner)?;
        info!(
            bridge = %self.bridge.spec(),
            k8netd = %self.k8netd.unit,
            state = ?state,
            "network is up"
        );
        Ok(SetupReport { state, status })
    }

    /// Stop k8netd, remove the NAT table, and delete the bridge.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when interfaces are still attached and
    /// `force` is false, and any error raised by the k8netd or bridge steps.
    pub fn teardown(
        &self,
        runner: &dyn CommandRunner,
        force: bool,
    ) -> Result<TeardownReport, Error> {
        let attachments = self.bridge.attachments_with(runner)?;
        if force {
            debug!(bridge = %self.bridge.spec(), "force requested; detach check skipped");
        } else {
            bridge::require_detachable(&attachments)?;
        }
        if !attachments.is_empty() {
            warn!(
                bridge = %self.bridge.spec(),
                members = ?attachments.members,
                "forcing teardown with attached interfaces"
            );
        }
        self.k8netd.stop(runner)?;
        self.bridge.remove(runner)?;
        info!(bridge = %self.bridge.spec(), "network is down");
        Ok(TeardownReport {
            bridge: self.bridge.spec().name.clone(),
            k8netd: self.k8netd.unit.clone(),
            detached: attachments.members,
        })
    }

    /// Inspect the bridge and k8netd without changing either.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when sysfs cannot be read.
    pub fn status(&self, runner: &dyn CommandRunner) -> Result<NetworkStatus, Error> {
        Ok(NetworkStatus {
            bridge: self.bridge.status(runner)?,
            k8netd: self.k8netd.status(runner),
        })
    }

    /// Whether the bridge exists with its gateway and k8netd is serving.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when sysfs cannot be read.
    pub fn healthy(&self, runner: &dyn CommandRunner) -> Result<bool, Error> {
        let status = self.status(runner)?;
        debug!(
            bridge = %status.bridge.bridge,
            present = status.bridge.present,
            nat = status.bridge.nat,
            k8netd = %status.k8netd.unit,
            active = status.k8netd.active,
            "network health"
        );
        Ok(status.bridge.present && status.bridge.nat && status.k8netd.healthy())
    }
}

/// What `network setup` did.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SetupReport {
    /// Whether the bridge was created, reused, or reconciled.
    pub state: BridgeState,
    /// The state observed after the run.
    pub status: NetworkStatus,
}

/// What `network teardown` removed.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TeardownReport {
    /// The bridge that was removed.
    pub bridge: String,
    /// The k8netd unit that was stopped.
    pub k8netd: String,
    /// Interfaces that were attached when teardown ran.
    pub detached: Vec<String>,
}

/// The network as reported by `k8labs network status`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct NetworkStatus {
    /// Bridge state.
    pub bridge: BridgeStatus,
    /// k8netd state.
    pub k8netd: K8netdStatus,
}

impl NetworkStatus {
    /// Whether the network is ready for workload VMs.
    #[must_use]
    pub fn healthy(&self) -> bool {
        self.bridge.present && self.bridge.nat && self.k8netd.healthy()
    }

    /// One human-readable line per observed component.
    #[must_use]
    pub fn lines(&self) -> Vec<String> {
        let bridge = if self.bridge.present {
            format!("present with gateway {}", self.bridge.gateway)
        } else {
            "absent".to_string()
        };
        let nat = if self.bridge.nat { "loaded" } else { "missing" };
        let members = if self.bridge.members.is_empty() {
            "none".to_string()
        } else {
            self.bridge.members.join(", ")
        };
        vec![
            format!("bridge {}: {bridge}", self.bridge.bridge),
            format!("NAT rules: {nat}"),
            format!("attached interfaces: {members}"),
            format!(
                "k8netd {}: {}",
                self.k8netd.unit,
                if self.k8netd.active {
                    "active"
                } else {
                    "inactive"
                }
            ),
        ]
    }
}

#[cfg(test)]
mod tests;
