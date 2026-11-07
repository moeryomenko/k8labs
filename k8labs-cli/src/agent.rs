//! Implementation of `k8labs agent install|start|status|logs|health`.
//!
//! The commands are thin: they resolve the HostAgent directories from the
//! configuration, load the immutable lock, and call
//! [`k8labs_core::agent`]. All installation semantics — the verified cache
//! check, `/dev/kvm`, the Kind-network address, TLS material, the SSH key,
//! staged artifacts, the Quadlet unit, and `settings.json` — live in the
//! library so the CLI and the Python toolchain cannot drift apart.

use std::path::{Path, PathBuf};
use std::process::Command;

use k8labs_core::agent::{self, AgentHealth, InstallOptions, SystemRunner, SERVICE_NAME};
use k8labs_core::config::{expand_path, Config};
use k8labs_core::error::Error;
use k8labs_core::lock::LockFile;
use serde::Serialize;
use tracing::info;

use crate::cli::{
    AgentHealthArgs, AgentInstallArgs, AgentLogsArgs, AgentStartArgs, AgentStatusArgs, OutputFormat,
};
use crate::dispatch::Context;

/// Directory the HostAgent API sockets live in.
pub const API_SOCKET_ROOT: &str = "/tmp/ch-capi";
/// Default number of journal lines `agent logs` prints.
pub const DEFAULT_LOG_LINES: usize = 200;

/// The report printed by `k8labs agent install`.
#[derive(Debug, Serialize)]
struct InstallReport {
    address: String,
    image: String,
    cache: String,
    ca: String,
    server: String,
    manager: String,
    unit: String,
    settings: String,
    ssh_public_key: String,
    staged_images: usize,
}

/// The report printed by `k8labs agent status` and `agent health`.
#[derive(Debug, Serialize)]
struct HealthReport {
    healthy: bool,
    address: String,
    active: bool,
    certificate: bool,
    manifest: bool,
    unit: Option<String>,
    problems: Vec<String>,
}

/// The HostAgent configuration and state root.
///
/// # Errors
///
/// Returns [`Error::Validation`] when `~` cannot be expanded.
fn agent_root(context: &Context) -> Result<PathBuf, Error> {
    let root = context.resolve(&context.loaded.config.global.agent_config_dir)?;
    if root.parent().is_none() {
        return Err(Error::Agent(
            "HostAgent configuration directory must not be the filesystem root".to_string(),
        ));
    }
    Ok(root)
}

/// The verified artifact cache root.
fn cache_root(context: &Context) -> Result<PathBuf, Error> {
    context.resolve(context.loaded.config.cache_root())
}

/// The working directory the baked build outputs are read from.
fn build_root(context: &Context) -> PathBuf {
    context.working_dir.clone()
}

/// Load the immutable lock named by the configuration.
fn load_lock(context: &Context) -> Result<LockFile, Error> {
    let path = context.resolve(&context.loaded.config.management.lock_file)?;
    LockFile::load(&path)
}

/// `k8labs agent install`.
///
/// # Errors
///
/// Returns the first failing installation step's error.
pub fn install(context: &Context, args: &AgentInstallArgs) -> Result<(), Error> {
    let config: &Config = &context.loaded.config;
    let lock = load_lock(context)?;
    let options = InstallOptions {
        root: agent_root(context)?,
        cache_root: cache_root(context)?,
        build_root: build_root(context),
        socket_root: expand_path(Path::new(API_SOCKET_ROOT))?,
        address_override: std::env::var(agent::ADDRESS_VARIABLE).ok(),
        force_tls: args.force_tls,
    };
    let report = agent::install(&SystemRunner::new(), config, &lock, &options)?;
    let summary = InstallReport {
        address: report.address.to_string(),
        image: report.image.clone(),
        cache: report.cache.display().to_string(),
        ca: report.certificates.ca.to_string(),
        server: report.certificates.server.to_string(),
        manager: report.certificates.manager.to_string(),
        unit: report.unit.display().to_string(),
        settings: report.settings.display().to_string(),
        ssh_public_key: report.ssh_public_key.display().to_string(),
        staged_images: report.manifest.images.len(),
    };
    println!("rendered HostAgent service: {}", summary.unit);
    println!("  address: {}", summary.address);
    println!("  image: {}", summary.image);
    println!(
        "  TLS: CA {}, server {}, manager {}",
        summary.ca, summary.server, summary.manager
    );
    println!(
        "  staged {} image(s) and firmware from {}",
        summary.staged_images, summary.cache
    );
    info!(unit = %summary.unit, "HostAgent installed");
    Ok(())
}

