//! HostAgent lifecycle: TLS material, staged artifacts, the Quadlet unit, and
//! the user service that runs it.
//!
//! The module is a faithful port of `scripts/host_agent.py`. Installation is an
//! ordered pipeline, and every step either leaves the host in the previous
//! state or fails loudly:
//!
//! 1. the object to run is discovered from the lock (`cluster-api-hypervisor`);
//! 2. the verified management cache is checked, because an unverified image
//!    must never reach the agent;
//! 3. `/dev/kvm` is confirmed, since the agent cannot run VMs without it;
//! 4. the agent address is discovered on the Kind/Podman network;
//! 5. the CA, server, and manager key pairs are ensured;
//! 6. the agent SSH key pair is ensured;
//! 7. the baked images and firmware are staged and hashed;
//! 8. the agent API socket root is prepared;
//! 9. the Quadlet unit is rendered after its host inputs are checked;
//! 10. `settings.json` records what was installed.
//!
//! `SystemRunner` executes the external tools for real; `RecordingRunner`
//! records the argv, which is how the orchestration is tested without a
//! configured host.

pub mod quadlet;
pub mod staging;
pub mod tls;

use std::collections::BTreeMap;
use std::fs;
use std::net::Ipv4Addr;
use std::os::unix::fs::{MetadataExt as _, PermissionsExt as _};
use std::path::{Path, PathBuf};

use serde_json::Value;
use tracing::info;

use crate::cache::CacheManager;
use crate::config::Config;
use crate::error::{Error, IoOp};
use crate::exec::{CommandSpec, MockRecorder};
use crate::lock::LockFile;
pub use quadlet::{QuadletInputs, API_SOCKET_ROOT, API_SOCKET_ROOT_MODE, SERVICE_NAME};
pub use staging::{ArtifactManifest, StagedPaths};
pub use tls::{
    read_settings, AgentSettings, CertificateReport, Certificates, OpensslCommands, TlsLayout,
    MANAGER_IDENTITY, SERVER_COMMON_NAME,
};

/// Lock id of the release-proxy image the CLI runs.
pub const PROXY_IMAGE_ID: &str = "grpcurl-proxy";
/// Lock id of the provider image the agent runs.
pub const IMAGE_ID: &str = "cluster-api-hypervisor";
/// Environment variable overriding the discovered agent address.
pub const ADDRESS_VARIABLE: &str = "HOST_AGENT_ADDRESS";
/// Podman network the agent joins.
pub const PODMAN_NETWORK: &str = "kind";
/// Host address and port the provider manager dials the agent at.
///
/// The manager runs in the management plane and reaches the agent on the Kind
/// network: the gateway plus one, and the listener port the unit opens.
pub const AGENT_ENDPOINT: &str = "10.89.0.2:9444";
/// SSH key comment, which names the key owner in `authorized_keys` files.
pub const SSH_KEY_COMMENT: &str = "k8labs-host-agent";

/// Runs the external tools the lifecycle needs.
///
/// Every method receives a fully rendered [`CommandSpec`], so a test
/// implementation can assert the exact argv while a production installation
/// executes it.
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

/// A [`CommandRunner`] that executes the tools for real.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct SystemRunner {
    /// Values redacted from logged command lines.
    pub secrets: Vec<String>,
}

impl SystemRunner {
    /// A runner with no extra secrets.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Redact `secret` from every logged command line.
    #[must_use]
    pub fn with_secret(mut self, secret: impl Into<String>) -> Self {
        let secret = secret.into();
        if !secret.is_empty() && !self.secrets.contains(&secret) {
            self.secrets.push(secret);
        }
        self
    }
}

impl CommandRunner for SystemRunner {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        tls::execute(spec, &self.secrets)
    }
}

/// A [`CommandRunner`] that records every invocation instead of running it.
#[derive(Debug, Clone, Default)]
pub struct RecordingRunner {
    recorder: std::rc::Rc<std::cell::RefCell<MockRecorder>>,
    stdout: BTreeMap<String, String>,
    failing: BTreeMap<String, String>,
}

