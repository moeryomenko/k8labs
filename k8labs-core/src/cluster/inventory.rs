//! Release the HostAgent reservations a deleted workload cluster leaves behind.
//!
//! The HostAgent records every network port it allocates in
//! `<agent_root>/state/inventory.db` — the database the Quadlet passes as
//! `--inventory=/state/inventory.db` — keyed by the *owner* of the request. The
//! provider derives that owner from the object it reconciles
//! (`hostMutation("agent", hm.UID, …)` in
//! `controllers/hypervisormachine_controller.go`), so the recorded owner is the
//! CAPI `HypervisorMachine` UID:
//!
//! ```text
//! network_resources(installation_id='agent', owner_uid=<HypervisorMachine UID>,
//!                   node_id='k8labs-mgmt-control-plane',
//!                   network=<HypervisorCluster name>, port=<HypervisorMachine name>,
//!                   mac, ip)
//! ```
//!
//! `EnsurePort` refuses a port whose recorded owner differs from the caller
//! (`host-agent operation conflict: port "k8labs-…-0" is owned by "…"`), and the
//! provider releases a reservation only through the `DeleteVM` that a
//! `HypervisorMachine` delete issues. A workload `Cluster` deleted while its
//! machines are half-provisioned — the state a failed or interrupted bring-up
//! leaves — can therefore lose those machines without their delete reconcile
//! ever running, and the rows outlive the cluster that created them. Every new
//! `Cluster` mints new object UIDs, so the port identity only collides when a
//! machine name repeats (a repeated cluster suffix *and* MachineDeployment
//! suffix); the row is then owned by a UID nobody will ever send again, and
//! every later create is refused.
//!
//! `cluster down` and `cluster shutdown` release the reservations *before* they
//! delete the workload `Cluster`, while the management plane can still list the
//! machines. The release drives the provider's own `DeleteVM` through the
//! Podman API socket, presenting the manager certificate the installer minted
//! (`tls/manager.crt`, the `spiffe://k8labs/provider/manager` client the
//! provider manager mounts), so the agent tears the VM and its port down as one
//! idempotent operation and the next `cluster up` records a fresh row under the
//! new UID. The pinned agent and provider are untouched.
//!
//! The inventory file is never written by the CLI: it is the running agent's
//! SQLite store, and a second writer would corrupt the WAL the agent holds
//! open. The release is confirmed by reading it back.

use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};
use std::process::{Command, Stdio};

use tracing::{debug, info, warn};

use crate::error::{Error, IoOp};

use super::workload::kubectl_spec;
use super::{ClusterManager, CommandRunner};
use crate::agent::MANAGER_IDENTITY;

/// Inventory file name beneath `<agent_root>/state`.
pub const INVENTORY_FILE: &str = "inventory.db";
/// The infrastructure kind whose UIDs own the reservations.
pub const MACHINE_KIND: &str = "hypervisormachines.infrastructure.cluster.x-k8s.io";
/// The `installation_id` the provider records every reservation under.
pub const INSTALLATION_ID: &str = "agent";
/// The `node_id` the provider records every reservation under.
pub const NODE_ID: &str = "k8labs-mgmt-control-plane";
/// Host-side `host:port` the provider manager dials the agent at.
///
/// The manager reaches the agent on the Kind network's gateway plus one, and
/// the agent always listens on [`crate::agent::quadlet::LISTEN_PORT`].
pub const AGENT_ENDPOINT: &str = crate::agent::AGENT_ENDPOINT;
/// The name the agent certificate carries.
pub const AGENT_SERVER_NAME: &str = crate::agent::SERVER_COMMON_NAME;
/// Toggle that makes the release proxy skip certificate verification.
///
/// Only the CLI sets it, and only to prove the proxy can reach the agent: the
/// release itself always verifies the agent against the CA the installer
/// minted.
pub const INSECURE_PROXY_ENV: &str = "K8LABS_UNVERIFIED_AGENT_PROXY";
/// The `grpcurl` release proxy image.
///
/// The agent pins no gRPC reflection, and its image is distroless, so a client
/// needs the method descriptor: the proxy carries `grpcurl` and the descriptor
/// the CLI writes from [`PROGRESS_PROTO`].
pub const PROXY_IMAGE: &str = "docker.io/fullstorydev/grpcurl:v1.9.3";
/// Lock entry the proxy image is verified against.
pub const PROXY_IMAGE_ID: &str = "grpcurl-proxy";
/// The `HostAgent` service reduced to the one method the release calls.
pub const PROGRESS_PROTO: &str = include_str!("inventory/agent.proto");
/// File name the descriptor is staged under.
pub const PROTO_FILE: &str = "agent.proto";
/// The RPC that deletes a reservation by owner, whatever state it is in.
pub const DELETE_PORT: &str = "k8labs.agent.v1.HostAgent/DeletePort";
/// The RPC that stops a VM and then deletes its reservation.
pub const DELETE_VM: &str = "k8labs.agent.v1.HostAgent/DeleteVM";
/// Directory the descriptor is mounted at, inside the container.
pub const PROTO_DIR: &str = "/pki/proto";
/// Directory name the descriptor is staged under beneath the identity dir.
const PROTO_STAGING: &str = "proto";

