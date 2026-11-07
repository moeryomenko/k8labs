//! Rendering of the HostAgent Quadlet unit.
//!
//! This is a faithful port of `write_quadlet()` in `scripts/host_agent.py`. The
//! unit is a Podman Quadlet container under the user systemd directory, and the
//! rendered text is byte-compatible with the Python toolchain so re-installing
//! with either implementation produces the same file.
//!
//! The unit is deliberately narrow: every host input is a single explicit
//! volume, the container is read-only, gains no privileges, and drops every
//! capability. `Image=` is the digest-pinned provider reference from the lock
//! and `Pull=never` keeps the agent from reaching a registry at start time.

use std::env;
use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use tracing::info;

use super::staging::StagedPaths;
use crate::error::{Error, IoOp};

/// Name of the user unit, without its `.container` suffix.
pub const SERVICE_NAME: &str = "k8labs-hypervisor-agent";
/// Port the agent's mTLS listener binds inside the container.
pub const LISTEN_PORT: u16 = 9444;
/// Directory the agent API sockets live in on the host.
pub const API_SOCKET_ROOT: &str = "/tmp/ch-capi";
/// Mode of the API socket root: owner read/write/traverse, group traverse.
pub const API_SOCKET_ROOT_MODE: u32 = 0o750;
/// Entrypoint inside the provider image.
pub const ENTRYPOINT: &str = "/usr/local/bin/hypervisor-agent";
/// Node identity the agent reports.
pub const NODE_ID: &str = "k8labs-host";
/// Program the quadlet needs on `PATH` at install time.
pub const CLOUD_HYPERVISOR_PROGRAM: &str = "cloud-hypervisor";
/// Mode of the rendered unit: readable, never executable.
pub const UNIT_MODE: u32 = 0o644;

/// Everything the unit renderer needs that is not derived from the root.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct QuadletInputs {
    /// Digest-pinned provider image reference.
    pub image: String,
    /// HostAgent address assigned on the Kind network.
    pub address: String,
    /// HostAgent configuration root, holding `tls/`.
    pub root: PathBuf,
    /// Absolute paths of the staged tree.
    pub paths: StagedPaths,
    /// `XDG_CONFIG_HOME`, or `~/.config` when unset.
    pub xdg_config: PathBuf,
    /// `XDG_RUNTIME_DIR`, or `/run/user/<uid>` when unset.
    pub runtime_dir: PathBuf,
    /// Resolved path of `cloud-hypervisor`.
    pub cloud_hypervisor: String,
    /// User systemd unit directory the agent writes provider state into.
    pub unit_dir: PathBuf,
}

impl QuadletInputs {
    /// Resolve the host environment the way the Python toolchain does.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Agent`] when `HOME` is unset and `XDG_CONFIG_HOME` is
    /// absent, because the unit directory cannot then be placed.
    pub fn from_environment(
        image: impl Into<String>,
        address: impl Into<String>,
        root: &Path,
        paths: StagedPaths,
        cloud_hypervisor: impl Into<String>,
    ) -> Result<Self, Error> {
        let config_home = match env::var_os("XDG_CONFIG_HOME") {
            Some(value) if !value.is_empty() => PathBuf::from(value),
            _ => home()?.join(".config"),
        };
        let runtime_dir = match env::var_os("XDG_RUNTIME_DIR") {
            Some(value) if !value.is_empty() => PathBuf::from(value),
            _ => PathBuf::from(format!("/run/user/{}", unix_uid())),
        };
        Ok(Self {
            image: image.into(),
            address: address.into(),
            root: root.to_path_buf(),
            paths,
            unit_dir: config_home.join("systemd").join("user"),
            xdg_config: config_home.clone(),
            runtime_dir,
            cloud_hypervisor: cloud_hypervisor.into(),
        })
    }

    /// Path of the rendered unit.
    #[must_use]
    pub fn unit_path(&self) -> PathBuf {
        self.xdg_config
            .join("containers")
            .join("systemd")
            .join(format!("{SERVICE_NAME}.container"))
    }

    /// Directory the unit is written into.
    #[must_use]
    pub fn unit_directory(&self) -> PathBuf {
        self.xdg_config.join("containers").join("systemd")
    }

    /// The user D-Bus socket the agent receives.
    #[must_use]
    pub fn dbus_socket(&self) -> PathBuf {
        self.runtime_dir.join("bus")
    }

    /// The k8netd runtime directory the agent receives.
    #[must_use]
    pub fn k8netd_directory(&self) -> PathBuf {
        self.runtime_dir.join("k8snet")
    }