impl RecordingRunner {
    /// A runner that answers every invocation with empty standard output.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Answer `program` with `stdout` instead of empty output.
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

    /// The recorded invocations, in order.
    #[must_use]
    pub fn argv(&self) -> Vec<Vec<String>> {
        self.recorder.borrow().argv()
    }

    /// The recorded command lines, redacted.
    #[must_use]
    pub fn redacted(&self) -> Vec<String> {
        self.recorder
            .borrow()
            .commands()
            .iter()
            .map(|command| command.redacted.clone())
            .collect()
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
}

impl CommandRunner for RecordingRunner {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        let program = spec.program.to_string_lossy().into_owned();
        self.recorder.borrow_mut().record(
            spec,
            &crate::exec::ExecOptions::new().into_spec(spec.clone()),
        );
        if let Some(reason) = self.failing.get(&program) {
            return Err(Error::Exec(crate::exec::ExecError::Exit {
                command: spec.redacted(),
                status: "exit code 1".to_string(),
                code: Some(1),
                captured: format!("\n  stderr:\n    {reason}\n"),
            }));
        }
        Ok(self.stdout.get(&program).cloned().unwrap_or_default())
    }
}

impl tls::CommandRunner for RecordingRunner {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        CommandRunner::output(self, spec)
    }
}

impl tls::CommandRunner for SystemRunner {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        CommandRunner::output(self, spec)
    }
}

/// `podman network inspect kind`, which reports the Kind subnet and gateway.
#[must_use]
fn podman_inspect_spec(program: &Path) -> CommandSpec {
    CommandSpec::new(
        program.as_os_str().to_owned(),
        ["network", "inspect", PODMAN_NETWORK]
            .iter()
            .map(std::ffi::OsString::from)
            .collect::<Vec<_>>(),
    )
}

/// The Kind/Podman IPv4 network and its gateway.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct KindNetwork {
    /// The IPv4 subnet.
    pub network: Ipv4Addr,
    /// The prefix length of the subnet.
    pub prefix: u8,
    /// The IPv4 gateway.
    pub gateway: Ipv4Addr,
}

/// Extract the IPv4 subnet and gateway from `podman network inspect` output.
///
/// The document is the JSON array `podman network inspect` prints; the first
/// subnet that parses as IPv4 is used, matching the Python toolchain.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the document has no IPv4 subnet.
pub fn parse_kind_network(document: &str) -> Result<KindNetwork, Error> {
    let unreadable = || {
        Error::Agent(format!(
            "unable to discover the Kind/Podman IPv4 network; create the Kind network first: \
             {document}"
        ))
    };
    let value: Value = serde_json::from_str(document).map_err(|_| unreadable())?;
    let subnets = value
        .get(0)
        .and_then(|network| network.get("subnets"))
        .and_then(Value::as_array)
        .ok_or_else(unreadable)?;
    for subnet in subnets {
        let Some(subnet_text) = subnet.get("subnet").and_then(Value::as_str) else {
            continue;
        };
        let Some(gateway_text) = subnet.get("gateway").and_then(Value::as_str) else {
            continue;
        };
        let Ok((network, prefix)) = split_ipv4_cidr(subnet_text) else {
            continue;
        };
        let Ok(gateway) = gateway_text.parse::<Ipv4Addr>() else {
            continue;
        };
        return Ok(KindNetwork {
            network,
            prefix,
            gateway,
        });
    }
    Err(unreadable())
}

/// Whether `address` falls inside `network/prefix`.
fn subnet_contains(network: Ipv4Addr, prefix: u8, address: Ipv4Addr) -> bool {
    let mask = if prefix == 0 {
        0
    } else {
        u32::MAX << (32 - u32::from(prefix))
    };
    u32::from(network) & mask == u32::from(address) & mask
}

/// Parse `a.b.c.d/len` into its network address and prefix length.
fn split_ipv4_cidr(cidr: &str) -> Result<(Ipv4Addr, u8), ()> {
    let (address, prefix) = cidr.split_once('/').ok_or(())?;
    let address: Ipv4Addr = address.parse().map_err(|_| ())?;
    let prefix: u8 = prefix.parse().map_err(|_| ())?;
    if prefix > 32 {
        return Err(());
    }
    Ok((address, prefix))
}