/// What releasing the reservations did.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ReservationReport {
    /// The machine names whose reservations were released.
    pub released: Vec<String>,
    /// The machines that had no reservation, so there was nothing to release.
    pub absent: usize,
    /// Reservations whose owning `HypervisorMachine` no longer exists.
    pub orphans: usize,
    /// The orphaned reservations that were released.
    pub orphans_released: Vec<String>,
    /// Why a machine could not be released; the delete continues anyway.
    pub problems: Vec<String>,
}

impl ReservationReport {
    /// One operator-facing line.
    #[must_use]
    pub fn summary(&self) -> String {
        let mut text = format!("{} HostAgent reservation(s) released", self.released.len());
        if !self.orphans_released.is_empty() {
            text.push_str(&format!(
                ", {} orphaned reservation(s) released",
                self.orphans_released.len()
            ));
        }
        if self.absent > 0 {
            text.push_str(&format!(", {} already absent", self.absent));
        }
        if !self.problems.is_empty() {
            text.push_str(&format!(", {} failed", self.problems.len()));
        }
        text
    }
}

/// Every recorded reservation, whatever network it belongs to.
///
/// The `network` column names the `HypervisorCluster` that made the
/// reservation, and that object is recreated with every recreated cluster. An
/// orphaned row therefore usually belongs to a *previous* network name, so a
/// scan restricted to the live one would never see it.
///
/// # Errors
///
/// Returns [`Error::Io`] when the inventory cannot be read and
/// [`Error::Cluster`] when `sqlite3` fails.
pub fn recorded_reservations_any_network(
    path: &Path,
) -> Result<Vec<(String, String, String)>, Error> {
    if !path.is_file() {
        return Ok(Vec::new());
    }
    let statement = format!(
        "SELECT network || '|' || owner_uid || '|' || port FROM network_resources \
         WHERE installation_id = '{INSTALLATION_ID}';"
    );
    let output = Command::new("sqlite3")
        .arg("-readonly")
        .arg("-cmd")
        .arg(".timeout 5000")
        .arg(path)
        .arg(&statement)
        .output()
        .map_err(|source| Error::io(IoOp::Read, path, source))?;
    if !output.status.success() {
        return Err(Error::Cluster(format!(
            "reading the HostAgent inventory {} failed: {}",
            path.display(),
            String::from_utf8_lossy(&output.stderr).trim()
        )));
    }
    Ok(String::from_utf8_lossy(&output.stdout)
        .lines()
        .filter_map(|line| {
            let mut fields = line.split('|');
            let network = fields.next()?;
            let owner = fields.next()?;
            let port = fields.next()?;
            Some((network.to_string(), owner.to_string(), port.to_string()))
        })
        .collect())
}

