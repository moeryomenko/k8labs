//! The mTLS hierarchy the HostAgent and the provider manager share.
//!
//! This is a faithful port of `ensure_certificates()` in
//! `scripts/host_agent.py`, so an installation created by either toolchain is
//! recognised by the other.
//!
//! ```text
//! <root>/tls/
//! ├── ca.key      4096-bit RSA,                           0600
//! ├── ca.crt     /CN=k8labs-host-agent-ca, 365 days
//! ├── server.key 2048-bit RSA,                             0600
//! ├── server.crt /CN=hypervisor-agent,
//! │               SAN DNS:hypervisor-agent, IP:<address>, serverAuth
//! ├── manager.key 2048-bit RSA,                            0600
//! └── manager.crt /CN=k8labs-provider-manager,
//!                 SAN URI:spiffe://k8labs/provider/manager, clientAuth
//! ```
//!
//! Generation is idempotent. An existing CA is kept. The server certificate is
//! re-issued when its SAN does not name the current address, and the manager
//! certificate is re-issued when its SAN does not carry the SPIFFE identity.
//! A key without its certificate, or the reverse, is a hard error: silently
//! minting a fresh pair would leave a half-installed agent that only fails at
//! handshake time.

use std::collections::BTreeMap;
use std::fmt;
use std::fs;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::Command;

use tracing::{debug, info};

use crate::error::{Error, IoOp};
use crate::exec::{CommandSpec, MockRecorder};

/// Common name of the certificate authority.
pub const CA_COMMON_NAME: &str = "k8labs-host-agent-ca";
/// Common name of the HostAgent server certificate.
pub const SERVER_COMMON_NAME: &str = "hypervisor-agent";
/// Common name of the provider manager client certificate.
pub const MANAGER_COMMON_NAME: &str = "k8labs-provider-manager";
/// SPIFFE identity carried by the manager certificate as a URI SAN.
pub const MANAGER_IDENTITY: &str = "spiffe://k8labs/provider/manager";
/// Lifetime of every certificate, in days.
pub const CERTIFICATE_DAYS: u32 = 365;
/// RSA key size of the certificate authority.
pub const CA_KEY_BITS: u32 = 4096;
/// RSA key size of the two leaf key pairs.
pub const LEAF_KEY_BITS: u32 = 2048;

/// Mode of a private key: owner read and write only.
pub const PRIVATE_KEY_MODE: u32 = 0o600;

/// The three key pairs and their certificates under `<root>/tls`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct TlsLayout {
    /// Directory containing every artefact.
    pub directory: PathBuf,
    /// Certificate authority private key (`ca.key`).
    pub ca_key: PathBuf,
    /// Certificate authority certificate (`ca.crt`).
    pub ca_cert: PathBuf,
    /// HostAgent server private key (`server.key`).
    pub server_key: PathBuf,
    /// HostAgent server certificate (`server.crt`).
    pub server_cert: PathBuf,
    /// Provider manager private key (`manager.key`).
    pub manager_key: PathBuf,
    /// Provider manager certificate (`manager.crt`).
    pub manager_cert: PathBuf,
}

impl TlsLayout {
    /// Lay out the artefacts beneath `<root>/tls`.
    #[must_use]
    pub fn under(root: &Path) -> Self {
        let directory = root.join("tls");
        Self {
            ca_key: directory.join("ca.key"),
            ca_cert: directory.join("ca.crt"),
            server_key: directory.join("server.key"),
            server_cert: directory.join("server.crt"),
            manager_key: directory.join("manager.key"),
            manager_cert: directory.join("manager.crt"),
            directory,
        }
    }

    /// The three private keys, in CA, server, manager order.
    #[must_use]
    pub fn private_keys(&self) -> [&Path; 3] {
        [&self.ca_key, &self.server_key, &self.manager_key]
    }
}

/// Outcome of [`ensure_certificates`], one entry per key pair.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Certificates {
    /// Nothing existed; the certificate was issued.
    Created,
    /// The certificate existed and is still valid for its purpose.
    Reused,
    /// The certificate existed but its SANs were stale; it was re-issued.
    Reissued,
}

impl fmt::Display for Certificates {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(match self {
            Self::Created => "created",
            Self::Reused => "reused",
            Self::Reissued => "reissued",
        })
    }
}

/// What [`ensure_certificates`] did to each key pair.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct CertificateReport {
    /// The certificate authority.
    pub ca: Certificates,
    /// The HostAgent server certificate.
    pub server: Certificates,
    /// The provider manager client certificate.
    pub manager: Certificates,
}