    /// The k8netd control socket.
    #[must_use]
    pub fn k8netd_socket(&self) -> PathBuf {
        self.k8netd_directory().join("control.sock")
    }
}

fn home() -> Result<PathBuf, Error> {
    env::var_os("HOME")
        .filter(|value| !value.is_empty())
        .map(PathBuf::from)
        .ok_or_else(|| {
            Error::Agent("cannot resolve the HostAgent unit directory: HOME is not set".to_string())
        })
}

/// The calling user's numeric id, read from `$XDG_RUNTIME_DIR`'s owner name
/// when available, otherwise from the `UID` environment.
fn unix_uid() -> u32 {
    if let Some(uid) = env::var_os("UID").and_then(|value| value.to_str()?.parse().ok()) {
        return uid;
    }
    let runtime = env::var("XDG_RUNTIME_DIR").unwrap_or_default();
    runtime
        .rsplit('/')
        .next()
        .and_then(|name| name.parse().ok())
        .unwrap_or(1000)
}

/// Render the unit text.
///
/// Every line is emitted in the order the Python toolchain writes it, so a
/// byte comparison against a Python-rendered unit is meaningful.
#[must_use]
pub fn render(inputs: &QuadletInputs) -> String {
    let tls = inputs.root.join("tls");
    let dbus = inputs.dbus_socket();
    let k8netd = inputs.k8netd_directory();
    let k8netd_socket = inputs.k8netd_socket();
    let socket_root = Path::new(API_SOCKET_ROOT);
    let state = &inputs.paths.state;
    let images = &inputs.paths.images;
    let firmware = &inputs.paths.firmware;
    let manifest = &inputs.paths.manifest;
    let vms = &inputs.paths.vms;
    let unit_dir = &inputs.unit_dir;

    let mut text = String::new();
    text.push_str("[Unit]\n");
    text.push_str("Description=k8labs Hypervisor HostAgent\n");
    text.push_str("After=network-online.target\n");
    text.push_str("Wants=network-online.target\n\n");
    text.push_str("[Container]\n");
    text.push_str(&format!("Image={}\n", inputs.image));
    text.push_str("Pull=never\n");
    text.push_str("Network=kind\n");
    text.push_str(&format!("IP={}\n", inputs.address));
    text.push_str(&format!("Entrypoint={ENTRYPOINT}\n"));
    text.push_str("User=0\n");
    text.push_str(&format!(
        "Volume={}:/tls/server/tls.crt:ro\n",
        tls.join("server.crt").display()
    ));
    text.push_str(&format!(
        "Volume={}:/tls/server/tls.key:ro\n",
        tls.join("server.key").display()
    ));
    text.push_str(&format!(
        "Volume={}:/tls/ca/ca.crt:ro\n",
        tls.join("ca.crt").display()
    ));
    text.push_str(&format!("Volume={}:/state:rw\n", state.display()));
    text.push_str(&format!("Volume={}:/state/images:ro\n", images.display()));
    text.push_str(&format!(
        "Volume={}:/state/firmware:ro\n",
        firmware.display()
    ));
    text.push_str(&format!(
        "Volume={}:/state/manifest.json:ro\n",
        manifest.display()
    ));
    text.push_str("Volume=/dev/kvm:/dev/kvm:rw\n");
    text.push_str(&format!(
        "Volume={}:{}:rw\n",
        dbus.display(),
        dbus.display()
    ));
    text.push_str(&format!(
        "Volume={}:{}:rw\n",
        k8netd.display(),
        k8netd.display()
    ));
    text.push_str(&format!(
        "Volume={}:{}:rw\n",
        socket_root.display(),
        socket_root.display()
    ));
    text.push_str(&format!(
        "Volume={}:{}:ro\n",
        state.display(),
        state.display()
    ));
    text.push_str(&format!("Volume={}:{}:rw\n", vms.display(), vms.display()));
    text.push_str(&format!(
        "Volume={}:{}:rw\n",
        unit_dir.display(),
        unit_dir.display()
    ));
    text.push_str("ReadOnly=true\n");
    text.push_str("NoNewPrivileges=true\n");
    text.push_str("DropCapability=all\n");
    text.push_str("SecurityLabelDisable=false\n");
    text.push_str(&format!(
        "Exec=--listen=0.0.0.0:{LISTEN_PORT} --node-id={NODE_ID} "
    ));
    text.push_str("--tls-cert-dir=/tls/server --client-ca=/tls/ca/ca.crt ");
    text.push_str("--inventory=/state/inventory.db ");
    text.push_str(&format!(
        "--user-dbus-address=unix:path={} --kvm=/dev/kvm ",
        dbus.display()
    ));
    text.push_str(&format!("--k8netd-socket={} ", k8netd_socket.display()));
    text.push_str(&format!("--artifact-root={} ", vms.display()));
    text.push_str(&format!("--base-image-root={} ", images.display()));
    text.push_str(&format!("--firmware-root={} ", firmware.display()));
    text.push_str(&format!("--artifact-manifest={} ", manifest.display()));
    text.push_str(&format!("--unit-dir={} ", unit_dir.display()));
    text.push_str(&format!(
        "--cloud-hypervisor={}\n\n",
        inputs.cloud_hypervisor
    ));
    text.push_str("[Service]\n");
    text.push_str("Restart=always\n");
    text.push_str("RestartSec=3\n\n");
    text.push_str("[Install]\n");
    text.push_str("WantedBy=default.target\n");
    text
}