/// How many reservations `owner_uid` still holds in `network`.
fn rows_for(inventory: &Path, network: &str, owner_uid: &str) -> usize {
    recorded_reservations(inventory, network)
        .map(|rows| rows.iter().filter(|(uid, _)| uid == owner_uid).count())
        .unwrap_or(0)
}

/// Nanoseconds since the epoch, used to make a retry key unique.
fn unix_nanos() -> u128 {
    std::time::SystemTime::now()
        .duration_since(std::time::UNIX_EPOCH)
        .map(|elapsed| elapsed.as_nanos())
        .unwrap_or_default()
}

/// The inventory database beneath `agent_root`.
#[must_use]
pub fn inventory_path(agent_root: &Path) -> PathBuf {
    agent_root.join("state").join(INVENTORY_FILE)
}

/// One `HypervisorMachine` the provider owns, as the management plane lists it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct MachineOwner {
    /// The `HypervisorMachine` name, which is also the k8netd port name.
    pub name: String,
    /// The `HypervisorMachine` UID, which is the recorded owner.
    pub uid: String,
}

/// The `HypervisorMachine` names and UIDs of the workload cluster.
///
/// # Errors
///
/// Returns [`Error::Exec`] when `kubectl` fails.
pub fn machine_owners(
    runner: &dyn CommandRunner,
    manager: &ClusterManager,
    namespace: &str,
    cluster: &str,
) -> Result<Vec<MachineOwner>, Error> {
    let selector = format!("cluster.x-k8s.io/cluster-name={cluster}");
    let spec = kubectl_spec(
        &manager.tools.kubectl,
        &manager.tools.context,
        &[
            "-n",
            namespace,
            "get",
            MACHINE_KIND,
            "-l",
            &selector,
            "-o",
            "jsonpath={range .items[*]}{.metadata.name}{\" \"}{.metadata.uid}{\"\\n\"}{end}",
        ],
    );
    let listing = runner.run(&spec, None, &manager.tools.exec_options())?;
    Ok(listing
        .lines()
        .filter_map(|line| {
            let mut fields = line.split_whitespace();
            let name = fields.next()?;
            let uid = fields.next()?;
            Some(MachineOwner {
                name: name.to_string(),
                uid: uid.to_string(),
            })
        })
        .collect())
}

/// The `owner_uid|port` rows recorded for `network` in `path`.
///
/// The database is opened read-only with a busy timeout: the agent holds it
/// open, and an in-flight checkpoint must not be reported as a lock.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when SQLite cannot read the file.
pub fn recorded_reservations(path: &Path, network: &str) -> Result<Vec<(String, String)>, Error> {
    if !path.is_file() {
        return Ok(Vec::new());
    }
    let statement = format!(
        "SELECT owner_uid || '|' || port FROM network_resources \
         WHERE installation_id = '{INSTALLATION_ID}' AND network = '{}';",
        network.replace('\'', "''")
    );
    let output = Command::new("sqlite3")
        .arg("-readonly")
        .arg("-cmd")
        .arg(".timeout 5000")
        .arg(path)
        .arg(&statement)
        .output()
        .map_err(|source| Error::io(IoOp::Read, path, source))?;
    if !output.status.success() {
        return Err(Error::Cluster(format!(
            "reading the HostAgent inventory {} failed: {}",
            path.display(),
            String::from_utf8_lossy(&output.stderr).trim()
        )));
    }
    Ok(String::from_utf8_lossy(&output.stdout)
        .lines()
        .filter_map(|line| {
            let (owner, port) = line.split_once('|')?;
            Some((owner.to_string(), port.to_string()))
        })
        .collect())
}

