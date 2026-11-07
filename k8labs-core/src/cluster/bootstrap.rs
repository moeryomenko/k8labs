//! Bootstrap of the Kind management plane, ported from
//! `scripts/bootstrap_management.py`.
//!
//! The Python script is the authoritative behaviour and every step below is its
//! counterpart; the differences are the ones a Rust CLI needs (typed values
//! instead of dictionaries, one temp directory per step, and a `CommandRunner`
//! instead of `subprocess`):
//!
//! 1. **host endpoint** — the lab host reachable from a management pod is
//!    published in the Kind node's `/etc/hosts` as `host.containers.internal`;
//!    the address is read from there rather than assumed;
//! 2. **CoreDNS** — a managed `hosts` block is inserted into the `kube-system`
//!    Corefile so *management pods* resolve that name;
//! 3. **cert-manager** — the locked release manifest is applied and its
//!    deployments wait for `Available`;
//! 4. **CAPI core** — the locked core-components manifest is normalized
//!    (`${NAME:=default}` shell defaults resolved), `ClusterTopology=false` is
//!    flipped to `true` once, and the result is applied server-side;
//! 5. **provider** — the locked source tarball is extracted with a path-traversal
//!    and symlink-safe reader, the manager Deployment is patched with the
//!    locked image, the agent TLS flags, the hardened security context, the
//!    agent host alias, and the secret-backed volumes, the webhook manifests
//!    get cert-manager CA injection, and the release kustomization is applied
//!    with `-k` after `- ../agent` is dropped;
//! 6. **TLS secrets** — the three Secrets the patched manager mounts;
//! 7. **NetworkPolicy** — the manager's exact ingress and egress;
//! 8. **wait** — the five CRDs `Established` and the manager rollout.
//!
//! Every constant here that names a marker, a port, or a namespace is copied
//! from the Python script and is asserted by a test, so a drift between the two
//! implementations fails the build rather than a cluster.

use std::path::{Path, PathBuf};
use std::time::Duration;

use serde::Deserialize;
use serde_json::json;
use serde_yaml::Value;
use tracing::{debug, info};

use crate::agent::AgentSettings;
use crate::error::{Error, IoOp};
use crate::exec::CommandSpec;
use crate::lock::LockFile;

use super::workload::{kubectl_spec, normalize_manifest};
use super::{ClusterTools, CommandRunner};

/// Name the management pods use to reach the lab host.
pub const HOST_ENDPOINT_NAME: &str = "host.containers.internal";
/// The host port the provider publishes the workload apiserver on first.
pub const PROBE_PORT: u32 = 20000;
/// First line of the managed CoreDNS block.
pub const HOST_ENDPOINT_START: &str = "# BEGIN k8labs host API endpoint";
/// Last line of the managed CoreDNS block.
pub const HOST_ENDPOINT_END: &str = "# END k8labs host API endpoint";
/// First host port the provider publishes a workload VM port on.
pub const PUBLISH_PORT_START: u16 = 20_000;
/// Last host port the provider publishes a workload VM port on.
pub const PUBLISH_PORT_END: u16 = 21_000;
/// Port the HostAgent serves its mTLS API on.
pub const AGENT_PORT: u16 = 9444;
/// Namespace the provider manager runs in.
pub const PROVIDER_NAMESPACE: &str = "hypervisor-system";
/// Namespace cert-manager runs in.
pub const CERT_MANAGER_NAMESPACE: &str = "cert-manager";
/// Namespace holding the CoreDNS ConfigMap.
pub const KUBE_SYSTEM_NAMESPACE: &str = "kube-system";
/// Name of the CoreDNS ConfigMap.
pub const COREDNS_CONFIGMAP: &str = "coredns";
/// Lock artifact id of the cert-manager release manifest.
pub const CERT_MANAGER_ARTIFACT: &str = "cert-manager-v1.21.2-manifest";
/// Lock artifact id of the CAPI core-components manifest.
pub const CAPI_ARTIFACT: &str = "cluster-api-v1.14.2-core-components";
/// Lock OCI image id of the provider manager and HostAgent image.
pub const PROVIDER_IMAGE_ID: &str = "cluster-api-hypervisor";
/// The marker the CAPI manifest carries before it is flipped.
pub const CAPI_TOPOLOGY_OFF: &str = "ClusterTopology=false";
/// The marker the CAPI manifest must carry when it is applied.
pub const CAPI_TOPOLOGY_ON: &str = "ClusterTopology=true";
/// Name of the provider manager Deployment.
pub const MANAGER_DEPLOYMENT: &str = "controller-manager";
/// Name of the provider manager container.
pub const MANAGER_CONTAINER: &str = "manager";
/// Name of the provider webhook Service the CA is injected for.
pub const WEBHOOK_SERVICE: &str = "webhook-service";
/// Annotation cert-manager reads to inject the CA bundle.
pub const CA_INJECTION_ANNOTATION: &str = "cert-manager.io/inject-ca-from";
/// Value of [`CA_INJECTION_ANNOTATION`].
pub const CA_INJECTION_VALUE: &str = "hypervisor-system/hypervisor-webhook-serving";
/// Kustomize resource the release overlay lists and the CLI drops.
pub const AGENT_RESOURCE: &str = "- ../agent";
/// Secret holding the manager's client certificate for the agent.
pub const AGENT_CLIENT_SECRET: &str = "k8labs-manager-agent-client";
/// Secret holding the CA that signed the agent's server certificate.
pub const AGENT_CA_SECRET: &str = "k8labs-host-agent-ca";
/// Secret holding the public half of the agent's SSH key.
pub const SSH_KEY_SECRET: &str = "k8labs-manager-ssh-public-key";
/// Key the SSH public key is stored under.
pub const SSH_KEY_FILE: &str = "ssh-lab.pub";
/// Where the manager mounts the SSH public key.
pub const SSH_KEY_MOUNT: &str = "/etc/k8labs/ssh";
/// Environment variable naming the mounted SSH public key.
pub const SSH_KEY_VARIABLE: &str = "HYPERVISOR_SSH_PUBLIC_KEY_FILE";
/// The CRDs `bootstrap` waits to be `Established`.
pub const REQUIRED_CRDS: [&str; 5] = [
    "clusters.cluster.x-k8s.io",
    "hypervisorclusters.infrastructure.cluster.x-k8s.io",
    "hypervisorclustertemplates.infrastructure.cluster.x-k8s.io",
    "hypervisormachines.infrastructure.cluster.x-k8s.io",
    "hypervisormachinetemplates.infrastructure.cluster.x-k8s.io",
];
/// Aggregate `kubectl wait` timeout for the CRDs and the manager.
pub const WAIT_TIMEOUT: Duration = Duration::from_secs(300);

/// The plan one bootstrap run needs beyond the tools.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BootstrapPlan {
    /// Verified cache generation directory holding the locked artifacts.
    pub cache: PathBuf,
    /// Provider source archive inside the cache.
    pub provider_source: PathBuf,
    /// Tool invocation timeout.
    pub timeout: Duration,
}

/// The three Secrets and the CA the manager mounts.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct HostAgentSecrets {
    /// The agent's server CA (`ca.crt`).
    pub ca: PathBuf,
    /// The manager's client certificate (`manager.crt`).
    pub manager_cert: PathBuf,
    /// The manager's client key (`manager.key`).
    pub manager_key: PathBuf,
    /// The agent's public SSH key.
    pub ssh_public_key: PathBuf,
}