/// The agent address: `HOST_AGENT_ADDRESS` when set, otherwise the first
/// address after the gateway.
///
/// # Errors
///
/// Returns [`Error::Agent`] when `podman network inspect kind` fails, the
/// document holds no IPv4 subnet, or the override is not a usable address on
/// that subnet.
pub fn agent_address(
    runner: &dyn CommandRunner,
    podman: &Path,
    override_address: Option<&str>,
) -> Result<Ipv4Addr, Error> {
    let document = runner
        .output(&podman_inspect_spec(podman))
        .map_err(|error| {
            Error::Agent(format!(
                "unable to discover the Kind/Podman IPv4 network; create the Kind network first: \
                 {error}"
            ))
        })?;
    let kind = parse_kind_network(&document)?;
    let address = match override_address {
        Some(value) => value.parse::<Ipv4Addr>().map_err(|_| invalid_address())?,
        None => Ipv4Addr::from(u32::from(kind.gateway).wrapping_add(1)),
    };
    if address == kind.gateway
        || address.is_unspecified()
        || address.is_loopback()
        || address.is_multicast()
        || address.is_broadcast()
        || !subnet_contains(kind.network, kind.prefix, address)
    {
        return Err(invalid_address());
    }
    Ok(address)
}

fn invalid_address() -> Error {
    Error::Agent(
        "HOST_AGENT_ADDRESS must be a non-gateway IPv4 address on the Kind network".to_string(),
    )
}

/// The release-proxy image the lock pins, together with its cache layout.
///
/// The proxy presents the manager's client certificate, so it runs from the
/// verified cache generation rather than from a registry: the layout under the
/// generation is what `podman load` imports, and the digest-pinned reference is
/// what the container then runs.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the lock has no such image, [`Error::Cache`]
/// when the generation cannot be located, and [`Error::Cluster`] when the
/// layout is missing or `podman` refuses it.
pub fn verified_proxy_image(
    agent_root: &Path,
    lock_file: &Path,
    cache_root: &Path,
    podman: &Path,
    load: &dyn Fn(&Path, &Path) -> Result<(), Error>,
) -> Result<String, Error> {
    // The settings pin what the release may present the manager certificate
    // to; a file written by an older installer has no reference yet, and the
    // lock is then the only source.
    let settings = read_settings(agent_root)?;
    let lock = LockFile::load(lock_file)?;
    let manager = CacheManager::new(cache_root, &lock)?;
    let reference = if settings.release_proxy_image.is_empty() {
        proxy_reference(&lock)?
    } else {
        settings.release_proxy_image.clone()
    };
    if reference != proxy_reference(&lock)? {
        return Err(Error::Agent(format!(
            "the recorded release proxy image {reference} is not the lock's              {PROXY_IMAGE_ID} reference; run `k8labs agent install`"
        )));
    }
    let entry = manager
        .images()
        .iter()
        .find(|image| image.id == PROXY_IMAGE_ID)
        .ok_or_else(|| Error::Agent(format!("lock has no OCI image named {PROXY_IMAGE_ID}")))?;
    let layout = manager.directory().join(&entry.cache_path);
    if !layout.is_dir() {
        return Err(Error::Cluster(format!(
            "the release proxy image is not in the verified cache: {}; run `k8labs cache populate`",
            layout.display()
        )));
    }
    load(podman, &layout)?;
    Ok(reference)
}

/// The digest-pinned release-proxy reference the lock records.
fn proxy_reference(lock: &LockFile) -> Result<String, Error> {
    lock.oci_images
        .iter()
        .find(|image| image.id == PROXY_IMAGE_ID)
        .map(|image| image.reference.clone())
        .ok_or_else(|| Error::Agent(format!("lock has no OCI image named {PROXY_IMAGE_ID}")))
}

