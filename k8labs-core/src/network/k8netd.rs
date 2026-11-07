//! k8netd as a systemd user service.
//!
//! k8netd is the userspace vhost-user L2 switch the workload VMs attach to. It
//! runs unprivileged, as a user unit, and publishes its control socket under
//! `<XDG_RUNTIME_DIR>/k8snet`. The CLI only starts, stops, and queries it
//! through `systemctl --user`; it never runs k8netd itself.
//!
//! ```text
//! systemctl --user start k8netd.service
//! systemctl --user stop k8netd.service
//! systemctl --user is-active --quiet k8netd.service
//! ```

use std::path::{Path, PathBuf};

use tracing::{debug, info};

use crate::error::Error;
use crate::exec::CommandSpec;

use super::CommandRunner;

/// Default name of the k8netd user unit.
pub const K8NETD_UNIT: &str = "k8netd.service";
/// Socket file k8netd publishes in its runtime directory.
pub const CONTROL_SOCKET: &str = "control.sock";
/// Runtime directory k8netd owns beneath `XDG_RUNTIME_DIR`.
pub const RUNTIME_DIRECTORY: &str = "k8snet";

/// The k8netd user unit and the runtime directory it publishes.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct K8netd {
    /// Unit name, `k8netd.service` by default.
    pub unit: String,
    /// `XDG_RUNTIME_DIR`.
    pub runtime_dir: PathBuf,
}

impl Default for K8netd {
    /// The default unit under `/run/user/<uid>`, replaced by
    /// [`K8netd::from_environment`] when the environment names another root.
    fn default() -> Self {
        Self {
            unit: K8NETD_UNIT.to_string(),
            runtime_dir: PathBuf::from("/run/user/0"),
        }
    }
}

impl K8netd {
    /// A `k8netd.service` unit publishing beneath `runtime_dir`.
    #[must_use]
    pub fn new(runtime_dir: impl Into<PathBuf>) -> Self {
        Self {
            unit: K8NETD_UNIT.to_string(),
            runtime_dir: runtime_dir.into(),
        }
    }

    /// Resolve the unit and `XDG_RUNTIME_DIR` from the environment.
    #[must_use]
    pub fn from_environment(unit: Option<&str>) -> Self {
        let runtime_dir = std::env::var_os("XDG_RUNTIME_DIR")
            .filter(|value| !value.is_empty())
            .map_or_else(
                || PathBuf::from(format!("/run/user/{}", unix_uid())),
                PathBuf::from,
            );
        Self {
            unit: unit.unwrap_or(K8NETD_UNIT).to_string(),
            runtime_dir,
        }
    }

    /// The runtime directory k8netd publishes.
    #[must_use]
    pub fn directory(&self) -> PathBuf {
        self.runtime_dir.join(RUNTIME_DIRECTORY)
    }

    /// The control socket path.
    #[must_use]
    pub fn socket(&self) -> PathBuf {
        self.directory().join(CONTROL_SOCKET)
    }

    /// The `systemctl --user start <unit>` argv.
    #[must_use]
    pub fn start_args(&self) -> Vec<String> {
        systemctl_args(["start", &self.unit])
    }

    /// The `systemctl --user stop <unit>` argv.
    #[must_use]
    pub fn stop_args(&self) -> Vec<String> {
        systemctl_args(["stop", &self.unit])
    }

    /// The `systemctl --user is-active --quiet <unit>` argv.
    #[must_use]
    pub fn is_active_args(&self) -> Vec<String> {
        systemctl_args(["is-active", "--quiet", &self.unit])
    }

    /// Start the unit.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when systemctl reports the unit cannot start.
    pub fn start(&self, runner: &dyn CommandRunner) -> Result<(), Error> {
        runner
            .run(&systemctl_spec(&self.start_args()))
            .map_err(|error| {
                Error::Network(format!(
                    "failed to start {}: {error}; is k8netd installed as a user unit?",
                    self.unit
                ))
            })?;
        info!(unit = %self.unit, "k8netd started");
        Ok(())
    }

    /// Stop the unit. A unit that is not running is already stopped.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Network`] when systemctl cannot stop the unit.
    pub fn stop(&self, runner: &dyn CommandRunner) -> Result<(), Error> {
        match runner.run(&systemctl_spec(&self.stop_args())) {
            Ok(()) => debug!(unit = %self.unit, "k8netd stopped"),
            // Stopping a unit that was never started is the desired end state.
            Err(error) if error.to_string().contains("is not loaded") => {
                debug!(unit = %self.unit, "k8netd was not loaded");
            }
            Err(error) if error.to_string().contains("not loaded") => {
                debug!(unit = %self.unit, "k8netd was not loaded");
            }
            Err(error) => {
                return Err(Error::Network(format!(
                    "failed to stop {}: {error}",
                    self.unit
                )))
            }
        }
        Ok(())
    }

    /// Whether the unit reports active.
    #[must_use]
    pub fn is_active(&self, runner: &dyn CommandRunner) -> bool {
        runner.run(&systemctl_spec(&self.is_active_args())).is_ok()
    }

    /// Whether the control socket exists.
    #[must_use]
    pub fn socket_present(&self) -> bool {
        self.socket().exists()
    }

    /// The unit state reported by `network status`.
    #[must_use]
    pub fn status(&self, runner: &dyn CommandRunner) -> K8netdStatus {
        K8netdStatus {
            unit: self.unit.clone(),
            active: self.is_active(runner),
            socket: self.socket(),
            socket_present: self.socket_present(),
        }
    }
}

/// k8netd as reported by `network status`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct K8netdStatus {
    /// The unit name.
    pub unit: String,
    /// Whether the unit reports active.
    pub active: bool,
    /// The control socket path.
    pub socket: PathBuf,
    /// Whether the control socket exists.
    pub socket_present: bool,
}

impl K8netdStatus {
    /// Whether the unit is active and its socket exists, which is what the
    /// HostAgent needs before it can start.
    #[must_use]
    pub fn healthy(&self) -> bool {
        self.active && self.socket_present
    }

    /// The socket directory, for mounting into the agent.
    #[must_use]
    pub fn directory(&self) -> Option<&Path> {
        self.socket.parent()
    }
}

/// Render a `systemctl` invocation.
fn systemctl_spec(args: &[String]) -> CommandSpec {
    CommandSpec::new(
        "systemctl",
        args.iter()
            .map(std::ffi::OsString::from)
            .collect::<Vec<_>>(),
    )
}

fn systemctl_args<const N: usize>(args: [&str; N]) -> Vec<String> {
    std::iter::once("--user")
        .chain(args)
        .map(str::to_string)
        .collect()
}

/// The calling user's numeric id, taken from `$XDG_RUNTIME_DIR` or `$UID`.
fn unix_uid() -> u32 {
    if let Some(uid) = std::env::var_os("UID").and_then(|value| value.to_str()?.parse().ok()) {
        return uid;
    }
    std::env::var("XDG_RUNTIME_DIR")
        .unwrap_or_default()
        .rsplit('/')
        .next()
        .and_then(|name| name.parse().ok())
        .unwrap_or(1000)
}

#[cfg(test)]
mod tests;