impl HostAgentSecrets {
    /// The TLS inputs an installed HostAgent recorded in `settings.json`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] naming every missing input, which is what an
    /// operator sees when `cluster up` runs before `agent install`.
    pub fn from_settings(settings: &AgentSettings) -> Result<Self, Error> {
        let tls = PathBuf::from(&settings.tls_dir);
        let secrets = Self {
            ca: tls.join("ca.crt"),
            manager_cert: tls.join("manager.crt"),
            manager_key: tls.join("manager.key"),
            ssh_public_key: PathBuf::from(&settings.ssh_public_key),
        };
        secrets.require()?;
        Ok(secrets)
    }

    /// Check every input exists.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] naming each missing file.
    pub fn require(&self) -> Result<(), Error> {
        let mut missing = Vec::new();
        for path in [
            &self.ca,
            &self.manager_cert,
            &self.manager_key,
            &self.ssh_public_key,
        ] {
            if !path.is_file() {
                missing.push(path.display().to_string());
            }
        }
        if missing.is_empty() {
            Ok(())
        } else {
            Err(Error::Cluster(format!(
                "HostAgent TLS inputs are missing: {}; run `k8labs agent install` first",
                missing.join(", ")
            )))
        }
    }
}

/// The agent-facing settings a bootstrap needs.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct BootstrapSettings {
    /// The agent's address on the Kind network.
    pub agent_address: String,
    /// The DNS name the agent's server certificate carries.
    pub server_name: String,
    /// The TLS inputs the manager mounts.
    pub secrets: HostAgentSecrets,
}

impl BootstrapSettings {
    /// Settings from an installed HostAgent.
    ///
    /// # Errors
    ///
    /// See [`HostAgentSecrets::from_settings`].
    pub fn from_agent_settings(settings: &AgentSettings) -> Result<Self, Error> {
        Ok(Self {
            agent_address: settings.agent_address.clone(),
            server_name: settings.server_name.clone(),
            secrets: HostAgentSecrets::from_settings(settings)?,
        })
    }
}

/// The address of the lab host as the Kind node's `/etc/hosts` records it.
///
/// The Kind node sees the host under `host.containers.internal`; the management
/// pods must see the same address. Only IPv4 addresses are accepted, and
/// loopback, unspecified, multicast, and broadcast addresses are refused: a pod
/// that resolved the name to its own loopback would silently talk to itself,
/// which is exactly the failure `research/linux-sched/GATES.md` records.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the mapping is missing, ambiguous, or unsafe.
pub fn parse_host_endpoint_address(hosts: &str) -> Result<String, Error> {
    let mut addresses = std::collections::BTreeSet::new();
    for line in hosts.lines() {
        let comment_free = line.split('#').next().unwrap_or_default();
        let fields: Vec<&str> = comment_free.split_whitespace().collect();
        if fields.len() < 2 || !fields[1..].contains(&HOST_ENDPOINT_NAME) {
            continue;
        }
        let address: std::net::Ipv4Addr = fields[0].parse().map_err(|_| {
            Error::Cluster(format!(
                "invalid {HOST_ENDPOINT_NAME} address in the Kind node hosts file"
            ))
        })?;
        if address.is_unspecified()
            || address.is_loopback()
            || address.is_multicast()
            || address.is_broadcast()
        {
            return Err(Error::Cluster(format!(
                "unsafe {HOST_ENDPOINT_NAME} address {address} in the Kind node hosts file"
            )));
        }
        addresses.insert(address.to_string());
    }
    match addresses.len() {
        0 => Err(Error::Cluster(format!(
            "{HOST_ENDPOINT_NAME} mapping not found in the Kind node hosts file"
        ))),
        1 => Ok(addresses.into_iter().next().unwrap_or_default()),
        _ => Err(Error::Cluster(format!(
            "multiple {HOST_ENDPOINT_NAME} addresses found in the Kind node hosts file"
        ))),
    }
}

/// Read `/etc/hosts` from the Kind node container and return the host address.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `podman` fails and [`Error::Cluster`] when the
/// mapping is unusable.
pub fn discover_host_endpoint_address(
    runner: &dyn CommandRunner,
    tools: &ClusterTools,
    node: &str,
) -> Result<String, Error> {
    let spec = CommandSpec::new(
        tools.podman.as_os_str().to_owned(),
        [
            std::ffi::OsString::from("exec"),
            std::ffi::OsString::from(node),
            std::ffi::OsString::from("cat"),
            std::ffi::OsString::from("/etc/hosts"),
        ],
    );
    let hosts = runner
        .run(&spec, None, &tools.exec_options())
        .map_err(|error| {
            Error::Cluster(format!(
                "unable to read the hosts file from Kind node {node:?}: {}",
                error.report()
            ))
        })?;
    parse_host_endpoint_address(&hosts)
}

/// The host address a management pod can actually reach.
///
/// Kind writes `host.containers.internal` as a link-local address
/// (`169.254.1.2`) that only answers when Podman's own host-forwarding binds
/// it. This lab publishes workload ports from a `passt` process bound to the
/// host stack instead, so the link-local address accepts no connection: the
/// provider reaches the workload apiserver through CoreDNS and fails with
/// `cluster is not reachable`, leaving every Machine `NotReady` even though the
/// nodes are up.
///
/// The addresses that do answer are the host's own interface addresses, so each
/// candidate is probed from inside the Kind node before it is returned.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `podman` fails, and [`Error::Cluster`] when the
/// hosts mapping is unusable or no candidate address answers.
pub fn resolve_host_endpoint_address(
    runner: &dyn CommandRunner,
    tools: &ClusterTools,
    node: &str,
) -> Result<String, Error> {
    let discovered = discover_host_endpoint_address(runner, tools, node)?;
    let mut candidates = vec![discovered.clone()];
    candidates.extend(host_interface_addresses(runner, tools)?);
    candidates.dedup();

    for candidate in candidates {
        if host_address_answers(runner, tools, node, &candidate) {
            if candidate != discovered {
                info!(
                    rejected = %discovered,
                    selected = %candidate,
                    "the Kind hosts entry does not answer; using a host address that does"
                );
            }
            return Ok(candidate);
        }
    }

    Err(Error::Cluster(format!(
        "no host address answers from Kind node {node:?}; the workload apiserver \
         is published on the host stack and the management plane needs a \
         reachable address for {HOST_ENDPOINT_NAME}"
    )))
}

/// The IPv4 addresses the host holds, in a stable order.
fn host_interface_addresses(
    runner: &dyn CommandRunner,
    tools: &ClusterTools,
) -> Result<Vec<String>, Error> {
    let spec = CommandSpec::new(
        "ip",
        [
            std::ffi::OsString::from("-4"),
            std::ffi::OsString::from("-o"),
            std::ffi::OsString::from("addr"),
            std::ffi::OsString::from("show"),
        ],
    );
    let listing = match runner.run(&spec, None, &tools.exec_options()) {
        Ok(listing) => listing,
        Err(error) => {
            debug!(%error, "listing host addresses failed; only the Kind mapping is probed");
            return Ok(Vec::new());
        }
    };
    Ok(selectable_host_addresses(&listing))
}