/// The provider image reference the lock pins for the agent.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the lock has no image with [`IMAGE_ID`].
pub fn locked_image(lock: &LockFile) -> Result<String, Error> {
    for image in &lock.oci_images {
        if image.id == IMAGE_ID {
            return Ok(image.reference.clone());
        }
    }
    Err(Error::Agent(format!(
        "lock has no OCI image named {IMAGE_ID}"
    )))
}

/// The verified cache generation for the lock.
///
/// # Errors
///
/// Returns [`Error::Agent`] listing every problem when the cache is missing or
/// inconsistent, and [`Error::Cache`] when the inventory is malformed.
pub fn verify_cache(root: &Path, lock: &LockFile) -> Result<CacheManager, Error> {
    let manager = CacheManager::new(root, lock)?;
    let problems = if manager.directory().is_dir() {
        manager.verify()?
    } else {
        vec![format!(
            "cache directory is missing: {}",
            manager.directory().display()
        )]
    };
    if problems.is_empty() {
        return Ok(manager);
    }
    Err(Error::Agent(format!(
        "verified management cache required: {}",
        problems.join("; ")
    )))
}

/// Ensure the agent's ed25519 key pair and return the public half.
///
/// # Errors
///
/// Returns [`Error::Agent`] when only one half of the pair exists and
/// [`Error::Exec`] when `ssh-keygen` fails.
pub fn ensure_ssh_key(runner: &dyn CommandRunner, root: &Path) -> Result<PathBuf, Error> {
    let directory = root.join("ssh");
    fs::create_dir_all(&directory)
        .map_err(|source| Error::io(IoOp::CreateDir, &directory, source))?;
    fs::set_permissions(&directory, fs::Permissions::from_mode(0o700))
        .map_err(|source| Error::io(IoOp::Write, &directory, source))?;
    let private_key = directory.join("id_ed25519");
    let public_key = directory.join("id_ed25519.pub");
    let private_exists = private_key.is_file();
    let public_exists = public_key.is_file();
    if private_exists != public_exists {
        return Err(Error::Agent(
            "incomplete HostAgent SSH key state; remove both files and reinstall".to_string(),
        ));
    }
    if !private_exists {
        runner.run(&ssh_keygen_spec(&private_key))?;
    }
    if private_key.exists() {
        tls::make_private(&private_key)?;
    }
    Ok(public_key)
}

/// The `ssh-keygen` invocation creating an ed25519 key without a passphrase.
#[must_use]
pub fn ssh_keygen_args(private_key: &Path) -> Vec<String> {
    [
        "-q",
        "-t",
        "ed25519",
        "-N",
        "",
        "-C",
        SSH_KEY_COMMENT,
        "-f",
        &private_key.display().to_string(),
    ]
    .iter()
    .map(|value| (*value).to_string())
    .collect()
}

fn ssh_keygen_spec(private_key: &Path) -> CommandSpec {
    CommandSpec::new(
        "ssh-keygen",
        ssh_keygen_args(private_key)
            .into_iter()
            .map(std::ffi::OsString::from)
            .collect::<Vec<_>>(),
    )
}