/// `shutil.which` for the `PATH` the installer inherits.
#[must_use]
pub fn which(program: &str) -> Option<PathBuf> {
    let path = Path::new(program);
    if path.components().count() > 1 {
        return path.is_file().then(|| path.to_path_buf());
    }
    let paths = env::var_os("PATH")?;
    env::split_paths(&paths)
        .map(|directory| directory.join(program))
        .find(|candidate| candidate.is_file())
}

/// Check the host inputs the unit refers to.
///
/// # Errors
///
/// Returns [`Error::Agent`] naming the first missing input, matching the
/// Python toolchain's messages so operators see the same instructions.
pub fn preflight(inputs: &QuadletInputs) -> Result<(), Error> {
    let dbus = inputs.dbus_socket();
    if !dbus.exists() {
        return Err(Error::Agent(format!(
            "required user D-Bus socket is unavailable: {}",
            dbus.display()
        )));
    }
    let k8netd = inputs.k8netd_directory();
    if !k8netd.is_dir() {
        return Err(Error::Agent(format!(
            "required k8netd directory is unavailable: {}",
            k8netd.display()
        )));
    }
    if which(&inputs.cloud_hypervisor).is_none() {
        return Err(Error::Agent(format!(
            "{CLOUD_HYPERVISOR_PROGRAM} is required by the HostAgent"
        )));
    }
    Ok(())
}

/// Create the user systemd directory the agent writes provider state into.
///
/// # Errors
///
/// Returns [`Error::Io`] when the directory cannot be created.
pub fn ensure_unit_directory(inputs: &QuadletInputs) -> Result<(), Error> {
    fs::create_dir_all(&inputs.unit_dir)
        .map_err(|source| Error::io(IoOp::CreateDir, &inputs.unit_dir, source))
}

/// Render the unit, check the host inputs, and install it.
///
/// # Errors
///
/// Returns [`Error::Agent`] when a required host input is missing and
/// [`Error::Io`] when the unit cannot be written.
pub fn write(inputs: &QuadletInputs) -> Result<PathBuf, Error> {
    preflight(inputs)?;
    let directory = inputs.unit_directory();
    fs::create_dir_all(&directory)
        .map_err(|source| Error::io(IoOp::CreateDir, &directory, source))?;
    let unit = inputs.unit_path();
    fs::write(&unit, render(inputs)).map_err(|source| Error::io(IoOp::Write, &unit, source))?;
    fs::set_permissions(&unit, fs::Permissions::from_mode(UNIT_MODE))
        .map_err(|source| Error::io(IoOp::Write, &unit, source))?;
    ensure_unit_directory(inputs)?;
    info!(unit = %unit.display(), "rendered HostAgent service");
    Ok(unit)
}

#[cfg(test)]
mod tests {
    use super::*;

    /// The fixture mirrors the layout the Python toolchain renders for a lab
    /// user, so the expected text below is the Python output verbatim.
    fn inputs() -> QuadletInputs {
        let root = PathBuf::from("/home/user/.config/k8labs/host-agent");
        let state = root.join("state");
        QuadletInputs {
            image: "ghcr.io/example/cluster-api-hypervisor:v0.3.17@sha256:abc".to_string(),
            address: "10.89.0.2".to_string(),
            paths: StagedPaths {
                images: state.join("images"),
                firmware: state.join("firmware"),
                vms: state.join("vms"),
                manifest: state.join("manifest.json"),
                state,
            },
            root,
            xdg_config: PathBuf::from("/home/user/.config"),
            runtime_dir: PathBuf::from("/run/user/1000"),
            cloud_hypervisor: "/usr/bin/cloud-hypervisor".to_string(),
            unit_dir: PathBuf::from("/home/user/.config/systemd/user"),
        }
    }