/// The addresses from `ip -4 -o addr show` a Kind node could reach, sorted.
///
/// Loopback, unspecified, and link-local addresses are dropped: none of them
/// can carry a connection from inside the Kind container.
fn selectable_host_addresses(listing: &str) -> Vec<String> {
    let mut addresses: Vec<String> = Vec::new();
    for line in listing.lines() {
        let fields: Vec<&str> = line.split_whitespace().collect();
        let Some(position) = fields.iter().position(|field| *field == "inet") else {
            continue;
        };
        let Some(cidr) = fields.get(position + 1) else {
            continue;
        };
        let Some((address, _)) = cidr.split_once('/') else {
            continue;
        };
        let Ok(address) = address.parse::<std::net::Ipv4Addr>() else {
            continue;
        };
        if address.is_loopback() || address.is_unspecified() || address.is_link_local() {
            continue;
        }
        addresses.push(address.to_string());
    }
    addresses.sort();
    addresses.dedup();
    addresses
}

/// Whether `address` serves the workload apiserver to a Kind node.
///
/// The probe makes a real HTTPS request to the published health endpoint. A
/// plain TCP connect is not enough: `passt` accepts the handshake on every host
/// address and only carries the connection for the ones it can route back, so
/// a TCP probe reports success for addresses that never answer.
fn host_address_answers(
    runner: &dyn CommandRunner,
    tools: &ClusterTools,
    node: &str,
    address: &str,
) -> bool {
    let script = format!(
        "timeout 6 curl -sk -o /dev/null -w '%{{http_code}}' \
         https://{address}:{PROBE_PORT}/healthz 2>/dev/null"
    );
    let spec = CommandSpec::new(
        tools.podman.as_os_str().to_owned(),
        [
            std::ffi::OsString::from("exec"),
            std::ffi::OsString::from(node),
            std::ffi::OsString::from("sh"),
            std::ffi::OsString::from("-c"),
            std::ffi::OsString::from(script),
        ],
    );
    matches!(runner.run(&spec, None, &tools.exec_options()), Ok(output) if output.trim() == "200")
}
/// The Corefile with the managed host endpoint block inserted or replaced.
///
/// The block is recognized by its exact marker lines, so re-running bootstrap
/// replaces it in place instead of growing the file. A file with only one
/// marker, or with the end before the start, is refused rather than repaired.
/// An unmanaged `host.containers.internal` entry, or an unmanaged `hosts`
/// plugin, is refused too: both would fight the managed block.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when `address` is unsafe or the Corefile cannot
/// take the block.
pub fn corefile_with_host_endpoint(corefile: &str, address: &str) -> Result<String, Error> {
    let parsed: std::net::Ipv4Addr = address
        .parse()
        .map_err(|_| Error::Cluster(format!("invalid host endpoint address {address:?}")))?;
    if parsed.is_unspecified()
        || parsed.is_loopback()
        || parsed.is_multicast()
        || parsed.is_broadcast()
    {
        return Err(Error::Cluster(format!(
            "unsafe host endpoint address {address:?}"
        )));
    }
    let block = format!(
        "{HOST_ENDPOINT_START}\n    hosts {{\n        {parsed} {HOST_ENDPOINT_NAME}\n        \
         fallthrough\n    }}\n    {HOST_ENDPOINT_END}"
    );

    let start = corefile.find(HOST_ENDPOINT_START);
    let end = corefile.find(HOST_ENDPOINT_END);
    match (start, end) {
        (Some(start), Some(end)) if end < start => Err(Error::Cluster(
            "malformed managed host endpoint block in the CoreDNS Corefile".to_string(),
        )),
        (Some(_), None) | (None, Some(_)) => Err(Error::Cluster(
            "malformed managed host endpoint block in the CoreDNS Corefile".to_string(),
        )),
        (Some(start), Some(end)) => {
            let line_start = corefile[..start].rfind('\n').map_or(0, |index| index + 1);
            let line_end = corefile[end..]
                .find('\n')
                .map_or(corefile.len(), |index| end + index + 1);
            Ok(format!(
                "{}{}\n{}",
                &corefile[..line_start],
                block,
                &corefile[line_end..]
            ))
        }
        (None, None) => {
            for line in corefile.lines() {
                let comment_free = line.split('#').next().unwrap_or_default();
                let fields: Vec<&str> = comment_free.split_whitespace().collect();
                if fields.len() < 2 || !fields[1..].contains(&HOST_ENDPOINT_NAME) {
                    continue;
                }
                if fields[0] == address {
                    return Ok(corefile.to_string());
                }
                return Err(Error::Cluster(format!(
                    "conflicting unmanaged {HOST_ENDPOINT_NAME} mapping in the CoreDNS Corefile"
                )));
            }
            if has_unmanaged_hosts_plugin(corefile) {
                return Err(Error::Cluster(
                    "unmanaged hosts plugin in the CoreDNS Corefile".to_string(),
                ));
            }
            let position = root_server_block_end(corefile).ok_or_else(|| {
                Error::Cluster("unable to locate the CoreDNS .:53 server block".to_string())
            })?;
            Ok(format!(
                "{}\n{}{}",
                &corefile[..position],
                block,
                &corefile[position..]
            ))
        }
    }
}

/// Whether the Corefile already has a `hosts` plugin outside a managed block.
///
/// The managed block contains one, so it is removed before the scan.
fn has_unmanaged_hosts_plugin(corefile: &str) -> bool {
    corefile.lines().any(|line| {
        let trimmed = line.trim_start();
        trimmed.starts_with("hosts")
            && trimmed[5..]
                .chars()
                .next()
                .map_or(true, |next| next.is_whitespace() || next == '{')
    })
}

/// Byte offset just past the `.:53 {` line of the root server block.
fn root_server_block_end(corefile: &str) -> Option<usize> {
    let mut offset = 0;
    for line in corefile.split_inclusive('\n') {
        let trimmed = line.trim();
        if trimmed.starts_with(".:53") && trimmed.ends_with('{') {
            return Some(offset + line.len());
        }
        offset += line.len();
    }
    None
}

/// Read the cluster CA's fingerprint, for a report line.
#[must_use]
pub fn certificate_fingerprint(openssl: &Path, certificate: &Path) -> Option<String> {
    let output = std::process::Command::new(openssl)
        .args(["x509", "-in"])
        .arg(certificate)
        .args(["-noout", "-fingerprint", "-sha256"])
        .env("LC_ALL", "C")
        .output()
        .ok()?;
    if !output.status.success() {
        return None;
    }
    let text = String::from_utf8_lossy(&output.stdout);
    text.lines().find_map(|line| {
        line.split_once('=')
            .map(|(_, value)| value.trim().to_string())
    })
}