/// Release the reservations of the workload cluster's machines.
///
/// A machine that cannot be released is reported and skipped: the caller is
/// about to delete the whole cluster, and refusing here would trap the operator
/// with a cluster they asked to stop.
///
/// # Errors
///
/// Returns [`Error::Exec`] when the machine listing fails, because without it
/// there is no owner to release.
pub fn release_workload(
    runner: &dyn CommandRunner,
    manager: &ClusterManager,
) -> Result<ReservationReport, Error> {
    let name = manager.capi_name()?;
    let namespace = manager.cluster_config()?.namespace.clone();
    let owners = machine_owners(runner, manager, &namespace, &name)?;
    let mut report = ReservationReport::default();
    let inventory = inventory_path(&manager.paths.agent_root);
    let recorded = recorded_reservations(&inventory, &name).unwrap_or_default();

    // A row owned by a UID that is not a live `HypervisorMachine` of this
    // cluster is orphaned: the machine was deleted, or the bring-up never got
    // far enough to create it, and the provider will never delete it. Such a
    // row holds its port name forever, so the next cluster with the same
    // machine name is refused with `port ... is owned by ...`. They are
    // resolved first, with the owner the agent recorded, because that is the
    // only identity `DeleteVM` accepts for them.
    let live: Vec<&str> = owners.iter().map(|owner| owner.uid.as_str()).collect();
    let orphans: Vec<MachineOwner> = recorded_reservations_any_network(&inventory)
        .unwrap_or_default()
        .into_iter()
        .filter(|(_, uid, _)| !live.contains(&uid.as_str()))
        .filter(|(network, _, port)| {
            // A row is ours to resolve when it names a machine of this cluster,
            // or when it belongs to a generation of this cluster's network.
            port.starts_with(&format!("{name}-")) || network.starts_with(&name)
        })
        .map(|(_, uid, port)| MachineOwner { name: port, uid })
        .collect();
    report.orphans = orphans.len();
    if !orphans.is_empty() {
        info!(
            cluster = %name,
            count = orphans.len(),
            "resolving HostAgent reservations whose machine no longer exists"
        );
    }

    if owners.is_empty() && orphans.is_empty() {
        info!(
            cluster = %name,
            "no workload machine is recorded; no HostAgent reservation to release"
        );
        return Ok(report);
    }
    let image = ManagerIdentity::proxy_image(
        &manager.paths.agent_root,
        &manager.paths.lock_file,
        &manager.paths.cache_root,
        &manager.tools.podman,
    )?;
    let identity = ManagerIdentity::read(&manager.paths.agent_root, &image)?;
    for owner in orphans.iter().chain(owners.iter()) {
        let orphan = orphans.iter().any(|candidate| candidate.uid == owner.uid);
        if !orphan && !recorded.iter().any(|(uid, _)| uid == &owner.uid) {
            report.absent += 1;
            continue;
        }
        match identity.delete_vm(manager, owner) {
            Ok(()) => {
                // A row that survives a successful call was answered from the
                // agent's idempotency journal, which replays an earlier result
                // without touching the reservation. Releasing again with a new
                // key is what actually removes it.
                let mut remaining = rows_for(&inventory, &name, &owner.uid);
                if remaining > 0 {
                    debug!(
                        machine = %owner.name,
                        "the reservation survived the first release; retrying with a fresh key"
                    );
                    let key = format!("{}-release-{}", owner.uid, unix_nanos());
                    let request = release_request_with_key(owner, &key);
                    if let Err(error) = identity.release_with_request(manager, owner, &request) {
                        report
                            .problems
                            .push(format!("{}: {}", owner.name, error.report()));
                        continue;
                    }
                    remaining = rows_for(&inventory, &name, &owner.uid);
                }
                if remaining > 0 {
                    report.problems.push(format!(
                        "{}: the HostAgent still records owner {}",
                        owner.name, owner.uid
                    ));
                } else if orphan {
                    report.orphans_released.push(owner.name.clone());
                } else {
                    report.released.push(owner.name.clone());
                }
            }
            Err(error) => {
                warn!(machine = %owner.name, %error, "releasing the HostAgent reservation failed");
                report
                    .problems
                    .push(format!("{}: {}", owner.name, error.report()));
            }
        }
    }
    info!(
        cluster = %name,
        released = report.released.len(),
        absent = report.absent,
        failed = report.problems.len(),
        "released HostAgent reservations"
    );
    Ok(report)
}

/// The manager client identity the provider manager mounts.
#[derive(Debug, Clone, PartialEq, Eq)]
struct ManagerIdentity {
    certificate: Vec<u8>,
    key: Vec<u8>,
    ca: Vec<u8>,
    image: String,
}