    const EXPECTED: &str = "\
[Unit]
Description=k8labs Hypervisor HostAgent
After=network-online.target
Wants=network-online.target

[Container]
Image=ghcr.io/example/cluster-api-hypervisor:v0.3.17@sha256:abc
Pull=never
Network=kind
IP=10.89.0.2
Entrypoint=/usr/local/bin/hypervisor-agent
User=0
Volume=/home/user/.config/k8labs/host-agent/tls/server.crt:/tls/server/tls.crt:ro
Volume=/home/user/.config/k8labs/host-agent/tls/server.key:/tls/server/tls.key:ro
Volume=/home/user/.config/k8labs/host-agent/tls/ca.crt:/tls/ca/ca.crt:ro
Volume=/home/user/.config/k8labs/host-agent/state:/state:rw
Volume=/home/user/.config/k8labs/host-agent/state/images:/state/images:ro
Volume=/home/user/.config/k8labs/host-agent/state/firmware:/state/firmware:ro
Volume=/home/user/.config/k8labs/host-agent/state/manifest.json:/state/manifest.json:ro
Volume=/dev/kvm:/dev/kvm:rw
Volume=/run/user/1000/bus:/run/user/1000/bus:rw
Volume=/run/user/1000/k8snet:/run/user/1000/k8snet:rw
Volume=/tmp/ch-capi:/tmp/ch-capi:rw
Volume=/home/user/.config/k8labs/host-agent/state:/home/user/.config/k8labs/host-agent/state:ro
Volume=/home/user/.config/k8labs/host-agent/state/vms:/home/user/.config/k8labs/host-agent/state/vms:rw
Volume=/home/user/.config/systemd/user:/home/user/.config/systemd/user:rw
ReadOnly=true
NoNewPrivileges=true
DropCapability=all
SecurityLabelDisable=false
Exec=--listen=0.0.0.0:9444 --node-id=k8labs-host --tls-cert-dir=/tls/server --client-ca=/tls/ca/ca.crt --inventory=/state/inventory.db --user-dbus-address=unix:path=/run/user/1000/bus --kvm=/dev/kvm --k8netd-socket=/run/user/1000/k8snet/control.sock --artifact-root=/home/user/.config/k8labs/host-agent/state/vms --base-image-root=/home/user/.config/k8labs/host-agent/state/images --firmware-root=/home/user/.config/k8labs/host-agent/state/firmware --artifact-manifest=/home/user/.config/k8labs/host-agent/state/manifest.json --unit-dir=/home/user/.config/systemd/user --cloud-hypervisor=/usr/bin/cloud-hypervisor

[Service]
Restart=always
RestartSec=3

[Install]
WantedBy=default.target
";

    #[test]
    fn test_quadlet_render_is_byte_identical_to_the_python_toolchain() {
        assert_eq!(render(&inputs()), EXPECTED);
    }

    #[test]
    fn rendered_unit_has_the_exact_section_order() {
        let text = render(&inputs());
        let sections: Vec<&str> = text.lines().filter(|line| line.starts_with('[')).collect();
        assert_eq!(
            sections,
            vec!["[Unit]", "[Container]", "[Service]", "[Install]"]
        );
        assert!(text.ends_with("WantedBy=default.target\n"));
        assert_eq!(text, EXPECTED);
        // The Exec line is the only line carrying the argument list, and it
        // never wraps.
        let exec: Vec<&str> = text
            .lines()
            .filter(|line| line.starts_with("Exec="))
            .collect();
        assert_eq!(exec.len(), 1, "{exec:?}");
        assert_eq!(
            exec[0],
            EXPECTED
                .lines()
                .find(|line| line.starts_with("Exec="))
                .expect("Exec line")
        );
    }

    #[test]
    fn rendered_unit_pins_the_security_context() {
        let text = render(&inputs());
        for line in [
            "Pull=never",
            "Network=kind",
            "IP=10.89.0.2",
            "User=0",
            "ReadOnly=true",
            "NoNewPrivileges=true",
            "DropCapability=all",
            "Restart=always",
            "RestartSec=3",
            "Volume=/dev/kvm:/dev/kvm:rw",
        ] {
            assert!(text.lines().any(|candidate| candidate == line), "{line}");
        }
        assert_eq!(
            text.lines()
                .filter(|line| line.starts_with("Volume="))
                .count(),
            14
        );
        assert!(text.contains(&format!("--listen=0.0.0.0:{LISTEN_PORT}")));
        assert!(text.contains("--client-ca=/tls/ca/ca.crt"));
        assert!(text.contains(&format!(
            "--k8netd-socket={}",
            inputs().k8netd_socket().display()
        )));
    }