impl super::ClusterManager {
    /// Apply `manifest` server-side with `--force-conflicts`.
    ///
    /// The file is passed as a path so a large release manifest is not held in
    /// a pipe, and the server-side apply lets the CLI reconcile objects other
    /// tooling created.
    fn apply_file(
        &self,
        runner: &dyn CommandRunner,
        manifest: &Path,
        timeout: Duration,
    ) -> Result<(), Error> {
        let spec = CommandSpec::new(
            self.tools.kubectl.as_os_str().to_owned(),
            [
                std::ffi::OsString::from("--context"),
                std::ffi::OsString::from(&self.tools.context),
                std::ffi::OsString::from("apply"),
                std::ffi::OsString::from("--server-side"),
                std::ffi::OsString::from("--force-conflicts"),
                std::ffi::OsString::from("-f"),
                manifest.as_os_str().to_owned(),
            ],
        );
        runner.run(
            &spec,
            None,
            &self.tools.exec_options().with_timeout(timeout),
        )?;
        Ok(())
    }

    /// Apply `manifest` server-side from standard input.
    fn apply_stdin(
        &self,
        runner: &dyn CommandRunner,
        manifest: &str,
        timeout: Duration,
    ) -> Result<(), Error> {
        let spec = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &["apply", "--server-side", "-f", "-"],
        );
        runner.run(
            &spec,
            Some(manifest),
            &self.tools.exec_options().with_timeout(timeout),
        )?;
        Ok(())
    }

    /// Bootstrap cert-manager, CAPI, and the provider manager.
    ///
    /// `node` is the Kind node container whose `/etc/hosts` names the lab host.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when a locked artifact is missing or the
    /// source archive is unsafe, and [`Error::Exec`] when a tool fails.
    pub fn bootstrap(
        &self,
        runner: &dyn CommandRunner,
        lock: &LockFile,
        plan: &BootstrapPlan,
        settings: &BootstrapSettings,
        node: &str,
    ) -> Result<BootstrapReport, Error> {
        let mut report = BootstrapReport::default();
        for (id, path) in [
            (
                CERT_MANAGER_ARTIFACT,
                self.cache_file(lock, &plan.cache, CERT_MANAGER_ARTIFACT)?,
            ),
            (
                CAPI_ARTIFACT,
                self.cache_file(lock, &plan.cache, CAPI_ARTIFACT)?,
            ),
        ] {
            if !path.is_file() {
                return Err(Error::Cluster(format!(
                    "verified cache entry {id} disappeared: {}",
                    path.display()
                )));
            }
        }

        // 1. The lab host address, and CoreDNS resolving it for management pods.
        let host_address = resolve_host_endpoint_address(runner, &self.tools, node)?;
        report.host_address = host_address.clone();
        self.apply_management_dns(runner, &host_address)?;

        // 2. cert-manager, then the CAPI core components it issues certificates for.
        let cert_manager = self.cache_file(lock, &plan.cache, CERT_MANAGER_ARTIFACT)?;
        self.apply_file(runner, &cert_manager, plan.timeout)?;
        self.wait_for_deployments(runner, CERT_MANAGER_NAMESPACE, plan.timeout)?;

        let capi = self.cache_file(lock, &plan.cache, CAPI_ARTIFACT)?;
        let normalized = capi_manifest(
            &std::fs::read_to_string(&capi)
                .map_err(|source| Error::io(IoOp::Read, &capi, source))?,
        )?;
        let work = TempDirectory::new("k8labs-capi")?;
        let normalized_path = work.path.join("core-components.yaml");
        crate::snapshot::write_synced(&normalized_path, normalized.as_bytes())?;
        self.apply_file(runner, &normalized_path, plan.timeout)?;
        report.capi_applied = true;

        // 3. The provider: source, image, TLS flags, webhooks, and release overlay.
        let source = TempDirectory::new("k8labs-provider")?;
        let root = extract_provider_source(&plan.provider_source, &source.path)?;
        let image = locked_reference(lock, PROVIDER_IMAGE_ID)?;
        patch_manager_deployment(&root, &image, settings)?;
        patch_webhook_manifests(&root)?;
        self.apply_tls_secrets(runner, settings)?;
        self.apply_provider(runner, &root, plan.timeout)?;
        self.apply_manager_network_policy(runner, &settings.agent_address, &host_address)?;

        // 4. The controllers the workload cluster needs.
        self.wait_for_management(runner, plan.timeout)?;
        report.manager_ready = true;
        info!(
            host = %host_address,
            agent = %settings.agent_address,
            "management plane bootstrapped"
        );
        Ok(report)
    }

    /// The cache path of a locked artifact.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the lock does not name it.
    pub fn cache_file(
        &self,
        lock: &LockFile,
        cache: &Path,
        artifact: &str,
    ) -> Result<PathBuf, Error> {
        let entry = lock
            .artifact(artifact)
            .ok_or_else(|| Error::Cluster(format!("the lock has no artifact named {artifact}")))?;
        Ok(cache.join(&entry.cache_path))
    }

    /// Insert or replace the managed CoreDNS host endpoint block.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the Corefile cannot take the block and
    /// [`Error::Exec`] when `kubectl` fails.
    pub fn apply_management_dns(
        &self,
        runner: &dyn CommandRunner,
        host_address: &str,
    ) -> Result<(), Error> {
        let spec = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "-n",
                KUBE_SYSTEM_NAMESPACE,
                "get",
                "configmap",
                COREDNS_CONFIGMAP,
                "-o",
                "json",
            ],
        );
        let document = runner
            .run(&spec, None, &self.tools.exec_options())
            .map_err(|error| {
                Error::Cluster(format!(
                    "unable to read {KUBE_SYSTEM_NAMESPACE}/{COREDNS_CONFIGMAP} Corefile: {}",
                    error.report()
                ))
            })?;
        let value: serde_json::Value = serde_json::from_str(&document).map_err(|error| {
            Error::Cluster(format!(
                "unable to read {KUBE_SYSTEM_NAMESPACE}/{COREDNS_CONFIGMAP} Corefile: {error}"
            ))
        })?;
        let corefile = value
            .get("data")
            .and_then(|data| data.get("Corefile"))
            .and_then(serde_json::Value::as_str)
            .ok_or_else(|| {
                Error::Cluster(format!(
                    "unable to read {KUBE_SYSTEM_NAMESPACE}/{COREDNS_CONFIGMAP} Corefile"
                ))
            })?;
        let updated = corefile_with_host_endpoint(corefile, host_address)?;
        if updated == corefile {
            debug!("CoreDNS already resolves the host endpoint");
            return Ok(());
        }
        let patch = serde_json::json!({"data": {"Corefile": updated}}).to_string();
        let spec = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "-n",
                KUBE_SYSTEM_NAMESPACE,
                "patch",
                "configmap",
                COREDNS_CONFIGMAP,
                "--type=merge",
                "--patch",
                &patch,
            ],
        );
        runner.run(&spec, None, &self.tools.exec_options())?;
        info!(address = host_address, "CoreDNS resolves the host endpoint");
        Ok(())
    }

    /// Wait for every Deployment in `namespace` to report `Available`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when the wait times out.
    pub fn wait_for_deployments(
        &self,
        runner: &dyn CommandRunner,
        namespace: &str,
        timeout: Duration,
    ) -> Result<(), Error> {
        let wait = format!("{}s", timeout.as_secs());
        let spec = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "-n",
                namespace,
                "wait",
                "--for=condition=Available",
                "deployment",
                "--all",
                "--timeout",
                &wait,
            ],
        );
        runner.run(&spec, None, &self.tools.wait_options(timeout))?;
        Ok(())
    }

    /// Create the three Secrets the patched manager mounts.
    ///
    /// Each Secret is rendered with `kubectl create … --dry-run=client -o yaml`
    /// and applied server-side, so the command set matches the Python script
    /// and no secret value is ever written by the CLI itself.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when an input is missing and [`Error::Exec`]
    /// when `kubectl` fails.
    pub fn apply_tls_secrets(
        &self,
        runner: &dyn CommandRunner,
        settings: &BootstrapSettings,
    ) -> Result<(), Error> {
        settings.secrets.require()?;
        let timeout = self.tools.timeout;

        let namespace = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "create",
                "namespace",
                PROVIDER_NAMESPACE,
                "--dry-run=client",
                "-o",
                "yaml",
            ],
        );
        let created = runner.run(&namespace, None, &self.tools.exec_options())?;
        self.apply_stdin(runner, &created, timeout)?;

        let client = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "-n",
                PROVIDER_NAMESPACE,
                "create",
                "secret",
                "tls",
                AGENT_CLIENT_SECRET,
                &format!("--cert={}", settings.secrets.manager_cert.display()),
                &format!("--key={}", settings.secrets.manager_key.display()),
                "--dry-run=client",
                "-o",
                "yaml",
            ],
        );
        let created = runner.run(&client, None, &self.tools.exec_options())?;
        self.apply_stdin(runner, &created, timeout)?;

        let ca = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "-n",
                PROVIDER_NAMESPACE,
                "create",
                "secret",
                "generic",
                AGENT_CA_SECRET,
                &format!("--from-file=ca.crt={}", settings.secrets.ca.display()),
                "--dry-run=client",
                "-o",
                "yaml",
            ],
        );
        let created = runner.run(&ca, None, &self.tools.exec_options())?;
        self.apply_stdin(runner, &created, timeout)?;

        let ssh = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "-n",
                PROVIDER_NAMESPACE,
                "create",
                "secret",
                "generic",
                SSH_KEY_SECRET,
                &format!(
                    "--from-file={SSH_KEY_FILE}={}",
                    settings.secrets.ssh_public_key.display()
                ),
                "--dry-run=client",
                "-o",
                "yaml",
            ],
        );
        let created = runner.run(&ssh, None, &self.tools.exec_options())?;
        self.apply_stdin(runner, &created, timeout)?;
        info!("agent TLS and SSH Secrets applied");
        Ok(())
    }

    /// Apply the provider release overlay with `kubectl apply -k`.
    ///
    /// `- ../agent` is dropped from the release kustomization first: the agent
    /// runs as a host service, and the overlay's copy would start a second one
    /// in the cluster.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the overlay no longer lists the agent
    /// resource and [`Error::Exec`] when `kubectl` fails.
    pub fn apply_provider(
        &self,
        runner: &dyn CommandRunner,
        source: &Path,
        timeout: Duration,
    ) -> Result<(), Error> {
        let release = source.join("config/release");
        let kustomization = release.join("kustomization.yaml");
        if !kustomization.is_file() {
            return Err(Error::Cluster(format!(
                "the locked provider source lacks the release kustomization: {}",
                release.display()
            )));
        }
        let resources = std::fs::read_to_string(&kustomization)
            .map_err(|source| Error::io(IoOp::Read, &kustomization, source))?;
        let filtered = strip_agent_resource(&resources)?;
        crate::snapshot::write_synced(&kustomization, filtered.as_bytes())?;
        let spec = CommandSpec::new(
            self.tools.kubectl.as_os_str().to_owned(),
            [
                std::ffi::OsString::from("--context"),
                std::ffi::OsString::from(&self.tools.context),
                std::ffi::OsString::from("apply"),
                std::ffi::OsString::from("--server-side"),
                std::ffi::OsString::from("--force-conflicts"),
                std::ffi::OsString::from("-k"),
                release.as_os_str().to_owned(),
            ],
        );
        runner.run(
            &spec,
            None,
            &self.tools.exec_options().with_timeout(timeout),
        )?;
        Ok(())
    }

    /// Apply the manager's NetworkPolicy.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when `kubectl` fails.
    pub fn apply_manager_network_policy(
        &self,
        runner: &dyn CommandRunner,
        agent_address: &str,
        host_address: &str,
    ) -> Result<(), Error> {
        let policy = manager_network_policy(agent_address, host_address);
        self.apply_stdin(runner, &policy, self.tools.timeout)
    }

    /// Wait for the five CRDs and the manager rollout.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when the wait times out.
    pub fn wait_for_management(
        &self,
        runner: &dyn CommandRunner,
        timeout: Duration,
    ) -> Result<(), Error> {
        let wait = format!("{}s", timeout.as_secs());
        let definitions: Vec<String> = REQUIRED_CRDS
            .iter()
            .map(|crd| format!("customresourcedefinition/{crd}"))
            .collect();
        let argv = wait_argv_definitions(&definitions, "Established", &wait);
        let references: Vec<&str> = argv.iter().map(String::as_str).collect();
        let spec = kubectl_spec(&self.tools.kubectl, &self.tools.context, &references);
        runner.run(&spec, None, &self.tools.wait_options(timeout))?;
        let spec = kubectl_spec(
            &self.tools.kubectl,
            &self.tools.context,
            &[
                "-n",
                PROVIDER_NAMESPACE,
                "rollout",
                "status",
                &format!("deployment/{MANAGER_DEPLOYMENT}"),
                "--timeout",
                &wait,
            ],
        );
        runner.run(&spec, None, &self.tools.wait_options(timeout))?;
        Ok(())
    }
}

