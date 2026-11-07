//! Core library for the k8labs cluster lifecycle CLI.
//!
//! The crate is organised by concern, and later implementation phases extend
//! it without changing the modules defined here:
//!
//! - [`agent`] installs and supervises the HostAgent: TLS material, staged
//!   artifacts, the Quadlet unit, and the user service.
//! - [`config`] parses and validates `k8labs.yaml`.
//! - [`cache`] populates and verifies the lock-keyed artifact cache.
//! - [`error`] defines typed, context-rich errors and their rendering.
//! - [`exec`] runs external tools with a deadline, separated capture, and
//!   secret redaction; [`exec::builders`] renders the exact argv of each tool.
//! - [`lock`] parses the immutable `versions.lock.yaml` dependency lock.
//! - [`locking`] provides the per-cluster advisory lock.
//! - [`network`] creates the workload bridge, its NAT rules, and k8netd.
//! - [`snapshot`] captures the management plane and the workload VMs, restores
//!   them, and recovers from an interrupted run.
//! - [`logging`] initialises the tracing subscriber.
//! - [`progress`] renders bars and spinners, emits the `--json` event stream,
//!   and times long operations; [`progress::json`] fixes the event schema.
//! - [`validation`] checks CAPI manifests against themselves, `k8labs.yaml`,
//!   and `versions.lock.yaml`.
//!
//! ```
//! use k8labs_core::config::Config;
//!
//! let config = Config::from_yaml_str(
//!     r"
//! schema_version: 1
//! default_cluster: k8labs
//! clusters:
//!   k8labs:
//!     kubernetes_version: v1.37.0
//!     control_plane:
//!       cpu: 2
//!       ram: 2048
//!       disk: 20480
//! ",
//! )
//! .expect("configuration is valid");
//! assert_eq!(config.management.context(), "kind-k8labs-mgmt");
//! ```

#![forbid(unsafe_code)]
#![deny(missing_docs)]

pub mod agent;
pub mod cache;
pub mod cluster;
pub mod config;
pub mod error;
pub mod exec;
pub mod lock;
pub mod locking;
pub mod logging;
pub mod network;
pub mod progress;
pub mod snapshot;
pub mod validation;

pub use error::Error;

/// Result alias for k8labs operations.
pub type Result<T, E = Error> = std::result::Result<T, E>;