/// The agent API socket root, created and owned by the calling user.
///
/// The root lives under `/tmp`, which cleaners and reboots remove, so every
/// step that starts the agent recreates it instead of assuming `install` left
/// it behind. A Quadlet `Volume=` on a missing host directory makes the unit
/// fail with `statfs: no such file or directory`, and the provider cannot
/// create a per-VM socket directory inside a root that is not there.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the root or one of its parents is not a
/// directory owned by the calling user, and [`Error::Io`] when it cannot be
/// created or chmodded.
pub fn ensure_api_socket_root(root: &Path) -> Result<(), Error> {
    let uid = calling_uid(root);
    // Every ancestor is walked so a root that disappeared with its parent
    // (a cleaner removing `/tmp/k8labs`, or `/tmp` itself after a reboot) is
    // recreated, and so a symlink planted on the path is refused rather than
    // followed.
    //
    // Ancestors above the first missing component already belong to the system
    // (`/`, `/tmp`, `/run/user`), so only the directories this function creates
    // or touches are required to be owned by the calling user. Demanding
    // ownership of `/` would reject every path on every host.
    let mut current = PathBuf::new();
    let mut created = false;
    for component in root.components() {
        current.push(component);
        if !current.is_absolute() {
            continue;
        }
        match fs::symlink_metadata(&current) {
            Ok(metadata) => {
                if !metadata.is_dir() {
                    return Err(not_an_owned_directory(&current));
                }
                if created && metadata.uid() != uid {
                    return Err(Error::Agent(format!(
                        "HostAgent API socket root is not owned by the calling user: {}",
                        current.display()
                    )));
                }
            }
            Err(error) if error.kind() == std::io::ErrorKind::NotFound => {
                fs::create_dir(&current)
                    .map_err(|source| Error::io(IoOp::CreateDir, &current, source))?;
                created = true;
            }
            Err(source) => return Err(Error::io(IoOp::Read, &current, source)),
        }
    }
    let metadata =
        fs::symlink_metadata(root).map_err(|source| Error::io(IoOp::Read, root, source))?;
    if !metadata.is_dir() || metadata.uid() != uid {
        return Err(not_an_owned_directory(root));
    }
    if metadata.permissions().mode() & 0o777 != API_SOCKET_ROOT_MODE {
        fs::set_permissions(root, fs::Permissions::from_mode(API_SOCKET_ROOT_MODE))
            .map_err(|source| Error::io(IoOp::Write, root, source))?;
    }
    Ok(())
}

fn not_an_owned_directory(path: &Path) -> Error {
    Error::Agent(format!(
        "HostAgent API socket root is not an owned directory: {}",
        path.display()
    ))
}

/// The calling user's id.
///
/// The process runs as the user the user unit runs as, so its own effective id
/// is the identity a freshly created root has to carry. It is read from the
/// process rather than from the path's nearest existing ancestor: after a
/// cleaner removes the root there is nothing left on the path that proves who
/// the caller is, and `/`'s owner would wrongly become the expectation.
fn calling_uid(_path: &Path) -> u32 {
    #[cfg(unix)]
    {
        // `std` exposes no `geteuid`; the process owner of `/proc/self` is the
        // effective id, which is what the created directories carry.
        if let Ok(metadata) = fs::metadata("/proc/self") {
            return metadata.uid();
        }
    }
    0
}

/// Recreate the API socket root recorded in `settings.json`.
///
/// The unit binds the root into the container, so a root that a `/tmp`
/// cleaner or a reboot removed makes every restart fail at container create
/// time — and a running agent cannot create the per-VM socket directories.
/// Recreating it here is what makes a re-created cluster able to allocate VMs
/// again without a reinstall.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the settings cannot be read or the recorded
/// root is not an owned directory, and [`Error::Io`] when it cannot be
/// created.
pub fn ensure_recorded_api_socket_root(root: &Path) -> Result<PathBuf, Error> {
    let settings = read_settings(root)?;
    let socket_root = PathBuf::from(&settings.socket_root);
    ensure_api_socket_root(&socket_root)?;
    info!(socket_root = %socket_root.display(), "HostAgent API socket root is present");
    Ok(socket_root)
}

/// Inputs `install` needs beyond the configuration.
#[derive(Debug, Clone)]
pub struct InstallOptions {
    /// HostAgent configuration and state root.
    pub root: PathBuf,
    /// Verified artifact cache root.
    pub cache_root: PathBuf,
    /// Working directory the build outputs are read from.
    pub build_root: PathBuf,
    /// Agent API socket root.
    pub socket_root: PathBuf,
    /// Override of the discovered agent address.
    pub address_override: Option<String>,
    /// Regenerate the CA, server, and manager key pairs.
    pub force_tls: bool,
}

/// What an installation created or reused.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct InstallReport {
    /// The agent address.
    pub address: Ipv4Addr,
    /// The provider image reference.
    pub image: String,
    /// The verified cache generation directory.
    pub cache: PathBuf,
    /// What happened to the certificate hierarchy.
    pub certificates: CertificateReport,
    /// The staged artifact paths.
    pub staged: StagedPaths,
    /// The rendered Quadlet unit.
    pub unit: PathBuf,
    /// Path of the agent settings file.
    pub settings: PathBuf,
    /// The agent's public SSH key.
    pub ssh_public_key: PathBuf,
    /// The staged artifact manifest.
    pub manifest: ArtifactManifest,
}