/// What one bootstrap run did.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct BootstrapReport {
    /// The lab host address management pods reach the HostAgent at.
    pub host_address: String,
    /// Whether the CAPI core components were applied.
    pub capi_applied: bool,
    /// Whether the provider manager rollout finished.
    pub manager_ready: bool,
}

/// A temporary directory removed when it is dropped.
#[derive(Debug)]
struct TempDirectory {
    path: PathBuf,
}

impl TempDirectory {
    fn new(prefix: &str) -> Result<Self, Error> {
        let path = std::env::temp_dir().join(format!(
            "{prefix}-{}-{:?}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map(|elapsed| elapsed.as_nanos())
                .unwrap_or_default()
        ));
        std::fs::create_dir_all(&path)
            .map_err(|source| Error::io(IoOp::CreateDir, &path, source))?;
        Ok(Self { path })
    }
}

impl Drop for TempDirectory {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.path);
    }
}

/// `kubectl wait --for=condition=<condition> <targets…> --timeout <timeout>`.
#[must_use]
pub fn wait_argv_definitions(
    definitions: &[String],
    condition: &str,
    timeout: &str,
) -> Vec<String> {
    let mut argv = vec!["wait".to_string(), format!("--for=condition={condition}")];
    argv.extend(definitions.iter().cloned());
    argv.push("--timeout".to_string());
    argv.push(timeout.to_string());
    argv
}