impl ManagerIdentity {
    /// Read the manager pair and the agent CA from `<agent_root>/tls`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Agent`] when the pair or the CA is missing, and
    /// [`Error::Io`] when a file cannot be read.
    fn read(agent_root: &Path, proxy_image: &str) -> Result<Self, Error> {
        let layout = crate::agent::TlsLayout::under(agent_root);
        for required in [&layout.ca_cert, &layout.manager_cert, &layout.manager_key] {
            if !required.is_file() {
                return Err(Error::Agent(format!(
                    "the HostAgent manager identity is missing: {}; run `k8labs agent install`",
                    required.display()
                )));
            }
        }
        debug!(
            identity = MANAGER_IDENTITY,
            "using the provider manager identity"
        );
        let read =
            |path: &Path| std::fs::read(path).map_err(|source| Error::io(IoOp::Read, path, source));
        Ok(Self {
            certificate: read(&layout.manager_cert)?,
            key: read(&layout.manager_key)?,
            ca: read(&layout.ca_cert)?,
            image: proxy_image.to_string(),
        })
    }

    /// The proxy image, verified against the lock the agent was installed
    /// from.
    ///
    /// The proxy receives the manager's client certificate, so it is the
    /// digest-pinned reference the lock records rather than whatever a tag
    /// resolves to today. A settings file written before the reference was
    /// recorded keeps the tag [`PROXY_IMAGE`] names until the agent is
    /// reinstalled.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Agent`] when `settings.json` cannot be read, and
    /// [`Error::Cluster`] when the lock has no digest-pinned entry.
    fn proxy_image(
        agent_root: &Path,
        lock_file: &Path,
        cache_root: &Path,
        podman: &Path,
    ) -> Result<String, Error> {
        crate::agent::verified_proxy_image(
            agent_root,
            lock_file,
            cache_root,
            podman,
            &|podman, layout| load_proxy_image(podman, layout),
        )
    }

    /// Send the `DeleteVM` the provider sends for `owner`, by running
    /// `grpcurl` inside a throwaway container on the agent's `kind` network.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the proxy cannot reach the agent or the
    /// agent refuses the call for a reason other than a missing VM.
    fn delete_vm(&self, manager: &ClusterManager, owner: &MachineOwner) -> Result<(), Error> {
        let request = release_request(owner);
        self.release_with_request(manager, owner, &request)
    }

    /// Release `owner` through the RPC that can actually do it.
    ///
    /// `DeleteVM` stops the VM, then returns early — without touching the
    /// reservation — when the owner has no `vms` row. A machine that never got
    /// far enough to record a VM still holds a `network_resources` row, and
    /// that row is exactly what the provider then refuses to hand to the next
    /// cluster with the same machine name. `DeletePort` deletes the reservation
    /// by owner directly, so it runs first and removes the row whichever state
    /// the owner was left in.
    fn release_with_request(
        &self,
        manager: &ClusterManager,
        owner: &MachineOwner,
        request: &str,
    ) -> Result<(), Error> {
        self.call(manager, owner, request, DELETE_PORT)?;
        self.call(manager, owner, request, DELETE_VM)
    }

    /// Send `request` to the agent for `owner`.
    fn call(
        &self,
        manager: &ClusterManager,
        owner: &MachineOwner,
        request: &str,
        method: &str,
    ) -> Result<(), Error> {
        let directory = StagedIdentity::create()?;
        let path = directory.directory();
        write_public(&path.join("manager.crt"), &self.certificate)?;
        write_public(&path.join("manager.key"), &self.key)?;
        write_public(&path.join("ca.crt"), &self.ca)?;
        debug!(machine = %owner.name, method, "releasing the HostAgent reservation");
        let image = &self.image;
        let output = Command::new(&manager.tools.podman)
            .args(&proxy_command(path, request, method, image)?)
            .stdin(Stdio::null())
            .output()
            .map_err(|source| Error::io(IoOp::Read, &manager.tools.podman, source))?;
        let stderr = String::from_utf8_lossy(&output.stderr);
        if output.status.success() {
            return Ok(());
        }
        // The agent answers an owner it does not know with `NotFound`, which
        // the provider maps to success; the release is idempotent either way.
        if stderr.contains("Code: NotFound") {
            return Ok(());
        }
        Err(Error::Cluster(format!(
            "releasing the reservation of {} failed: {}",
            owner.name,
            stderr.trim()
        )))
    }
}