/// The argument vector of a [`CommandSpec`], excluding the program.
#[must_use]
pub fn args_of(spec: &CommandSpec) -> Vec<String> {
    spec.args
        .iter()
        .map(|argument| argument.to_string_lossy().into_owned())
        .collect()
}

/// Runs one external tool and returns its captured standard output.
///
/// The trait exists so certificate generation is exercised against the real
/// `openssl` in tests while the caller's orchestration stays testable with a
/// stub.
pub trait CommandRunner {
    /// Run `spec` and return its stdout.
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
pub struct SystemRunner;

impl SystemRunner {
    /// A runner with no extra secrets.
    #[must_use]
    pub fn new() -> Self {
        Self
    }
}

impl CommandRunner for SystemRunner {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        execute(spec, &[])
    }
}

/// Run `spec` and return its standard output, redacting `extra` from messages.
///
/// The lifecycle in [`super`] shares this helper so every tool invocation
/// reports a failure the same way.
///
/// # Errors
///
/// Returns [`Error::Exec`] when the tool is missing or exits non-zero.
pub fn execute(spec: &CommandSpec, extra: &[String]) -> Result<String, Error> {
    debug!(
        command = %crate::exec::redact_str(&crate::exec::render_owned(&spec.argv()), extra),
        "running command"
    );
    let output = Command::new(&spec.program)
        .args(&spec.args)
        .env("LC_ALL", "C")
        .output()
        .map_err(|source| {
            Error::Exec(crate::exec::ExecError::Spawn {
                program: spec.program.to_string_lossy().into_owned(),
                reason: source.to_string(),
            })
        })?;
    let stdout = String::from_utf8_lossy(&output.stdout).into_owned();
    let stderr = String::from_utf8_lossy(&output.stderr).into_owned();
    if output.status.success() {
        return Ok(stdout);
    }
    let mut secrets = extra.to_vec();
    secrets.extend(spec.secrets.iter().cloned());
    Err(Error::Exec(crate::exec::ExecError::Exit {
        command: crate::exec::redact_str(&crate::exec::render_owned(&spec.argv()), &secrets),
        status: match output.status.code() {
            Some(code) => format!("exit code {code}"),
            None => "a signal".to_string(),
        },
        code: output.status.code(),
        captured: captured_streams(&stdout, &stderr),
    }))
}

fn captured_streams(stdout: &str, stderr: &str) -> String {
    let mut captured = String::new();
    for (name, stream) in [("stdout", stdout), ("stderr", stderr)] {
        let trimmed = stream.trim();
        if !trimmed.is_empty() {
            captured.push_str(&format!("\n  {name}:\n"));
            for line in trimmed.lines() {
                captured.push_str("    ");
                captured.push_str(line);
                captured.push('\n');
            }
        }
    }
    captured
}

/// A [`CommandRunner`] that records what it was asked to run.
///
/// Used by the orchestration tests to assert the exact `openssl` sequence
/// without depending on the host toolchain.
#[derive(Debug, Clone, Default)]
pub struct RecordingRunner {
    recorded: std::rc::Rc<std::cell::RefCell<MockRecorder>>,
}

impl RecordingRunner {
    /// An empty runner.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// The invocations recorded so far, as argv vectors.
    #[must_use]
    pub fn argv(&self) -> Vec<Vec<String>> {
        self.recorded.borrow().argv()
    }

    /// Whether any recorded argv is exactly `argv`.
    #[must_use]
    pub fn ran(&self, argv: &[&str]) -> bool {
        let wanted: Vec<String> = argv.iter().map(|value| (*value).to_string()).collect();
        self.recorded
            .borrow()
            .argv()
            .iter()
            .any(|recorded| recorded == &wanted)
    }
}

impl CommandRunner for RecordingRunner {
    fn output(&self, spec: &CommandSpec) -> Result<String, Error> {
        self.recorded.borrow_mut().record(
            spec,
            &crate::exec::ExecOptions::new().into_spec(spec.clone()),
        );
        Ok(String::new())
    }
}

/// The exact `openssl` invocations certificate generation performs.
///
/// Each function returns one [`CommandSpec`]; the values are pure so the
/// rendered argv is assertable without running the tool.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct OpensslCommands {
    /// The `openssl` program to run.
    pub program: String,
}

impl OpensslCommands {
    /// Commands that run `program` (normally `global.tools.openssl`).
    #[must_use]
    pub fn new(program: impl Into<String>) -> Self {
        Self {
            program: program.into(),
        }
    }

    fn spec(&self, args: Vec<String>) -> CommandSpec {
        CommandSpec::new(
            self.program.clone(),
            args.into_iter().map(std::ffi::OsString::from),
        )
    }