/// The normalized CAPI core components with `ClusterTopology` enabled.
///
/// The release manifest carries `${CLUSTER_TOPOLOGY:=false}` in the controller
/// arguments; [`normalize_manifest`] resolves the shell default, which leaves
/// exactly one `ClusterTopology=false` to flip. A manifest without it is not
/// the manifest this build understands, so it is refused instead of applied
/// with topology silently disabled.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the normalized manifest has no
/// `ClusterTopology=false`.
pub fn capi_manifest(source: &str) -> Result<String, Error> {
    let normalized = normalize_manifest(source);
    if !normalized.contains(CAPI_TOPOLOGY_OFF) {
        return Err(Error::Cluster(
            "the normalized CAPI manifest must enable ClusterTopology".to_string(),
        ));
    }
    Ok(normalized.replacen(CAPI_TOPOLOGY_OFF, CAPI_TOPOLOGY_ON, 1))
}

/// The release kustomization with `- ../agent` removed.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the overlay no longer lists the agent
/// resource, which means the release layout changed under the bootstrap.
pub fn strip_agent_resource(kustomization: &str) -> Result<String, Error> {
    if !kustomization.contains(AGENT_RESOURCE) {
        return Err(Error::Cluster(
            "the provider release kustomization no longer exposes the expected agent resource"
                .to_string(),
        ));
    }
    let mut filtered: String = kustomization
        .lines()
        .filter(|line| line.trim() != AGENT_RESOURCE)
        .map(|line| {
            let mut owned = line.to_string();
            owned.push('\n');
            owned
        })
        .collect();
    if filtered.is_empty() || !filtered.ends_with('\n') {
        filtered.push('\n');
    }
    Ok(filtered)
}

/// The manager NetworkPolicy the bootstrap applies.
///
/// The exact port set is what the provider needs and nothing more: the webhook
/// it serves, the HostAgent's mTLS API, the published workload ports on the lab
/// host, cluster DNS, and the apiserver.
#[must_use]
pub fn manager_network_policy(agent_address: &str, host_address: &str) -> String {
    let policy = serde_json::json!({
        "apiVersion": "networking.k8s.io/v1",
        "kind": "NetworkPolicy",
        "metadata": {
            "name": MANAGER_DEPLOYMENT,
            "namespace": PROVIDER_NAMESPACE,
        },
        "spec": {
            "podSelector": {"matchLabels": {"control-plane": MANAGER_DEPLOYMENT}},
            "policyTypes": ["Ingress", "Egress"],
            "ingress": [{"ports": [{"protocol": "TCP", "port": 9443}]}],
            "egress": [
                {
                    "to": [{"ipBlock": {"cidr": format!("{agent_address}/32")}}],
                    "ports": [{"protocol": "TCP", "port": AGENT_PORT}],
                },
                {
                    "to": [{"ipBlock": {"cidr": format!("{host_address}/32")}}],
                    "ports": [{
                        "protocol": "TCP",
                        "port": PUBLISH_PORT_START,
                        "endPort": PUBLISH_PORT_END,
                    }],
                },
                {
                    "to": [{
                        "namespaceSelector": {
                            "matchLabels": {"kubernetes.io/metadata.name": KUBE_SYSTEM_NAMESPACE}
                        },
                        "podSelector": {"matchLabels": {"k8s-app": "kube-dns"}},
                    }],
                    "ports": [
                        {"protocol": "UDP", "port": 53},
                        {"protocol": "TCP", "port": 53},
                    ],
                },
                {
                    "ports": [
                        {"protocol": "TCP", "port": 443},
                        {"protocol": "TCP", "port": 6443},
                    ],
                },
            ],
        },
    });
    let mut rendered = serde_yaml::to_string(&policy).unwrap_or_default();
    if !rendered.ends_with('\n') {
        rendered.push('\n');
    }
    rendered
}

/// Extract the provider source archive into `destination` safely.
///
/// The reader refuses any member that escapes the destination (absolute paths,
/// `..` components, or a symlink whose target leaves the tree), any symlink or
/// hard link, and any entry that is neither a regular file nor a directory. The
/// archive must contain exactly one top-level directory, which is returned.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the archive is empty, contains an unsafe
/// member, or does not hold exactly one root, and [`Error::Io`] when a member
/// cannot be written.
pub fn extract_provider_source(archive: &Path, destination: &Path) -> Result<PathBuf, Error> {
    std::fs::create_dir_all(destination)
        .map_err(|source| Error::io(IoOp::CreateDir, destination, source))?;
    let listing = CommandSpec::new(
        "tar",
        [
            std::ffi::OsString::from("-tzf"),
            archive.as_os_str().to_owned(),
        ],
    );
    let output = std::process::Command::new(&listing.program)
        .args(&listing.args)
        .env("LC_ALL", "C")
        .output()
        .map_err(|source| Error::io(IoOp::Read, archive, source))?;
    if !output.status.success() {
        return Err(Error::Cluster(format!(
            "the provider source archive {} cannot be read: {}",
            archive.display(),
            String::from_utf8_lossy(&output.stderr).trim()
        )));
    }
    let names: Vec<String> = String::from_utf8_lossy(&output.stdout)
        .lines()
        .map(|line| line.trim_end_matches('\r').to_string())
        .filter(|line| !line.is_empty())
        .collect();
    if names.is_empty() {
        return Err(Error::Cluster(
            "the provider source archive is empty".to_string(),
        ));
    }
    for name in &names {
        check_archive_member(name)?;
    }
    let verbose = CommandSpec::new(
        "tar",
        [
            std::ffi::OsString::from("-tvzf"),
            archive.as_os_str().to_owned(),
        ],
    );
    let listing = std::process::Command::new(&verbose.program)
        .args(&verbose.args)
        .env("LC_ALL", "C")
        .output()
        .map_err(|source| Error::io(IoOp::Read, archive, source))?;
    if !listing.status.success() {
        return Err(Error::Cluster(format!(
            "the provider source archive {} cannot be listed: {}",
            archive.display(),
            String::from_utf8_lossy(&listing.stderr).trim()
        )));
    }
    for line in String::from_utf8_lossy(&listing.stdout).lines() {
        let first = line.chars().next().unwrap_or(' ');
        if !matches!(first, '-' | 'd') {
            return Err(Error::Cluster(format!(
                "the provider source archive contains a member that is not a file or directory: \
                 {line}"
            )));
        }
    }

    let extract = CommandSpec::new(
        "tar",
        [
            std::ffi::OsString::from("-xzf"),
            archive.as_os_str().to_owned(),
            std::ffi::OsString::from("-C"),
            destination.as_os_str().to_owned(),
            std::ffi::OsString::from("--no-same-owner"),
        ],
    );
    let output = std::process::Command::new(&extract.program)
        .args(&extract.args)
        .env("LC_ALL", "C")
        .output()
        .map_err(|source| Error::io(IoOp::Write, archive, source))?;
    if !output.status.success() {
        return Err(Error::Cluster(format!(
            "the provider source archive {} could not be extracted: {}",
            archive.display(),
            String::from_utf8_lossy(&output.stderr).trim()
        )));
    }
    let roots: Vec<PathBuf> = std::fs::read_dir(destination)
        .map_err(|source| Error::io(IoOp::Read, destination, source))?
        .filter_map(Result::ok)
        .map(|entry| entry.path())
        .filter(|path| path.is_dir())
        .collect();
    match roots.as_slice() {
        [root] => Ok(root.clone()),
        _ => Err(Error::Cluster(
            "the provider source archive must contain exactly one source root".to_string(),
        )),
    }
}