    #[test]
    fn unit_paths_follow_the_xdg_layout() {
        let inputs = inputs();
        assert_eq!(
            inputs.unit_path(),
            PathBuf::from(
                "/home/user/.config/containers/systemd/k8labs-hypervisor-agent.container"
            )
        );
        assert_eq!(inputs.dbus_socket(), PathBuf::from("/run/user/1000/bus"));
        assert_eq!(
            inputs.k8netd_directory(),
            PathBuf::from("/run/user/1000/k8snet")
        );
        assert_eq!(SERVICE_NAME, "k8labs-hypervisor-agent");
        assert_eq!(super::super::SERVER_COMMON_NAME, "hypervisor-agent");
        assert_eq!(
            super::super::MANAGER_IDENTITY,
            "spiffe://k8labs/provider/manager"
        );
    }

    #[test]
    fn write_installs_a_readable_unit() {
        let directory = tempfile::tempdir().expect("temp dir");
        let mut inputs = inputs();
        inputs.xdg_config = directory.path().join("config");
        inputs.root = directory.path().join("agent");
        inputs.paths = StagedPaths::under(&inputs.root);
        inputs.unit_dir = inputs.xdg_config.join("systemd/user");
        inputs.runtime_dir = directory.path().join("runtime");
        fs::create_dir_all(inputs.k8netd_directory()).expect("k8netd directory");
        fs::write(inputs.dbus_socket(), b"").expect("dbus socket");
        let cloud = directory.path().join("cloud-hypervisor");
        fs::write(&cloud, b"#!/bin/sh\n").expect("cloud hypervisor stub");
        inputs.cloud_hypervisor = cloud.display().to_string();

        let unit = write(&inputs).expect("unit is written");
        assert_eq!(
            fs::read_to_string(&unit).expect("unit text"),
            render(&inputs)
        );
        let mode = fs::metadata(&unit).expect("metadata").permissions().mode() & 0o777;
        assert_eq!(mode, UNIT_MODE);
        assert!(inputs.unit_dir.is_dir());
        assert_eq!(unit.parent().expect("parent"), inputs.unit_directory());
    }

    #[test]
    fn preflight_names_the_missing_input() {
        let directory = tempfile::tempdir().expect("temp dir");
        let mut inputs = inputs();
        inputs.runtime_dir = directory.path().join("runtime");
        fs::create_dir_all(&inputs.runtime_dir).expect("runtime directory");
        inputs.cloud_hypervisor = directory
            .path()
            .join("cloud-hypervisor")
            .display()
            .to_string();

        let error = preflight(&inputs).expect_err("no dbus socket");
        assert!(
            error
                .to_string()
                .contains("required user D-Bus socket is unavailable"),
            "{error}"
        );
        assert!(error.to_string().contains("/bus"), "{error}");

        fs::write(inputs.dbus_socket(), b"").expect("dbus socket");
        let error = preflight(&inputs).expect_err("no k8netd directory");
        assert!(
            error
                .to_string()
                .contains("required k8netd directory is unavailable"),
            "{error}"
        );

        fs::create_dir_all(inputs.k8netd_directory()).expect("k8netd directory");
        let error = preflight(&inputs).expect_err("no cloud-hypervisor");
        assert!(
            error.to_string().contains("cloud-hypervisor is required"),
            "{error}"
        );

        let cloud = directory.path().join("cloud-hypervisor");
        fs::write(&cloud, b"#!/bin/sh\n").expect("cloud hypervisor stub");
        inputs.cloud_hypervisor = cloud.display().to_string();
        preflight(&inputs).expect("every input exists");
    }

    #[test]
    fn which_resolves_programs_on_path() {
        let directory = tempfile::tempdir().expect("temp dir");
        let program = directory.path().join("present");
        fs::write(&program, b"").expect("write program");
        let original = env::var_os("PATH");
        env::set_var("PATH", directory.path());
        let resolved = which("present");
        match original {
            Some(value) => env::set_var("PATH", value),
            None => env::remove_var("PATH"),
        }
        assert_eq!(resolved.as_deref(), Some(program.as_path()));
        assert!(which(&program.display().to_string()).is_some());
        assert!(which("/nonexistent/cloud-hypervisor").is_none());
    }
}