    /// `openssl genrsa -out <key> <bits>`.
    #[must_use]
    pub fn genrsa(&self, key: &Path, bits: u32) -> CommandSpec {
        self.spec(strings([
            "genrsa",
            "-out",
            &path_text(key),
            &bits.to_string(),
        ]))
    }

    /// `openssl req -x509 -new -nodes -key <key> -sha256 -days <days> -subj
    /// /CN=<common name> -out <cert>`.
    #[must_use]
    pub fn self_signed_ca(&self, key: &Path, cert: &Path) -> CommandSpec {
        self.spec(strings([
            "req",
            "-x509",
            "-new",
            "-nodes",
            "-key",
            &path_text(key),
            "-sha256",
            "-days",
            &CERTIFICATE_DAYS.to_string(),
            "-subj",
            &format!("/CN={CA_COMMON_NAME}"),
            "-out",
            &path_text(cert),
        ]))
        .with_secrets([path_text(key)])
    }

    /// `openssl req -new -key <key> -subj /CN=<common name> -out <csr>`.
    #[must_use]
    pub fn req_new(&self, key: &Path, common_name: &str, csr: &Path) -> CommandSpec {
        self.spec(strings([
            "req",
            "-new",
            "-key",
            &path_text(key),
            "-subj",
            &format!("/CN={common_name}"),
            "-out",
            &path_text(csr),
        ]))
        .with_secrets([path_text(key)])
    }

    /// `openssl x509 -req -in <csr> -CA <ca> -CAkey <ca key> -CAcreateserial
    /// -out <cert> -days <days> -sha256 -extfile <extensions>`.
    #[must_use]
    pub fn x509_sign(
        &self,
        csr: &Path,
        ca_cert: &Path,
        ca_key: &Path,
        cert: &Path,
        extensions: &Path,
    ) -> CommandSpec {
        self.spec(strings([
            "x509",
            "-req",
            "-in",
            &path_text(csr),
            "-CA",
            &path_text(ca_cert),
            "-CAkey",
            &path_text(ca_key),
            "-CAcreateserial",
            "-out",
            &path_text(cert),
            "-days",
            &CERTIFICATE_DAYS.to_string(),
            "-sha256",
            "-extfile",
            &path_text(extensions),
        ]))
        .with_secrets([path_text(ca_key)])
    }

    /// `openssl x509 -in <cert> -noout -ext subjectAltName`.
    #[must_use]
    pub fn show_san(&self, cert: &Path) -> CommandSpec {
        self.spec(strings([
            "x509",
            "-in",
            &path_text(cert),
            "-noout",
            "-ext",
            "subjectAltName",
        ]))
    }
}

fn strings<const N: usize>(values: [&str; N]) -> Vec<String> {
    values.into_iter().map(str::to_string).collect()
}

fn path_text(path: &Path) -> String {
    path.display().to_string()
}

/// Read the SAN block of `cert` through `openssl x509 -ext subjectAltName`.
///
/// # Errors
///
/// Returns the runner's error when `openssl` cannot read the certificate.
pub fn certificate_sans(
    runner: &dyn super::CommandRunner,
    commands: &OpensslCommands,
    cert: &Path,
) -> Result<String, Error> {
    runner.output(&commands.show_san(cert))
}

/// Whether `text` (SAN output) names `value`.
#[must_use]
pub fn sans_contain(text: &str, value: &str) -> bool {
    text.contains(value)
}

/// Whether a key exists without its certificate, or the reverse.
fn ensure_pair(key: &Path, certificate: &Path, description: &str) -> Result<bool, Error> {
    let key_exists = key.is_file();
    let certificate_exists = certificate.is_file();
    if key_exists != certificate_exists {
        return Err(Error::Agent(format!(
            "incomplete HostAgent {description} certificate state; remove both files and reinstall"
        )));
    }
    Ok(key_exists)
}

/// Set owner read and write only.
///
/// # Errors
///
/// Returns [`Error::Io`] when the mode cannot be changed.
pub fn make_private(path: &Path) -> Result<(), Error> {
    fs::set_permissions(path, fs::Permissions::from_mode(PRIVATE_KEY_MODE))
        .map_err(|source| Error::io(IoOp::Write, path, source))
}

/// Create `directory` with mode `mode`, reusing an existing directory.
fn ensure_directory(directory: &Path, mode: u32) -> Result<(), Error> {
    fs::create_dir_all(directory)
        .map_err(|source| Error::io(IoOp::CreateDir, directory, source))?;
    fs::set_permissions(directory, fs::Permissions::from_mode(mode))
        .map_err(|source| Error::io(IoOp::Write, directory, source))
}