/// Remove the TLS material so the next ensure mints a fresh hierarchy.
///
/// # Errors
///
/// Returns [`Error::Io`] when a file cannot be removed.
pub fn remove_tls_material(root: &Path) -> Result<(), Error> {
    let layout = TlsLayout::under(root);
    for path in [
        &layout.ca_key,
        &layout.ca_cert,
        &layout.server_key,
        &layout.server_cert,
        &layout.manager_key,
        &layout.manager_cert,
    ] {
        if path.exists() {
            fs::remove_file(path).map_err(|source| Error::io(IoOp::Remove, path, source))?;
        }
    }
    Ok(())
}

/// Install the HostAgent.
///
/// # Errors
///
/// Returns the first failing step's error: [`Error::Agent`] for a missing
/// cache, `/dev/kvm`, address, or host input, and [`Error::Io`] or
/// [`Error::Exec`] for a filesystem or tool failure.
pub fn install(
    runner: &dyn CommandRunner,
    config: &Config,
    lock: &LockFile,
    options: &InstallOptions,
) -> Result<InstallReport, Error> {
    let manager = verify_cache(&options.cache_root, lock)?;
    if !config.global.tools.openssl.as_os_str().is_empty() {
        crate::exec::resolve_program(config.global.tools.openssl.as_os_str()).map_err(|error| {
            Error::Agent(format!(
                "{} is required to generate HostAgent TLS material: {error}",
                config.global.tools.openssl.display()
            ))
        })?;
    }
    if !Path::new("/dev/kvm").exists() {
        return Err(Error::Agent(
            "/dev/kvm is required by the HostAgent".to_string(),
        ));
    }
    let address = agent_address(
        runner,
        &config.global.tools.podman,
        options.address_override.as_deref(),
    )?;
    if options.force_tls {
        remove_tls_material(&options.root)?;
    }
    let openssl = OpensslCommands::new(config.global.tools.openssl.display().to_string());
    let certificates =
        tls::ensure_certificates(runner, &openssl, &options.root, &address.to_string())?;
    let ssh_public_key = ensure_ssh_key(runner, &options.root)?;
    let image = locked_image(lock)?;
    let staged = staging::stage_artifacts(&options.root, &options.build_root)?;
    let manifest = staging::read_manifest(&options.root)?;
    ensure_api_socket_root(&options.socket_root)?;
    let quadlet = QuadletInputs::from_environment(
        image.clone(),
        address.to_string(),
        &options.root,
        staged.clone(),
        config.global.tools.cloud_hypervisor.display().to_string(),
    )?;
    let unit = quadlet::write(&quadlet)?;
    let settings = AgentSettings {
        agent_address: address.to_string(),
        server_name: SERVER_COMMON_NAME.to_string(),
        manager_identity: MANAGER_IDENTITY.to_string(),
        unit: unit.display().to_string(),
        tls_dir: TlsLayout::under(&options.root)
            .directory
            .display()
            .to_string(),
        ssh_public_key: ssh_public_key.display().to_string(),
        socket_root: options.socket_root.display().to_string(),
        release_proxy_image: proxy_reference(lock).unwrap_or_default(),
    };
    let settings_path = settings.write(&options.root)?;
    info!(
        address = %address,
        unit = %unit.display(),
        cache = %manager.directory().display(),
        "installed HostAgent"
    );
    Ok(InstallReport {
        address,
        image,
        cache: manager.directory().to_path_buf(),
        certificates,
        staged,
        unit,
        settings: settings_path,
        ssh_public_key,
        manifest,
    })
}