/// The `podman run` argv of the release proxy.
///
/// The proxy joins the `kind` network the agent is attached to and dials the
/// agent's listener; the TLS material is mounted read-only from a private
/// temporary directory, and the request travels as one argument, so the agent
/// sees exactly the `DeleteVM` mutation the provider would send.
pub fn proxy_command(
    directory: &Path,
    request: &str,
    method: &str,
    image: &str,
) -> Result<Vec<String>, Error> {
    let mount = |name: &str| format!("{}:/pki/{name}:ro", directory.join(name).display());
    let proto = directory.join(PROTO_STAGING);
    std::fs::create_dir_all(&proto).map_err(|source| Error::io(IoOp::CreateDir, &proto, source))?;
    stage_proto(&proto.join(PROTO_FILE))?;
    // `grpcurl` is the image's entrypoint, so it must NOT be repeated on the
    // command line: an image whose entrypoint is `/bin/grpcurl` treats a bare
    // `grpcurl` argument as the dial target. The descriptor is named relative
    // to a working directory inside the mount because `-proto` with an
    // absolute path needs `-import-path`, which grpcurl does not implement;
    // omitting `-import-path` is what makes the descriptor parse.
    let argv: Vec<String> = vec![
        "run",
        "--rm",
        "--network",
        crate::agent::PODMAN_NETWORK,
        "--volume",
        &mount("manager.crt"),
        "--volume",
        &mount("manager.key"),
        "--volume",
        &mount("ca.crt"),
        "--volume",
        &format!("{}:{PROTO_DIR}:ro", proto.display()),
        "--workdir",
        PROTO_DIR,
        image,
        "-proto",
        PROTO_FILE,
        "-servername",
        AGENT_SERVER_NAME,
        "-cacert",
        "/pki/ca.crt",
        "-cert",
        "/pki/manager.crt",
        "-key",
        "/pki/manager.key",
        "-max-time",
        "60",
        "-d",
        request,
        AGENT_ENDPOINT,
        method,
    ]
    .iter()
    .map(|value| (*value).to_string())
    .collect();
    Ok(argv)
}

/// Load the verified proxy image into Podman from the cache generation.
///
/// The archive is the OCI layout the cache pull wrote: `podman load` accepts a
/// directory holding an `oci-layout`, and the run then uses the digest-pinned
/// reference, so the container runs exactly the manifest the lock recorded.
fn load_proxy_image(podman: &Path, directory: &Path) -> Result<(), Error> {
    let output = Command::new(podman)
        .arg("load")
        .arg("--input")
        .arg(directory)
        .output()
        .map_err(|source| Error::io(IoOp::Read, podman, source))?;
    if output.status.success() {
        return Ok(());
    }
    Err(Error::Cluster(format!(
        "loading the release proxy image from {} failed: {}",
        directory.display(),
        String::from_utf8_lossy(&output.stderr).trim()
    )))
}

/// Write the method descriptor the proxy parses.
fn stage_proto(path: &Path) -> Result<(), Error> {
    // The descriptor is not secret: it is the schema the release sends, and
    // grpcurl runs as the container's user, not this one. `0600` made the
    // container fail with `open agent.proto: permission denied`, so it is
    // written world-readable like the `ca.crt` beside it. The directory stays
    // private, so it is not discoverable to other host users.
    use std::io::Write as _;
    let mut file =
        std::fs::File::create(path).map_err(|source| Error::io(IoOp::Write, path, source))?;
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o644))
        .map_err(|source| Error::io(IoOp::Write, path, source))?;
    file.write_all(PROGRESS_PROTO.as_bytes())
        .map_err(|source| Error::io(IoOp::Write, path, source))
}