/// Write `contents` to `path`, replacing it atomically.
fn write_private(path: &Path, contents: &str) -> Result<(), Error> {
    let temporary = path.with_extension("tmp");
    fs::write(&temporary, contents).map_err(|source| Error::io(IoOp::Write, &temporary, source))?;
    make_private(&temporary)?;
    fs::rename(&temporary, path).map_err(|source| Error::io(IoOp::Write, path, source))
}

/// Generate a leaf key pair signed by the CA and remove the interim files.
fn issue_leaf(
    runner: &dyn super::CommandRunner,
    commands: &OpensslCommands,
    layout: &TlsLayout,
    key: &Path,
    cert: &Path,
    common_name: &str,
    extension_text: &str,
) -> Result<(), Error> {
    let csr = key.with_extension("csr");
    let extension = key.with_extension("ext");
    write_private(&extension, extension_text)?;
    let generated = (|| -> Result<(), Error> {
        runner.output(&commands.genrsa(key, LEAF_KEY_BITS))?;
        runner.output(&commands.req_new(key, common_name, &csr))?;
        runner.output(&commands.x509_sign(
            &csr,
            &layout.ca_cert,
            &layout.ca_key,
            cert,
            &extension,
        ))?;
        Ok(())
    })();
    for interim in [&csr, &extension] {
        if interim.exists() {
            fs::remove_file(interim).map_err(|source| Error::io(IoOp::Remove, interim, source))?;
        }
    }
    generated
}

/// Ensure the CA, server, and manager key pairs exist and are current.
///
/// # Errors
///
/// Returns [`Error::Agent`] when a key/certificate pair is incomplete,
/// [`Error::Io`] when the directory or a file cannot be written, and
/// [`Error::Exec`] when `openssl` fails.
pub fn ensure_certificates(
    runner: &dyn super::CommandRunner,
    commands: &OpensslCommands,
    root: &Path,
    address: &str,
) -> Result<CertificateReport, Error> {
    let layout = TlsLayout::under(root);
    ensure_directory(&layout.directory, 0o700)?;

    let ca_exists = ensure_pair(&layout.ca_key, &layout.ca_cert, "CA")?;
    let server_exists = ensure_pair(&layout.server_key, &layout.server_cert, "server")?;
    let mut manager_exists = ensure_pair(&layout.manager_key, &layout.manager_cert, "manager")?;

    let ca = if ca_exists {
        Certificates::Reused
    } else {
        runner.output(&commands.genrsa(&layout.ca_key, CA_KEY_BITS))?;
        runner.output(&commands.self_signed_ca(&layout.ca_key, &layout.ca_cert))?;
        Certificates::Created
    };

    let mut server_exists = server_exists;
    let mut server = Certificates::Reused;
    if server_exists {
        let sans = certificate_sans(runner, commands, &layout.server_cert)?;
        if !sans_contain(&sans, &format!("IP Address:{address}")) {
            for stale in [&layout.server_key, &layout.server_cert] {
                fs::remove_file(stale).map_err(|source| Error::io(IoOp::Remove, stale, source))?;
            }
            server_exists = false;
            server = Certificates::Reissued;
        }
    } else {
        server = Certificates::Created;
    }
    if !server_exists {
        issue_leaf(
            runner,
            commands,
            &layout,
            &layout.server_key,
            &layout.server_cert,
            SERVER_COMMON_NAME,
            &format!("subjectAltName=DNS:{SERVER_COMMON_NAME},IP:{address}\nextendedKeyUsage=serverAuth\n"),
        )?;
    }

    let mut manager = Certificates::Reused;
    if manager_exists {
        let sans = certificate_sans(runner, commands, &layout.manager_cert)?;
        if !sans_contain(&sans, MANAGER_IDENTITY) {
            for stale in [&layout.manager_key, &layout.manager_cert] {
                fs::remove_file(stale).map_err(|source| Error::io(IoOp::Remove, stale, source))?;
            }
            manager_exists = false;
            manager = Certificates::Reissued;
        }
    } else {
        manager = Certificates::Created;
    }
    if !manager_exists {
        issue_leaf(
            runner,
            commands,
            &layout,
            &layout.manager_key,
            &layout.manager_cert,
            MANAGER_COMMON_NAME,
            &format!("subjectAltName=URI:{MANAGER_IDENTITY}\nextendedKeyUsage=clientAuth\n"),
        )?;
    }

    // Only a key that exists is chmodded: a runner that does not write files
    // (the recorder, or a future remote runner) must not turn the ownership
    // check into a missing-file error.
    for key in layout.private_keys() {
        if key.exists() {
            make_private(key)?;
        }
    }
    info!(
        directory = %layout.directory.display(),
        ca = %ca,
        server = %server,
        manager = %manager,
        "HostAgent TLS material ready"
    );
    Ok(CertificateReport {
        ca,
        server,
        manager,
    })
}