/// `k8labs agent start`.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the agent is not installed and [`Error::Exec`]
/// when systemctl fails.
pub fn start(context: &Context, args: &AgentStartArgs) -> Result<(), Error> {
    let root = agent_root(context)?;
    if args.reinstall {
        install(context, &AgentInstallArgs { force_tls: false })?;
    }
    // The socket root lives under `/tmp`; recreate it before the unit is
    // restarted, because the Quadlet binds it and a missing host path fails
    // container create. A settings file from before the root was recorded
    // falls back to the default inside `read_settings`.
    let socket_root = agent::ensure_recorded_api_socket_root(&root)?;
    let unit = agent::start(&SystemRunner::new(), &root)?;
    println!("HostAgent service started from {}", unit.display());
    println!("  API socket root: {}", socket_root.display());
    Ok(())
}

/// `k8labs agent status`.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the agent is not installed.
pub fn status(context: &Context, args: &AgentStatusArgs, json: bool) -> Result<(), Error> {
    let root = agent_root(context)?;
    let health = agent::check(&SystemRunner::new(), &root)?;
    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    render(&health, wants_json)
}

/// `k8labs agent health`.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the agent is not installed.
pub fn health(context: &Context, _args: &AgentHealthArgs) -> Result<(), Error> {
    let root = agent_root(context)?;
    let health = agent::check(&SystemRunner::new(), &root)?;
    render(&health, false)?;
    if health.healthy() {
        Ok(())
    } else {
        Err(Error::Agent(health.problems.join("; ")))
    }
}

/// Print the health report in the requested shape.
fn render(health: &AgentHealth, json: bool) -> Result<(), Error> {
    let report = HealthReport {
        healthy: health.healthy(),
        address: health.address.clone(),
        active: health.active,
        certificate: health.certificate,
        manifest: health.manifest,
        unit: health.unit.as_ref().map(|unit| unit.display().to_string()),
        problems: health.problems.clone(),
    };
    if json {
        let rendered = serde_json::to_string_pretty(&report)
            .map_err(|error| Error::Agent(format!("failed to render agent status: {error}")))?;
        println!("{rendered}");
        return Ok(());
    }
    let state = if report.healthy {
        "healthy"
    } else {
        "degraded"
    };
    println!("HostAgent: {state} at {}", report.address);
    println!(
        "  service: {}",
        if report.active { "active" } else { "inactive" }
    );
    println!(
        "  TLS inputs: {}",
        if report.certificate {
            "present"
        } else {
            "missing"
        }
    );
    println!(
        "  artifact manifest: {}",
        if report.manifest {
            "present"
        } else {
            "missing"
        }
    );
    if let Some(unit) = &report.unit {
        println!("  unit: {unit}");
    }
    for problem in &report.problems {
        println!("  - {problem}");
    }
    Ok(())
}

/// `k8labs agent logs`.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the journal cannot be read.
pub fn logs(_context: &Context, args: &AgentLogsArgs) -> Result<(), Error> {
    let lines = args.lines.unwrap_or(DEFAULT_LOG_LINES);
    let mut command = Command::new("journalctl");
    command
        .args(["--user", "-u", &format!("{SERVICE_NAME}.service")])
        .arg("--lines")
        .arg(lines.to_string())
        .arg("--no-pager");
    if args.follow {
        command.arg("--follow");
    }
    let status = command.status().map_err(|source| {
        Error::io(
            k8labs_core::error::IoOp::Read,
            Path::new("journalctl"),
            source,
        )
    })?;
    if status.success() {
        return Ok(());
    }
    Err(Error::Agent(format!(
        "failed to read {SERVICE_NAME} logs: journalctl exited with {}",
        status
            .code()
            .map_or_else(|| "a signal".to_string(), |code| format!("code {code}"))
    )))
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn install_report_renders_certificate_states() {
        let report = InstallReport {
            address: "10.89.0.2".to_string(),
            image: "ghcr.io/example/provider@sha256:abc".to_string(),
            cache: "/cache/locks/abc".to_string(),
            ca: "created".to_string(),
            server: "reissued".to_string(),
            manager: "reused".to_string(),
            unit: "/units/agent.container".to_string(),
            settings: "/root/settings.json".to_string(),
            ssh_public_key: "/root/ssh/id_ed25519.pub".to_string(),
            staged_images: 2,
        };
        let rendered = serde_json::to_string(&report).expect("report renders");
        assert!(rendered.contains("\"server\":\"reissued\""), "{rendered}");
        assert!(rendered.contains("\"staged_images\":2"), "{rendered}");
    }

    #[test]
    fn health_report_marks_degraded_agents() {
        let health = AgentHealth {
            address: "10.89.0.2".to_string(),
            active: false,
            certificate: true,
            manifest: false,
            unit: Some(PathBuf::from("/unit.container")),
            problems: vec!["missing HostAgent input: manifest.json".to_string()],
        };
        assert!(!health.healthy());
        render(&health, false).expect("renders");
        render(&health, true).expect("renders as json");
    }
}