/// `systemctl --user daemon-reload` then `reload-or-restart <service>`.
///
/// The API socket root is recreated first: the unit binds it into the
/// container, and a root that a `/tmp` cleaner or a reboot removed makes the
/// restart fail at container create time with `statfs … no such file or
/// directory`. Reinstalling to get it back would also discard the rest of the
/// installation, so the root is repaired here instead.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the Quadlet unit named in `settings.json` is
/// missing, when the recorded socket root is not an owned directory, and
/// [`Error::Exec`] when systemctl fails.
pub fn start(runner: &dyn CommandRunner, root: &Path) -> Result<PathBuf, Error> {
    let settings = read_settings(root)?;
    let unit = PathBuf::from(&settings.unit);
    if !unit.is_file() {
        return Err(Error::Agent(format!(
            "HostAgent Quadlet is not a regular file: {}; run `k8labs agent install` first",
            unit.display()
        )));
    }
    ensure_api_socket_root(Path::new(&settings.socket_root))?;
    runner.run(&systemctl_spec(&["daemon-reload"]))?;
    runner.run(&systemctl_spec(&[
        "reload-or-restart",
        &format!("{SERVICE_NAME}.service"),
    ]))?;
    info!(unit = %unit.display(), "started HostAgent service");
    Ok(unit)
}

/// One `systemctl --user` invocation.
#[must_use]
pub fn systemctl_args(args: &[&str]) -> Vec<String> {
    std::iter::once("--user")
        .chain(args.iter().copied())
        .map(str::to_string)
        .collect()
}

fn systemctl_spec(args: &[&str]) -> CommandSpec {
    CommandSpec::new(
        "systemctl",
        systemctl_args(args)
            .into_iter()
            .map(std::ffi::OsString::from)
            .collect::<Vec<_>>(),
    )
}

/// The health report printed by `k8labs agent status`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AgentHealth {
    /// The agent address recorded at install time.
    pub address: String,
    /// Whether the user service reports active.
    pub active: bool,
    /// Whether every required TLS input exists.
    pub certificate: bool,
    /// Whether `state/manifest.json` exists.
    pub manifest: bool,
    /// The Quadlet unit, when settings are readable.
    pub unit: Option<PathBuf>,
    /// Problems that make the agent unusable.
    pub problems: Vec<String>,
}

impl AgentHealth {
    /// Whether the agent is installed and running.
    #[must_use]
    pub fn healthy(&self) -> bool {
        self.active && self.certificate && self.manifest && self.problems.is_empty()
    }
}

/// Check the agent's local inputs and service state.
///
/// # Errors
///
/// Returns [`Error::Agent`] when `settings.json` is missing or malformed and
/// [`Error::Exec`] when `systemctl` cannot be run at all.
pub fn check(runner: &dyn CommandRunner, root: &Path) -> Result<AgentHealth, Error> {
    let settings = read_settings(root)?;
    let mut problems = Vec::new();
    let layout = TlsLayout::under(root);
    let mut certificate = true;
    for required in [&layout.ca_cert, &layout.server_cert, &layout.server_key] {
        if !required.is_file() {
            certificate = false;
            problems.push(format!("missing HostAgent input: {}", required.display()));
        }
    }
    // The unit binds the socket root into the container. A path a `/tmp`
    // cleaner removed does not stop the running container, so this is a
    // report rather than a fault: `k8labs agent start` recreates it.
    let socket_root = Path::new(&settings.socket_root);
    if !socket_root.is_dir() {
        problems.push(format!(
            "the HostAgent API socket root {} is missing; `k8labs agent start` recreates it",
            socket_root.display()
        ));
    }
    let manifest = staging::read_manifest(root);
    if manifest.is_err() {
        problems.push(format!(
            "missing HostAgent input: {}",
            StagedPaths::under(root).manifest.display()
        ));
    }
    let active = match runner.run(&systemctl_spec(&[
        "is-active",
        "--quiet",
        &format!("{SERVICE_NAME}.service"),
    ])) {
        Ok(()) => true,
        Err(error) => {
            problems.push(format!("{SERVICE_NAME} is not active: {error}"));
            false
        }
    };
    Ok(AgentHealth {
        address: settings.agent_address,
        active,
        certificate,
        manifest: manifest.is_ok(),
        unit: Some(PathBuf::from(settings.unit)),
        problems,
    })
}

#[cfg(test)]
mod tests;