/// The settings file the installed agent reads, `<root>/settings.json`.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AgentSettings {
    /// The address the agent IP and its certificate SAN name.
    pub agent_address: String,
    /// DNS name the server certificate carries.
    pub server_name: String,
    /// SPIFFE identity the manager certificate carries.
    pub manager_identity: String,
    /// Path of the rendered Quadlet unit.
    pub unit: String,
    /// Directory holding the TLS material.
    pub tls_dir: String,
    /// Public half of the agent SSH key.
    pub ssh_public_key: String,
    /// Digest-pinned reference of the release proxy image.
    ///
    /// The proxy presents the manager certificate when it releases a stale
    /// HostAgent reservation, so its identity is pinned by the lock like every
    /// other image the lab runs. A settings file written before this key
    /// existed falls back to the tag [`AUDIT_PROXY_IMAGE`] names, which the
    /// release then refuses until the agent is reinstalled.
    pub release_proxy_image: String,
    /// Host directory the agent API sockets live in.
    ///
    /// The unit binds it into the container, and it lives under `/tmp`, so it
    /// has to be recreated before every start; recording it here is what lets
    /// `k8labs agent start` find it without re-reading the unit. A settings
    /// file written before this key existed falls back to the default.
    pub socket_root: String,
}

impl AgentSettings {
    /// Render the settings as the JSON document `settings.json` holds.
    ///
    /// Keys are sorted and the document ends with a newline, byte-identical to
    /// `json.dumps(settings, sort_keys=True) + "\n"` in the Python toolchain.
    #[must_use]
    pub fn to_json(&self) -> String {
        let mut map = BTreeMap::new();
        map.insert("agent_address", &self.agent_address);
        map.insert("manager_identity", &self.manager_identity);
        map.insert("server_name", &self.server_name);
        map.insert("release_proxy_image", &self.release_proxy_image);
        map.insert("socket_root", &self.socket_root);
        map.insert("ssh_public_key", &self.ssh_public_key);
        map.insert("tls_dir", &self.tls_dir);
        map.insert("unit", &self.unit);
        let rendered = serde_json::to_string(&map).unwrap_or_default();
        format!("{rendered}\n")
    }

    /// Parse a `settings.json` document.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Agent`] when the document is not a JSON object or a
    /// required key is missing.
    pub fn from_json(source: &str) -> Result<Self, Error> {
        let value: serde_json::Value = serde_json::from_str(source)
            .map_err(|error| Error::Agent(format!("invalid HostAgent settings: {error}")))?;
        let object = value
            .as_object()
            .ok_or_else(|| Error::Agent("invalid HostAgent settings".to_string()))?;
        let field = |name: &str| -> Result<String, Error> {
            object
                .get(name)
                .map(|value| match value {
                    serde_json::Value::String(text) => text.clone(),
                    other => other.to_string(),
                })
                .ok_or_else(|| {
                    Error::Agent(format!(
                        "invalid HostAgent settings: missing {name}; reinstall the agent"
                    ))
                })
        };
        Ok(Self {
            agent_address: field("agent_address")?,
            server_name: field("server_name")?,
            manager_identity: field("manager_identity")?,
            unit: field("unit")?,
            tls_dir: field("tls_dir")?,
            ssh_public_key: field("ssh_public_key")?,
            release_proxy_image: field("release_proxy_image").unwrap_or_else(|_| String::new()),
            socket_root: object
                .get("socket_root")
                .and_then(serde_json::Value::as_str)
                .map_or_else(
                    || super::quadlet::API_SOCKET_ROOT.to_string(),
                    ToString::to_string,
                ),
        })
    }

    /// Write the settings to `<root>/settings.json` with mode `0600`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the file cannot be written.
    pub fn write(&self, root: &Path) -> Result<PathBuf, Error> {
        let path = root.join("settings.json");
        write_private(&path, &self.to_json())?;
        Ok(path)
    }
}

/// Read `<root>/settings.json`.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the file is missing or malformed.
pub fn read_settings(root: &Path) -> Result<AgentSettings, Error> {
    let path = root.join("settings.json");
    let source = fs::read_to_string(&path).map_err(|source| {
        if source.kind() == std::io::ErrorKind::NotFound {
            Error::Agent(format!(
                "HostAgent settings are missing: {}; run `k8labs agent install` first",
                path.display()
            ))
        } else {
            Error::io(IoOp::Read, &path, source)
        }
    })?;
    AgentSettings::from_json(&source)
}

#[cfg(test)]
mod tests {
    use super::super::CommandRunner as LifecycleRunner;
    use super::*;

    const ADDRESS: &str = "10.89.0.2";