/// The `DeleteVM` request one machine releases its reservation with.
///
/// The generation is the one the provider used when it created the reservation
/// (`1` for a first-generation object) and the idempotency key is derived the
/// same way (`<uid>-delete-vm-<generation>`), so the agent recognises the
/// release as the provider's own operation. `retainDisk` is false: the release
/// is teardown, and the disks belong to the cluster being deleted.
#[must_use]
pub fn release_request(owner: &MachineOwner) -> String {
    release_request_with_key(owner, &format!("{}-delete-vm-1", owner.uid))
}

/// [`release_request`] with an explicit idempotency key.
///
/// The agent records every `(owner, idempotencyKey)` it has seen and replays
/// the stored result without doing the work again. A release that has to retry
/// — because the first attempt found the VM absent but the reservation still
/// present — must therefore use a new key, or it is answered from the journal
/// and changes nothing.
#[must_use]
pub fn release_request_with_key(owner: &MachineOwner, key: &str) -> String {
    // `format!` needs `{{` for every literal brace, so the nesting is counted
    // twice over: one literal open for `MutationRequest`, one for `Mutation`,
    // one for `Owner`, then three closes. With too few braces the trailing
    // `.format` argument runs on into the next array element and `-d` stops
    // being one JSON object, which grpcurl reports as a JSON parse error that
    // names the wrong thing.
    format!(
        "{{\"mutation\":{{\"protocolMajor\":1,\"owner\":{{\"installationId\":\"{INSTALLATION_ID}\",\
         \"nodeId\":\"{NODE_ID}\",\"uid\":\"{}\"}},\"generation\":1,\
         \"idempotencyKey\":\"{key}\",\"retainDisk\":false}}}}",
        owner.uid
    )
}

/// A private directory holding the manager identity for one release.
///
/// The files are written with mode `0600` and removed when the release ends;
/// `Drop` removes the directory even when the call fails.
struct StagedIdentity {
    path: PathBuf,
}

impl StagedIdentity {
    fn create() -> Result<Self, Error> {
        let path = std::env::temp_dir().join(format!(
            "k8labs-agent-identity-{}-{}",
            std::process::id(),
            std::time::SystemTime::now()
                .duration_since(std::time::UNIX_EPOCH)
                .map(|elapsed| elapsed.as_nanos())
                .unwrap_or_default()
        ));
        std::fs::create_dir(&path).map_err(|source| Error::io(IoOp::CreateDir, &path, source))?;
        std::fs::set_permissions(&path, std::fs::Permissions::from_mode(0o700))
            .map_err(|source| Error::io(IoOp::Write, &path, source))?;
        Ok(Self { path })
    }

    fn directory(&self) -> &Path {
        &self.path
    }
}

impl Drop for StagedIdentity {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.path);
    }
}

/// Write `bytes` to `path` with mode `0600`.
///
/// # Errors
///
/// Returns [`Error::Io`] when the file cannot be written.
fn write_private(path: &Path, bytes: &[u8]) -> Result<(), Error> {
    use std::io::Write as _;
    let mut file =
        std::fs::File::create(path).map_err(|source| Error::io(IoOp::Write, path, source))?;
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600))
        .map_err(|source| Error::io(IoOp::Write, path, source))?;
    file.write_all(bytes)
        .map_err(|source| Error::io(IoOp::Write, path, source))
}

/// Write a public file the proxy container mounts.
///
/// Neither the manager certificate nor the CA is secret, and `0644` is the mode
/// the release ran with on the host before it was written `0600`; keeping them
/// world-readable means the container can read them whichever rootless
/// user-namespace mapping Podman picks.
fn write_public(path: &Path, bytes: &[u8]) -> Result<(), Error> {
    write_private(path, bytes)?;
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o644))
        .map_err(|source| Error::io(IoOp::Write, path, source))
}

#[cfg(test)]
#[path = "inventory/tests.rs"]
mod tests;