/// Refuse an archive member that would escape the extraction root.
///
/// # Errors
///
/// Returns [`Error::Cluster`] for an empty, absolute, or `..`-containing path.
pub fn check_archive_member(name: &str) -> Result<(), Error> {
    let path = Path::new(name);
    if name.is_empty() {
        return Err(Error::Cluster(
            "the provider source archive contains an empty member name".to_string(),
        ));
    }
    let unsafe_member = path.is_absolute()
        || path
            .components()
            .any(|component| matches!(component, std::path::Component::ParentDir))
        || path.components().any(|component| {
            matches!(
                component,
                std::path::Component::RootDir | std::path::Component::Prefix(_)
            )
        });
    if unsafe_member {
        return Err(Error::Cluster(format!(
            "the provider source archive contains an unsafe path: {name}"
        )));
    }
    Ok(())
}

/// The reference a locked OCI image is pulled by.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the lock does not name the image.
pub fn locked_reference(lock: &LockFile, id: &str) -> Result<String, Error> {
    lock.oci_images
        .iter()
        .find(|image| image.id == id)
        .map(|image| image.reference.clone())
        .ok_or_else(|| Error::Cluster(format!("the lock has no OCI image named {id}")))
}

/// Edit the pod template and its manager container in one call.
///
/// Applies `container_edit` to the manager container and `pod_edit` to the pod
/// template. Neither editor can see the other's value, which is what keeps a
/// single `&mut` borrow valid: the container is borrowed, released, and the
/// template borrowed again for the second editor.
fn edit_manager<A, B>(document: &mut Value, container_edit: A, pod_edit: B) -> Result<(), Error>
where
    A: FnOnce(&mut Value) -> Result<(), Error>,
    B: FnOnce(&mut Value) -> Result<(), Error>,
{
    let template = document
        .get_mut("spec")
        .and_then(|spec| spec.get_mut("template"))
        .and_then(|template| template.get_mut("spec"))
        .ok_or_else(|| {
            Error::Cluster("the locked provider manager deployment has no pod template".to_string())
        })?;
    let index = template
        .get_mut("containers")
        .and_then(Value::as_sequence_mut)
        .ok_or_else(|| {
            Error::Cluster("the locked provider manager deployment has no containers".to_string())
        })?
        .iter()
        .position(|container| {
            container.get("name").and_then(Value::as_str) == Some(MANAGER_CONTAINER)
        })
        .ok_or_else(|| {
            Error::Cluster(
                "the locked provider manager deployment has no manager container".to_string(),
            )
        })?;
    {
        let container = template
            .get_mut("containers")
            .and_then(Value::as_sequence_mut)
            .and_then(|containers| containers.get_mut(index))
            .ok_or_else(|| {
                Error::Cluster(
                    "the locked provider manager deployment has no manager container".to_string(),
                )
            })?;
        container_edit(container)?;
    }
    pod_edit(template)
}

/// Patch the provider manager Deployment in place.
///
/// Everything the replacement below does is what the Python bootstrap does; the
/// argument check is the one part that can fail, because a release that stopped
/// taking the agent TLS flags cannot talk to the HostAgent at all.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the deployment or its arguments changed
/// shape, and [`Error::Io`] when the file cannot be read or written.
pub fn patch_manager_deployment(
    source: &Path,
    image: &str,
    settings: &BootstrapSettings,
) -> Result<(), Error> {
    let deployment = source.join("config/manager/deployment.yaml");
    if !deployment.is_file() {
        return Err(Error::Cluster(format!(
            "the locked provider source lacks the manager deployment: {}",
            deployment.display()
        )));
    }
    let document = std::fs::read_to_string(&deployment)
        .map_err(|source| Error::io(IoOp::Read, &deployment, source))?;
    let mut documents: Vec<Value> = serde_yaml::Deserializer::from_str(&document)
        .map(|document| {
            Value::deserialize(document).map_err(|error| {
                Error::Cluster(format!(
                    "the provider manifest does not parse as YAML: {error}"
                ))
            })
        })
        .collect::<Result<Vec<_>, Error>>()?;
    let target = documents
        .iter_mut()
        .find(|document| document.get("kind").and_then(Value::as_str) == Some("Deployment"))
        .ok_or_else(|| {
            Error::Cluster("the locked provider source has no manager Deployment".to_string())
        })?;
    edit_manager(
        target,
        |container| patch_container(container, image, settings),
        patch_pod(settings),
    )?;
    write_documents(&deployment, &documents)
}

/// The manager container's patches, applied to the container and its pod.
fn patch_container(
    container: &mut Value,
    image: &str,
    settings: &BootstrapSettings,
) -> Result<(), Error> {
    set(container, "image", Value::String(image.to_string()));
    let arguments = container
        .get("args")
        .and_then(Value::as_sequence)
        .ok_or_else(|| {
            Error::Cluster(
                "the locked provider manager deployment has no argument list".to_string(),
            )
        })?;
    let replacements = [
        (
            "--agent-address=",
            format!("--agent-address={}:{AGENT_PORT}", settings.agent_address),
        ),
        (
            "--agent-server-name=",
            format!("--agent-server-name={}", settings.server_name),
        ),
        ("--agent-ca=", "--agent-ca=/tls/agent-ca/ca.crt".to_string()),
        (
            "--agent-client-cert-dir=",
            "--agent-client-cert-dir=/tls/agent-client".to_string(),
        ),
    ];
    let original: Vec<String> = arguments
        .iter()
        .filter_map(|argument| argument.as_str().map(str::to_string))
        .collect();
    let rewritten: Vec<Value> = original
        .iter()
        .map(|argument| {
            let value = replacements
                .iter()
                .find(|(prefix, _)| argument.starts_with(prefix))
                .map_or_else(|| argument.clone(), |(_, value)| value.clone());
            Value::String(value)
        })
        .collect();
    let found = replacements
        .iter()
        .filter(|(prefix, _)| original.iter().any(|argument| argument.starts_with(prefix)))
        .count();
    if found != replacements.len() {
        let missing: Vec<&str> = replacements
            .iter()
            .filter(|(prefix, _)| !original.iter().any(|argument| argument.starts_with(prefix)))
            .map(|(prefix, _)| *prefix)
            .collect();
        return Err(Error::Cluster(format!(
            "the locked provider manager is missing agent TLS flags: {}",
            missing.join(", ")
        )));
    }
    set(container, "args", Value::Sequence(rewritten));
    set(
        container,
        "securityContext",
        json_yaml(json!({
            "runAsNonRoot": true,
            "allowPrivilegeEscalation": false,
            "readOnlyRootFilesystem": true,
            "capabilities": {"drop": ["ALL"]},
            "seccompProfile": {"type": "RuntimeDefault"},
        })),
    );
    let mounts = sequence_entry(container, "volumeMounts");
    let mount_entries = mounts.as_sequence_mut().ok_or_else(|| {
        Error::Cluster(
            "the locked provider manager deployment has no volume mount list".to_string(),
        )
    })?;
    mount_entries.retain(|mount| {
        mount.get("name").and_then(Value::as_str) != Some("manager-ssh-public-key")
    });
    mount_entries.push(json_yaml(json!({
        "name": "manager-ssh-public-key",
        "mountPath": SSH_KEY_MOUNT,
        "readOnly": true,
    })));

    let environment = sequence_entry(container, "env");
    let env_entries = environment.as_sequence_mut().ok_or_else(|| {
        Error::Cluster("the locked provider manager deployment has no env list".to_string())
    })?;
    env_entries.retain(|entry| entry.get("name").and_then(Value::as_str) != Some(SSH_KEY_VARIABLE));
    env_entries.push(json_yaml(json!({
        "name": SSH_KEY_VARIABLE,
        "value": format!("{SSH_KEY_MOUNT}/{SSH_KEY_FILE}"),
    })));
    Ok(())
}