    fn real_commands() -> OpensslCommands {
        OpensslCommands::new("openssl")
    }

    #[test]
    fn layout_names_every_artefact() {
        let layout = TlsLayout::under(Path::new("/root"));
        assert_eq!(layout.directory, Path::new("/root/tls"));
        assert_eq!(layout.ca_key, Path::new("/root/tls/ca.key"));
        assert_eq!(layout.ca_cert, Path::new("/root/tls/ca.crt"));
        assert_eq!(layout.server_key, Path::new("/root/tls/server.key"));
        assert_eq!(layout.server_cert, Path::new("/root/tls/server.crt"));
        assert_eq!(layout.manager_key, Path::new("/root/tls/manager.key"));
        assert_eq!(layout.manager_cert, Path::new("/root/tls/manager.crt"));
        assert_eq!(
            layout.private_keys().len(),
            3,
            "CA, server, and manager keys"
        );
    }

    #[test]
    fn test_tls_generation_issues_and_reuses_a_hierarchy() {
        let directory = tempfile::tempdir().expect("temp dir");
        let commands = real_commands();
        let tools: &dyn LifecycleRunner = &super::super::SystemRunner::new();
        let report = ensure_certificates(tools, &commands, directory.path(), ADDRESS)
            .expect("TLS material is created");
        assert_eq!(report.ca, Certificates::Created);
        assert_eq!(report.server, Certificates::Created);
        assert_eq!(report.manager, Certificates::Created);

        let layout = TlsLayout::under(directory.path());
        for file in [
            &layout.ca_key,
            &layout.ca_cert,
            &layout.server_key,
            &layout.server_cert,
            &layout.manager_key,
            &layout.manager_cert,
        ] {
            assert!(file.is_file(), "{} must exist", file.display());
        }
        for key in layout.private_keys() {
            let mode = fs::metadata(key).expect("metadata").permissions().mode() & 0o777;
            assert_eq!(mode, 0o600, "{} must be 0600", key.display());
        }
        let directory_mode = fs::metadata(&layout.directory)
            .expect("metadata")
            .permissions()
            .mode()
            & 0o777;
        assert_eq!(directory_mode, 0o700);

        // The interim CSR and extension file are cleaned up.
        let leftovers: Vec<_> = fs::read_dir(&layout.directory)
            .expect("tls directory")
            .filter_map(Result::ok)
            .map(|entry| entry.file_name().to_string_lossy().into_owned())
            .filter(|name| name.ends_with(".csr") || name.ends_with(".ext"))
            .collect();
        assert!(leftovers.is_empty(), "leftovers: {leftovers:?}");

        let reuse = ensure_certificates(tools, &commands, directory.path(), ADDRESS)
            .expect("existing material is reused");
        assert_eq!(reuse.ca, Certificates::Reused);
        assert_eq!(reuse.server, Certificates::Reused);
        assert_eq!(reuse.manager, Certificates::Reused);

        let server_sans = certificate_sans(tools, &commands, &layout.server_cert).expect("SANs");
        assert!(
            server_sans.contains("DNS:hypervisor-agent"),
            "{server_sans}"
        );
        assert!(
            server_sans.contains(&format!("IP Address:{ADDRESS}")),
            "{server_sans}"
        );
        assert!(
            !server_sans.contains(MANAGER_IDENTITY),
            "the server certificate must not carry the manager identity: {server_sans}"
        );

        let manager_sans = certificate_sans(tools, &commands, &layout.manager_cert).expect("SANs");
        assert!(manager_sans.contains(MANAGER_IDENTITY), "{manager_sans}");

        let server_text = openssl_text(&layout.server_cert);
        assert!(server_text.contains("CN=hypervisor-agent"), "{server_text}");
        assert!(server_text.contains("TLS Web Server Authentication"));
        let manager_text = openssl_text(&layout.manager_cert);
        assert!(
            manager_text.contains("CN=k8labs-provider-manager"),
            "{manager_text}"
        );
        assert!(manager_text.contains("TLS Web Client Authentication"));

        let ca_bits = key_bits(&layout.ca_key);
        assert_eq!(ca_bits, 4096, "the CA key must be 4096-bit RSA");
        let server_bits = key_bits(&layout.server_key);
        assert_eq!(server_bits, 2048);
    }

    #[test]
    fn stale_server_san_is_reissued_and_manager_is_kept() {
        let directory = tempfile::tempdir().expect("temp dir");
        let commands = real_commands();
        let tools: &dyn LifecycleRunner = &super::super::SystemRunner::new();
        ensure_certificates(tools, &commands, directory.path(), ADDRESS).expect("first install");
        let layout = TlsLayout::under(directory.path());
        let manager_before = fs::read(&layout.manager_cert).expect("manager certificate");

        let report = ensure_certificates(tools, &commands, directory.path(), "10.89.0.9")
            .expect("second install");
        assert_eq!(report.ca, Certificates::Reused);
        assert_eq!(report.server, Certificates::Reissued);
        assert_eq!(report.manager, Certificates::Reused);
        let sans = certificate_sans(tools, &commands, &layout.server_cert).expect("SANs");
        assert!(
            sans.contains("IP Address:10.89.0.9"),
            "the re-issued certificate must name the new address: {sans}"
        );
        assert!(!sans.contains(ADDRESS), "{sans}");
        assert_eq!(
            fs::read(&layout.manager_cert).expect("manager certificate"),
            manager_before
        );
    }

    #[test]
    fn manager_certificate_without_identity_is_reissued() {
        let directory = tempfile::tempdir().expect("temp dir");
        let commands = real_commands();
        let tools: &dyn LifecycleRunner = &super::super::SystemRunner::new();
        ensure_certificates(tools, &commands, directory.path(), ADDRESS).expect("first install");
        let layout = TlsLayout::under(directory.path());

        // Replace the manager leaf with one that lacks the SPIFFE URI SAN.
        fs::remove_file(&layout.manager_cert).expect("remove manager certificate");
        fs::write(
            &layout.manager_cert,
            fs::read(&layout.server_cert).expect("server certificate"),
        )
        .expect("install a stale manager certificate");

        let report = ensure_certificates(tools, &commands, directory.path(), ADDRESS)
            .expect("second install");
        assert_eq!(report.manager, Certificates::Reissued);
        let sans = certificate_sans(tools, &commands, &layout.manager_cert).expect("SANs");
        assert!(sans.contains(MANAGER_IDENTITY), "{sans}");
    }

    #[test]
    fn incomplete_pair_is_a_hard_error() {
        let directory = tempfile::tempdir().expect("temp dir");
        let commands = real_commands();
        let tools: &dyn LifecycleRunner = &super::super::SystemRunner::new();
        let layout = TlsLayout::under(directory.path());
        ensure_directory(&layout.directory, 0o700).expect("tls directory");
        fs::write(&layout.ca_key, "placeholder").expect("write key");

        let error = ensure_certificates(tools, &commands, directory.path(), ADDRESS)
            .expect_err("a key without its certificate must fail");
        assert!(
            error.to_string().contains("incomplete HostAgent CA"),
            "{error}"
        );
        assert!(error.to_string().contains("remove both files"));

        fs::remove_file(&layout.ca_key).expect("remove key");
        fs::write(&layout.server_cert, "placeholder").expect("write certificate");
        let error = ensure_certificates(tools, &commands, directory.path(), ADDRESS)
            .expect_err("a certificate without its key must fail");
        assert!(
            error.to_string().contains("incomplete HostAgent server"),
            "{error}"
        );
    }

    #[test]
    fn rendered_openssl_argv_matches_the_python_toolchain() {
        let commands = OpensslCommands::new("openssl");
        assert_eq!(
            args_of(&commands.genrsa(Path::new("/tls/ca.key"), 4096)),
            vec!["genrsa", "-out", "/tls/ca.key", "4096"]
        );
        assert_eq!(
            args_of(&commands.self_signed_ca(Path::new("/tls/ca.key"), Path::new("/tls/ca.crt"),)),
            vec![
                "req",
                "-x509",
                "-new",
                "-nodes",
                "-key",
                "/tls/ca.key",
                "-sha256",
                "-days",
                "365",
                "-subj",
                "/CN=k8labs-host-agent-ca",
                "-out",
                "/tls/ca.crt"
            ]
        );
        assert_eq!(
            args_of(&commands.req_new(
                Path::new("/tls/server.key"),
                "hypervisor-agent",
                Path::new("/tls/server.csr")
            )),
            vec![
                "req",
                "-new",
                "-key",
                "/tls/server.key",
                "-subj",
                "/CN=hypervisor-agent",
                "-out",
                "/tls/server.csr"
            ]
        );
        assert_eq!(
            args_of(&commands.x509_sign(
                Path::new("/tls/server.csr"),
                Path::new("/tls/ca.crt"),
                Path::new("/tls/ca.key"),
                Path::new("/tls/server.crt"),
                Path::new("/tls/server.ext"),
            )),
            vec![
                "x509",
                "-req",
                "-in",
                "/tls/server.csr",
                "-CA",
                "/tls/ca.crt",
                "-CAkey",
                "/tls/ca.key",
                "-CAcreateserial",
                "-out",
                "/tls/server.crt",
                "-days",
                "365",
                "-sha256",
                "-extfile",
                "/tls/server.ext",
            ]
        );
        assert_eq!(
            args_of(&commands.show_san(Path::new("/tls/server.crt"))),
            vec![
                "x509",
                "-in",
                "/tls/server.crt",
                "-noout",
                "-ext",
                "subjectAltName"
            ]
        );
        // Key material never reaches a logged command line.
        let spec = commands.x509_sign(
            Path::new("/tls/server.csr"),
            Path::new("/tls/ca.crt"),
            Path::new("/tls/ca.key"),
            Path::new("/tls/server.crt"),
            Path::new("/tls/server.ext"),
        );
        assert!(spec.secrets.contains(&"/tls/ca.key".to_string()));
    }