/// The pod-template patches: the hardened pod context, the agent host alias,
/// and the secret-backed volumes.
fn patch_pod(settings: &BootstrapSettings) -> impl FnOnce(&mut Value) -> Result<(), Error> {
    let address = settings.agent_address.clone();
    let server_name = settings.server_name.clone();
    move |pod| {
        set(
            pod,
            "securityContext",
            json_yaml(json!({"seccompProfile": {"type": "RuntimeDefault"}})),
        );
        set(
            pod,
            "hostAliases",
            json_yaml(json!([{"ip": address, "hostnames": [server_name]}])),
        );
        let volumes = pod_volumes(pod);
        for volume in volumes.iter_mut() {
            match volume.get("name").and_then(Value::as_str) {
                Some("agent-client-certs") => set(
                    volume,
                    "secret",
                    json_yaml(json!({"secretName": AGENT_CLIENT_SECRET})),
                ),
                Some("agent-ca") => set(
                    volume,
                    "secret",
                    json_yaml(json!({
                        "secretName": AGENT_CA_SECRET,
                        "items": [{"key": "ca.crt", "path": "ca.crt"}],
                    })),
                ),
                _ => {}
            }
        }
        volumes.retain(|volume| {
            volume.get("name").and_then(Value::as_str) != Some("manager-ssh-public-key")
        });
        volumes.push(json_yaml(json!({
            "name": "manager-ssh-public-key",
            "secret": {"secretName": SSH_KEY_SECRET},
        })));
        Ok(())
    }
}

/// Add cert-manager CA injection to the provider webhook manifests.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the manifest is missing or is not a list of
/// documents, and [`Error::Io`] when it cannot be read or written.
pub fn patch_webhook_manifests(source: &Path) -> Result<(), Error> {
    let manifest = source.join("config/webhook/manifests.yaml");
    if !manifest.is_file() {
        return Err(Error::Cluster(format!(
            "the locked provider source lacks the webhook manifest: {}",
            manifest.display()
        )));
    }
    let document = std::fs::read_to_string(&manifest)
        .map_err(|source| Error::io(IoOp::Read, &manifest, source))?;
    let mut documents: Vec<Value> = serde_yaml::Deserializer::from_str(&document)
        .map(|document| {
            Value::deserialize(document).map_err(|error| {
                Error::Cluster(format!(
                    "the provider manifest does not parse as YAML: {error}"
                ))
            })
        })
        .collect::<Result<Vec<_>, Error>>()?;
    for document in documents.iter_mut() {
        let kind = document.get("kind").and_then(Value::as_str);
        if !matches!(
            kind,
            Some("MutatingWebhookConfiguration" | "ValidatingWebhookConfiguration")
        ) {
            continue;
        }
        let metadata = mapping_entry(document, "metadata");
        let annotations = mapping_entry(metadata, "annotations");
        set(
            annotations,
            CA_INJECTION_ANNOTATION,
            Value::String(CA_INJECTION_VALUE.to_string()),
        );
        if let Some(webhooks) = document
            .get_mut("webhooks")
            .and_then(Value::as_sequence_mut)
        {
            for webhook in webhooks.iter_mut() {
                let service = webhook
                    .get_mut("clientConfig")
                    .and_then(|config| config.get_mut("service"));
                let Some(service) = service else { continue };
                if service.get("name").and_then(Value::as_str) == Some(WEBHOOK_SERVICE) {
                    set(
                        service,
                        "namespace",
                        Value::String(PROVIDER_NAMESPACE.to_string()),
                    );
                }
            }
        }
    }
    write_documents(&manifest, &documents)
}

/// The pod's `volumes` sequence, created when the template omits it.
fn pod_volumes(pod: &mut Value) -> &mut Vec<Value> {
    if !pod.get("volumes").is_some_and(Value::is_sequence) {
        if let Some(map) = pod.as_mapping_mut() {
            map.insert(
                Value::String("volumes".to_string()),
                Value::Sequence(Vec::new()),
            );
        }
    }
    pod.get_mut("volumes")
        .and_then(Value::as_sequence_mut)
        .expect("a sequence was just inserted")
}

/// A mapping entry, created as an empty mapping when absent or not a mapping.
fn mapping_entry<'a>(parent: &'a mut Value, key: &str) -> &'a mut Value {
    if !parent.is_mapping() {
        *parent = Value::Mapping(Default::default());
    }
    let key = Value::String(key.to_string());
    let create = parent
        .as_mapping()
        .map_or(true, |map| !map.get(&key).is_some_and(Value::is_mapping));
    if create {
        if let Some(map) = parent.as_mapping_mut() {
            map.insert(key.clone(), Value::Mapping(Default::default()));
        }
    }
    parent
        .as_mapping_mut()
        .and_then(|map| map.get_mut(&key))
        .expect("a mapping was just inserted")
}

/// A sequence entry, created as an empty sequence when absent or not a list.
fn sequence_entry<'a>(parent: &'a mut Value, key: &str) -> &'a mut Value {
    if !parent.is_mapping() {
        *parent = Value::Mapping(Default::default());
    }
    let key = Value::String(key.to_string());
    let create = parent
        .as_mapping()
        .map_or(true, |map| !map.get(&key).is_some_and(Value::is_sequence));
    if create {
        if let Some(map) = parent.as_mapping_mut() {
            map.insert(key.clone(), Value::Sequence(Vec::new()));
        }
    }
    parent
        .as_mapping_mut()
        .and_then(|map| map.get_mut(&key))
        .expect("a sequence was just inserted")
}

/// Set one key of a YAML mapping.
fn set(parent: &mut Value, key: &str, value: Value) {
    if let Some(map) = parent.as_mapping_mut() {
        map.insert(Value::String(key.to_string()), value);
    }
}

/// Convert a JSON value into a YAML value.
fn json_yaml(value: serde_json::Value) -> Value {
    serde_yaml::to_value(value).unwrap_or(Value::Null)
}

/// Serialize documents back to YAML, separated by `---`.
///
/// `serde_yaml::to_string` already opens every document with `---` when the file
/// may hold more than one; an explicit separator is added only when a render
/// does not carry one, so the result always re-parses document by document.
fn write_documents(path: &Path, documents: &[Value]) -> Result<(), Error> {
    let mut rendered = String::new();
    for document in documents {
        let text = serde_yaml::to_string(document).map_err(|error| {
            Error::Cluster(format!("failed to render {}: {error}", path.display()))
        })?;
        if !text.starts_with("---") {
            rendered.push_str("---\n");
        }
        rendered.push_str(&text);
        if !text.ends_with('\n') {
            rendered.push('\n');
        }
    }
    crate::snapshot::write_synced(path, rendered.as_bytes())
}

#[cfg(test)]
#[path = "tests/bootstrap.rs"]
mod tests;