    #[test]
    fn settings_render_is_stable_and_round_trips() {
        let settings = AgentSettings {
            agent_address: ADDRESS.to_string(),
            server_name: SERVER_COMMON_NAME.to_string(),
            manager_identity: MANAGER_IDENTITY.to_string(),
            unit: "/home/u/.config/containers/systemd/k8labs-hypervisor-agent.container"
                .to_string(),
            tls_dir: "/home/u/.config/k8labs/host-agent/tls".to_string(),
            ssh_public_key: "/home/u/.config/k8labs/host-agent/ssh/id_ed25519.pub".to_string(),
            socket_root: "/tmp/ch-capi".to_string(),
            release_proxy_image: String::new(),
        };
        let rendered = settings.to_json();
        assert_eq!(
            rendered,
            "{\"agent_address\":\"10.89.0.2\",\"manager_identity\":\"spiffe://k8labs/provider/manager\",\"release_proxy_image\":\"\",\"server_name\":\"hypervisor-agent\",\"socket_root\":\"/tmp/ch-capi\",\"ssh_public_key\":\"/home/u/.config/k8labs/host-agent/ssh/id_ed25519.pub\",\"tls_dir\":\"/home/u/.config/k8labs/host-agent/tls\",\"unit\":\"/home/u/.config/containers/systemd/k8labs-hypervisor-agent.container\"}\n"
        );
        assert_eq!(
            AgentSettings::from_json(&rendered).expect("round trip"),
            settings
        );
    }

    #[test]
    fn settings_file_is_private() {
        let directory = tempfile::tempdir().expect("temp dir");
        let settings = AgentSettings {
            agent_address: ADDRESS.to_string(),
            server_name: SERVER_COMMON_NAME.to_string(),
            manager_identity: MANAGER_IDENTITY.to_string(),
            unit: "/unit".to_string(),
            tls_dir: "/tls".to_string(),
            ssh_public_key: "/key.pub".to_string(),
            socket_root: "/tmp/ch-capi".to_string(),
            release_proxy_image: String::new(),
        };
        let path = settings.write(directory.path()).expect("write settings");
        let mode = fs::metadata(&path).expect("metadata").permissions().mode() & 0o777;
        assert_eq!(mode, 0o600);
        assert_eq!(read_settings(directory.path()).expect("read"), settings);
        assert!(path.is_file());
    }

    #[test]
    fn missing_settings_names_the_command() {
        let directory = tempfile::tempdir().expect("temp dir");
        let error = read_settings(directory.path()).expect_err("missing settings");
        assert!(
            error.to_string().contains("k8labs agent install"),
            "{error}"
        );
        let error =
            AgentSettings::from_json("{\"agent_address\":\"10.89.0.2\"}").expect_err("incomplete");
        assert!(error.to_string().contains("missing server_name"), "{error}");
        let error = AgentSettings::from_json("[1,2]").expect_err("not an object");
        assert!(error.to_string().contains("invalid HostAgent settings"));
    }

    fn openssl_text(certificate: &Path) -> String {
        let output = Command::new("openssl")
            .args(["x509", "-in"])
            .arg(certificate)
            .args(["-noout", "-text"])
            .output()
            .expect("openssl runs");
        assert!(output.status.success(), "openssl x509 -text failed");
        String::from_utf8_lossy(&output.stdout).into_owned()
    }

    /// Key size in bits, measured from the rendered public modulus.
    fn key_bits(key: &Path) -> u32 {
        let output = Command::new("openssl")
            .args(["rsa", "-in"])
            .arg(key)
            .args(["-noout", "-modulus"])
            .output()
            .expect("openssl runs");
        assert!(output.status.success(), "openssl rsa -modulus failed");
        let text = String::from_utf8_lossy(&output.stdout).into_owned();
        let hex = text
            .trim()
            .strip_prefix("Modulus=")
            .expect("modulus is printed")
            .trim_start_matches('0');
        // Two hexadecimal digits per byte, eight bits per byte.
        u32::try_from(hex.len()).expect("modulus length") * 4
    }
}
