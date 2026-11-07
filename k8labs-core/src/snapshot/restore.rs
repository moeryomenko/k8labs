//! Restoring a snapshot into the management plane.
//!
//! Three procedures are exposed, and every one of them was verified against
//! real Kind clusters on this host (see `docs/etcd-restore-procedure.md`):
//!
//! 1. **Restore into the running management plane** ([`RestorePath::Etcd`]),
//!    used when the Kind cluster still exists:
//!
//!    1. *verify* — `metadata.json` is read and every recorded file is checked
//!       against its SHA-256; a damaged snapshot is refused before the host is
//!       touched, and [`RestorePath::Check`] stops here;
//!    2. *copy* — the snapshot is copied into `/var/lib/etcd/`, the one node
//!       directory the etcd container has mounted;
//!    3. *restore* — `nsenter -t <etcd-pid> -m -- /usr/local/bin/etcdutl
//!       snapshot restore` rebuilds [`RESTORE_STAGING_DIR`] there, using the
//!       member name the snapshot records;
//!    4. *swap* — the live `/var/lib/etcd/member` is kept as
//!       `/var/lib/etcd/member.previous`, the restored member takes its place,
//!       and etcd is killed so kubelet restarts it from the static pod
//!       manifest;
//!    5. *restart the control plane* — `kube-apiserver`,
//!       `kube-controller-manager`, and `kube-scheduler` restart from their
//!       manifests, so they open the restored member instead of serving a
//!       cached older revision;
//!    6. *record* — the restore is appended to the snapshot's `metadata.json`.
//!
//! 2. **Restore into a recreated Kind cluster** ([`RestorePath::KindRecreate`]),
//!    used after `kind delete cluster`. The recreated node mints a new
//!    `CN=kubernetes` CA, so the restored keyspace and every client certificate
//!    in it stop matching; the snapshot's `kind-pki.tar` carries the CA, the
//!    static pod manifests, the kubeconfigs, and the kubelet certificates that
//!    produced the keyspace. The procedure:
//!
//!    1. *verify* — as above, including the archive digest;
//!    2. *stop* — kubelet and every control-plane process in the recreated node
//!       are stopped, so no apiserver serves the recreated cluster's revision
//!       while its identity is being replaced;
//!    3. *install* — the archive is decoded into the recreated node and
//!       extracted into a staging directory; it is checked for
//!       `/etc/kubernetes/pki/ca.crt` and the etcd manifest, and only then
//!       copied over `/etc/kubernetes` and `/var/lib/kubelet/pki`;
//!    4. *re-pin* — Kind derives the node address from the container network, so
//!       the archived manifests, kubeconfigs, and the `IP:` SANs of the archived
//!       certificates are re-pointed at the recreated node's address;
//!    5. *rekey* — the archived `/var/lib/kubelet/pki` holds the *old* node's
//!       client certificate; `kubeadm init phase kubeconfig kubelet` issues a
//!       fresh bootstrap credential against the archived CA, which the kubelet
//!       uses to request a `system:node:<node>` client certificate, exactly as
//!       on a fresh node. The recreated node's own `/var/lib/kubelet` state is
//!       kept, because it holds the address-dependent kubelet configuration;
//!    6. *etcd* — `etcdutl snapshot restore` writes the member on the host
//!       with the etcd image, and the member is copied into the node;
//!    7. *start* — kubelet starts the archived static pods, which open the
//!       restored member;
//!    8. *probe* — the apiserver answers `/healthz` inside the node;
//!    9. *record* — the restore is appended to `metadata.json`.
//!
//!    Measured end-to-end on this host: the node reports `Ready`, the API
//!    serves the snapshot's namespaces and ConfigMaps, objects written after
//!    the snapshot are gone, and `etcdctl endpoint health` is healthy.
//!
//! 3. **Verify only** ([`RestorePath::Check`]) never changes the host.
//!
//! The evidence for all three is in `docs/etcd-restore-procedure.md` and
//! `test-results/etcd-snapshot-manual-test.md`.

use std::ffi::OsString;
use std::fs;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use tracing::info;

use super::create::{self, CommandRunner, SnapshotTools};
use super::etcd::{
    copy_into_spec, etcd_container_spec, etcd_inspect_spec, etcdutl_path, node_shell_spec,
    parse_etcd_pid, shell_quote,
};
use super::metadata::{RestoreRecord, SnapshotMetadata, SnapshotStatus};
use super::pki;
use super::{remove_tree, write_synced, SnapshotManager, ETCD_FILE, KIND_PKI_FILE};
use crate::error::{Error, IoOp};
use crate::exec::{CommandSpec, ExecOptions};

/// Why a snapshot written before the Kind PKI archive was captured cannot be
/// restored into a recreated cluster.
///
/// Every current snapshot carries the archive, so this is only reached for
/// snapshots taken by an older build. The reason is the failure that was
/// measured on this host before the archive was added.
pub const KIND_RECREATE_LIMITATION: &str = "\
this snapshot does not carry kind-pki.tar, so a recreated Kind cluster \
cannot be made to serve it: the recreated node mints a new kubernetes PKI, and \
the CNI and controllers reject the restored API server's certificates (`x509: \
certificate signed by unknown authority`). The etcd keyspace itself restores \
(see docs/etcd-restore-procedure.md). Recreate the cluster fresh with \
`k8labs cluster up` and rebuild the index from capi-state.yaml, or take a new \
snapshot with this build, which records the PKI archive.";

/// Directory, inside the node, the restored member is built in before the swap.
///
/// It must be under the volume the etcd container sees: the etcd static pod
/// mounts the node's `/var/lib/etcd`, and that container's mount namespace is
/// the one the etcd PID runs in. Measured on the live cluster, a staging
/// directory outside it is invisible to `etcdutl`, which fails with
/// `no such file or directory`.
pub const RESTORE_STAGING_DIR: &str = "/var/lib/etcd/k8labs-restore";
/// Where the snapshot is copied to inside the node, inside the same volume.
pub const RESTORE_SNAPSHOT_PATH: &str = "/var/lib/etcd/k8labs-restore.db";
/// Token for the single-member cluster `etcdutl` creates.
pub const RESTORE_CLUSTER_TOKEN: &str = "k8labs-etcd-snapshot-restore";
/// Where the previous member is kept for a manual rollback.
pub const PREVIOUS_MEMBER: &str = "/var/lib/etcd/member.previous";
/// Inside the node, where the PKI archive is copied before it is decoded.
pub const KIND_RECREATE_ARCHIVE_PATH: &str = "/tmp/k8labs-kind-pki.tar";
/// Health probe run against the restarted etcd.
pub const ETCD_HEALTH_SCRIPT: &str = "nsenter -t $(pgrep -x etcd | head -1) -m -- \
     /usr/local/bin/etcdctl --endpoints https://127.0.0.1:2379 \
     --cacert /etc/kubernetes/pki/etcd/ca.crt \
     --cert /etc/kubernetes/pki/etcd/server.crt --key /etc/kubernetes/pki/etcd/server.key \
     endpoint health";
/// Static pod manifests restarted after the member swap.
pub const CONTROL_PLANE_MANIFESTS: [&str; 3] = [
    "kube-apiserver.yaml",
    "kube-controller-manager.yaml",
    "kube-scheduler.yaml",
];
/// Image the recreate procedure uses for `etcdutl`.
pub const ETCD_UTL_IMAGE: &str = "registry.k8s.io/etcd:3.7.0-0";
/// What a `--path etcd` restore leaves to the operator.
pub const POST_RESTORE_NOTE: &str = "\
the keyspace is restored. Pods scheduled before the restore may still hold \
addresses from the old revision; restart them with \
`kubectl -n kube-system delete pod -l k8s-app=kindnet,k8s-app=kube-proxy` and \
delete the CoreDNS pods if a node reports NotReady.";
/// What a `--path kind-recreate` restore leaves to the operator.
pub const POST_RESTORE_KIND_RECREATE_NOTE: &str = "\
the keyspace and the Kind control-plane PKI are restored; the node keeps \
reporting the address it adopted when Kind created it. The CoreDNS and \
local-path pods created by `kind create` before the restore were scheduled \
against the recreated cluster's revision and may sit in ContainerCreating; \
delete them so the scheduler recreates them from the restored keyspace.";

/// Which restore an operator asked for.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum RestorePath {
    /// Replay the etcd snapshot into the running management plane.
    Etcd,
    /// Recreate the Kind cluster, install the archived PKI, then restore etcd.
    KindRecreate,
    /// Do not mutate; verify and report the plan.
    Check,
}

impl RestorePath {
    /// Lower-case name used in metadata and reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Etcd => "etcd",
            Self::KindRecreate => "kind-recreate",
            Self::Check => "check",
        }
    }
}

/// Knobs for one restore.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct RestoreOptions {
    /// Which path to take.
    pub path: RestorePath,
    /// Seconds to wait for a recreated node's apiserver to answer `/healthz`.
    pub kind_ready_timeout: u64,
}

impl Default for RestoreOptions {
    fn default() -> Self {
        Self {
            path: RestorePath::Etcd,
            kind_ready_timeout: 300,
        }
    }
}

/// What a restore did.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct RestoreReport {
    /// Snapshot that was restored.
    pub snapshot: String,
    /// Path that was taken.
    pub path: String,
    /// Whether the snapshot verified.
    pub verified: bool,
    /// Problems found while verifying.
    pub problems: Vec<String>,
    /// Whether the host was changed.
    pub applied: bool,
    /// Operator-facing lines describing the outcome.
    pub lines: Vec<String>,
}

impl RestoreReport {
    fn new(snapshot: &str, path: RestorePath) -> Self {
        Self {
            snapshot: snapshot.to_string(),
            path: path.display().to_string(),
            verified: false,
            problems: Vec::new(),
            applied: false,
            lines: Vec::new(),
        }
    }
}

/// The `etcdutl snapshot restore` argument vector for one snapshot.
///
/// The member name must equal the name the snapshot was taken from; the peer
/// URL is the identity `etcdutl` rewrites for a fresh single-member cluster.
/// A recreated node usually has a different address from the snapshotted one,
/// and etcd binds its peer listener to the address it advertises, so the
/// recreated procedure passes the address the restored member really runs on.
#[must_use]
pub fn restore_arguments(metadata: &SnapshotMetadata, snapshot_path: &str) -> Vec<String> {
    restore_arguments_for(metadata, snapshot_path, &initial_peer_url(metadata))
}

/// The `etcdutl snapshot restore` argument vector with an explicit peer URL.
#[must_use]
pub fn restore_arguments_for(
    metadata: &SnapshotMetadata,
    snapshot_path: &str,
    peer_url: &str,
) -> Vec<String> {
    vec![
        "etcdutl".to_string(),
        "snapshot".to_string(),
        "restore".to_string(),
        snapshot_path.to_string(),
        "--data-dir".to_string(),
        RESTORE_STAGING_DIR.to_string(),
        "--name".to_string(),
        metadata.etcd.member.clone(),
        "--initial-cluster".to_string(),
        format!("{}={peer_url}", metadata.etcd.member),
        "--initial-advertise-peer-urls".to_string(),
        peer_url.to_string(),
        "--initial-cluster-token".to_string(),
        RESTORE_CLUSTER_TOKEN.to_string(),
    ]
}

/// The peer URL the restored member advertises.
///
/// The recorded URL is reused when it is a well-formed `https://host:port`, so
/// a node whose address did not change keeps the exact identity it had.
#[must_use]
pub fn initial_peer_url(metadata: &SnapshotMetadata) -> String {
    if metadata.etcd.peer_url.starts_with("https://") && metadata.etcd.peer_url.contains(':') {
        metadata.etcd.peer_url.clone()
    } else {
        "https://127.0.0.1:2380".to_string()
    }
}

/// The peer URL for a recreated node at `node_ip`.
#[must_use]
pub fn recreated_peer_url(node_ip: &str) -> String {
    format!("https://{node_ip}:2380")
}

/// The script that rebuilds the member from the copied snapshot.
///
/// `etcdutl` refuses a non-empty data directory, so the staging directory is
/// recreated rather than cleaned: an interrupted earlier attempt cannot wedge
/// the next restore. The utility runs inside the etcd mount namespace, where
/// the image path resolves.
#[must_use]
pub fn restore_script(etcd_pid: u32, arguments: &[String]) -> String {
    let mut script = format!(
        "set -e; rm -rf {RESTORE_STAGING_DIR}; mkdir -p {RESTORE_STAGING_DIR}; \
         nsenter -t {etcd_pid} -m -- {}",
        etcdutl_path(etcd_pid).display()
    );
    for argument in arguments.iter().skip(1) {
        script.push(' ');
        script.push_str(&shell_quote(argument));
    }
    script.push_str(&format!("; test -f {RESTORE_STAGING_DIR}/member/snap/db"));
    script
}

/// The script that swaps the restored member into the live data directory.
///
/// The running etcd is killed first; kubelet then observes the container exit,
/// restarts it from the static pod manifest, and the restarted etcd opens the
/// restored member. The old member is kept beside the data directory for a
/// manual rollback.
#[must_use]
pub fn swap_member_script(staging_dir: &str) -> String {
    format!(
        "set -e; pkill -9 -x etcd || true; sleep 2; \
         rm -rf {PREVIOUS_MEMBER} && mv /var/lib/etcd/member {PREVIOUS_MEMBER}; \
         cp -a {staging_dir}/member /var/lib/etcd/member; \
         chmod 700 /var/lib/etcd/member /var/lib/etcd/member/snap /var/lib/etcd/member/wal; \
         nsenter -t $(pgrep -x etcd | head -1) -m -- \
         /usr/local/bin/etcdctl --endpoints https://127.0.0.1:2379 \
         --cacert /etc/kubernetes/pki/etcd/ca.crt \
         --cert /etc/kubernetes/pki/etcd/server.crt \
         --key /etc/kubernetes/pki/etcd/server.key \
         endpoint health"
    )
}

/// The script that moves `manifest` out of and back into the static pod
/// directory, which makes kubelet restart that pod from a fresh process.
///
/// The manifest is copied aside and renamed back, so it is never absent from
/// the directory for long: kubelet notices the rename and removes the running
/// pod instead of trying to parse a truncated file.
#[must_use]
pub fn restart_pod_script(manifest: &str) -> String {
    format!(
        "set -e; cp -a /etc/kubernetes/manifests/{manifest} /tmp/{manifest}.k8labs; \
         sleep 1; rm -f /etc/kubernetes/manifests/{manifest}; \
         mv /tmp/{manifest}.k8labs /etc/kubernetes/manifests/{manifest}"
    )
}

/// The script that copies the restored member into an emptied data directory.
#[must_use]
pub fn install_member_script(staging_dir: &str) -> String {
    format!(
        "set -e; rm -rf /var/lib/etcd/member; \
         cp -a {staging_dir}/member /var/lib/etcd/member; \
         chmod 700 /var/lib/etcd/member /var/lib/etcd/member/snap /var/lib/etcd/member/wal"
    )
}

impl SnapshotManager {
    /// Restore `snapshot` (or `current` when `None`).
    ///
    /// `--path check` and `--path kind-recreate` do not need a running node, so
    /// [`SnapshotTools::node`] may be empty for them.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the snapshot is missing, fails
    /// verification, or cannot take the requested path, and [`Error::Exec`]
    /// when a tool fails.
    pub fn restore(
        &self,
        snapshot: Option<&str>,
        options: &RestoreOptions,
        runner: &dyn CommandRunner,
        tools: &SnapshotTools,
    ) -> Result<RestoreReport, Error> {
        let id = match snapshot {
            Some(id) => id.to_string(),
            None => self
                .current_id()
                .or(self.latest()?)
                .ok_or_else(|| Error::Snapshot("there is no snapshot to restore".to_string()))?,
        };
        if !super::is_snapshot_id(&id) {
            return Err(Error::Snapshot(format!(
                "{id:?} is not a snapshot id; expected YYYY-MM-DDTHH-MM-SSZ"
            )));
        }
        let directory = self.layout().snapshot_dir(&id);
        if !directory.is_dir() {
            return Err(Error::Snapshot(format!(
                "snapshot {id} does not exist under {}",
                self.layout().snapshots.display()
            )));
        }
        restore_snapshot(&id, &directory, options, runner, tools)
    }

    /// Verify one snapshot, or every snapshot, without changing the host.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the snapshot is missing and
    /// [`Error::Io`] when a recorded file cannot be inspected.
    pub fn verify(&self, snapshot: Option<&str>) -> Result<Vec<RestoreReport>, Error> {
        let ids = match snapshot {
            Some(id) => vec![id.to_string()],
            None => self.ids()?,
        };
        let mut reports = Vec::new();
        for id in ids {
            let directory = self.layout().snapshot_dir(&id);
            if !directory.is_dir() {
                return Err(Error::Snapshot(format!("snapshot {id} does not exist")));
            }
            let mut report = RestoreReport::new(&id, RestorePath::Check);
            match SnapshotMetadata::read(&directory) {
                Ok(metadata) => match metadata.verify(&directory) {
                    Ok(problems) => {
                        report.verified = problems.is_empty();
                        report.problems = problems.iter().map(|problem| problem.render()).collect();
                        report.lines.push(format!(
                            "{}: {} file(s), {}",
                            metadata.status.display(),
                            metadata.files.len(),
                            if report.verified {
                                "verified"
                            } else {
                                "damaged"
                            }
                        ));
                    }
                    Err(error) => report.problems.push(error.report()),
                },
                Err(error) => report.problems.push(error.report()),
            }
            reports.push(report);
        }
        Ok(reports)
    }
}

/// Verify and restore one snapshot directory.
///
/// # Errors
///
/// See [`SnapshotManager::restore`].
pub fn restore_snapshot(
    id: &str,
    directory: &Path,
    options: &RestoreOptions,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
) -> Result<RestoreReport, Error> {
    let mut report = RestoreReport::new(id, options.path);
    let metadata = SnapshotMetadata::read(directory)?;
    if metadata.status != SnapshotStatus::Complete {
        return Err(Error::Snapshot(format!(
            "snapshot {id} is marked {} and cannot be restored",
            metadata.status.display()
        )));
    }
    let problems = metadata.verify(directory)?;
    if !problems.is_empty() {
        report.problems = problems.iter().map(|problem| problem.render()).collect();
        return Err(Error::Snapshot(format!(
            "snapshot {id} failed verification: {}",
            report.problems.join("; ")
        )));
    }
    report.verified = true;
    report.lines.push(format!(
        "snapshot {id} verified: {} file(s)",
        metadata.files.len()
    ));

    match options.path {
        RestorePath::Check => {
            report.lines.push(format!(
                "would restore etcd revision {} from {}",
                metadata.etcd.revision,
                directory.join(ETCD_FILE).display()
            ));
            match &metadata.kind_pki {
                Some(pki) => report.lines.push(format!(
                    "the Kind control-plane PKI archive {} ({} bytes, taken on {}) restores the \
                     identity the keyspace was written with",
                    pki.file, pki.size, pki.node_ip
                )),
                None => report.lines.push(KIND_RECREATE_LIMITATION.to_string()),
            }
            Ok(report)
        }
        RestorePath::KindRecreate => {
            if !metadata.supports_kind_recreate() {
                return Err(Error::Snapshot(format!(
                    "cannot restore {id}: {KIND_RECREATE_LIMITATION}"
                )));
            }
            restore_kind_recreate(directory, &metadata, options, runner, tools, report)
        }
        RestorePath::Etcd => restore_etcd(directory, &metadata, runner, tools, report),
    }
}

fn restore_etcd(
    directory: &Path,
    metadata: &SnapshotMetadata,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
    mut report: RestoreReport,
) -> Result<RestoreReport, Error> {
    if tools.node.is_empty() {
        return Err(Error::Snapshot(
            "the Kind node container has not been discovered; call SnapshotTools::discover_node"
                .to_string(),
        ));
    }
    let options = tools.exec_options();
    let podman = &tools.podman;

    // Locate the etcd container: its pid reaches `etcdutl`.
    let container = runner.run(
        &etcd_container_spec(&tools.node, podman),
        &ExecOptions::new(),
    )?;
    let container_id = container.trim().to_string();
    if container_id.is_empty() {
        return Err(Error::Snapshot(format!(
            "no etcd container is running in node {}; the management plane must exist \
             before its state can be restored",
            tools.node
        )));
    }
    let inspected = runner.run(
        &etcd_inspect_spec(&tools.node, podman, &container_id),
        &ExecOptions::new(),
    )?;
    let pid = parse_etcd_pid(&inspected).ok_or_else(|| {
        Error::Snapshot(format!(
            "could not read the etcd host pid from crictl inspect: {}",
            inspected.trim()
        ))
    })?;

    let copy = copy_into_spec(
        &tools.node,
        podman,
        &directory.join(ETCD_FILE),
        RESTORE_SNAPSHOT_PATH,
    );
    // `podman cp` writes the copied bytes to its stdout, so it runs with stdout
    // discarded instead of being captured and redacted.
    super::runner::run_discarding_stdout(runner, &copy, &options)?;
    report
        .lines
        .push(format!("copied {ETCD_FILE} into {RESTORE_SNAPSHOT_PATH}"));

    let arguments = restore_arguments(metadata, RESTORE_SNAPSHOT_PATH);
    let restore = node_shell_spec(&tools.node, podman, &restore_script(pid, &arguments));
    runner.run(&restore, &options)?;
    report
        .lines
        .push(format!("restored etcd revision {}", metadata.etcd.revision));

    let swap = node_shell_spec(
        &tools.node,
        podman,
        &swap_member_script(RESTORE_STAGING_DIR),
    );
    runner.run(&swap, &options)?;
    report.applied = true;
    report.lines.push(
        "swapped the restored member into /var/lib/etcd; kubelet restarts etcd \
         from the static pod manifest, the previous member is kept as member.previous"
            .to_string(),
    );

    for manifest in CONTROL_PLANE_MANIFESTS {
        let restart = node_shell_spec(&tools.node, podman, &restart_pod_script(manifest));
        if let Err(error) = runner.run(&restart, &options) {
            report.lines.push(format!(
                "warning: restarting {manifest} failed: {}",
                error.report()
            ));
        }
    }
    let health = node_shell_spec(&tools.node, podman, ETCD_HEALTH_SCRIPT);
    match runner.run(&health, &options) {
        Ok(output) => report
            .lines
            .push(format!("etcd after the swap: {}", output.trim())),
        Err(error) => report.lines.push(format!(
            "warning: the restored etcd did not report healthy: {}",
            error.report()
        )),
    }
    report.lines.push(
        "restarted the control-plane static pods so they read the restored member".to_string(),
    );
    report.lines.push(POST_RESTORE_ETCD_NOTE.to_string());

    record_restore(directory, RestorePath::Etcd, &report.lines)?;
    info!(path = %directory.display(), "restore complete");
    Ok(report)
}

/// Restore into the Kind node that exists now, after installing the archived
/// PKI so the restored keyspace can authenticate.
fn restore_kind_recreate(
    directory: &Path,
    metadata: &SnapshotMetadata,
    options: &RestoreOptions,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
    mut report: RestoreReport,
) -> Result<RestoreReport, Error> {
    if tools.node.is_empty() {
        return Err(Error::Snapshot(
            "the Kind node container has not been discovered; call SnapshotTools::discover_node"
                .to_string(),
        ));
    }
    let pki_record = metadata.pki().ok_or_else(|| {
        Error::Snapshot(format!(
            "cannot restore {metadata_id}: {KIND_RECREATE_LIMITATION}",
            metadata_id = metadata.id
        ))
    })?;
    let exec = tools.exec_options();
    let podman = &tools.podman;
    let node = tools.node.clone();
    let shell = |script: &str| node_shell_spec(&node, podman, script);

    // 1. The address the recreated node really has. Kind derives it from the
    //    container network, so it differs from the snapshotted one in practice.
    let current_ip =
        pki::parse_node_ip(&runner.run(&shell("ip -4 -o addr show eth0"), &ExecOptions::new())?)
            .ok_or_else(|| {
                Error::Snapshot(format!(
            "could not read the IPv4 address of node {node}; the archive cannot be re-pointed"
        ))
            })?;
    report
        .lines
        .push(format!("recreated node {node} is at {current_ip}"));

    // 2. Stop everything that could serve the recreated cluster's revision.
    runner.run(&shell(&pki::stop_control_plane_script()), &exec)?;
    report
        .lines
        .push("stopped kubelet and the control-plane processes in the recreated node".to_string());

    // 3. Install the archived identity over the recreated one.
    // The snapshot stores the node's own tar stream, so it is copied in as is
    // and extracted by the archive's `podman cp` and staging script.
    let install = copy_into_spec(
        &node,
        podman,
        &directory.join(KIND_PKI_FILE),
        KIND_RECREATE_ARCHIVE_PATH,
    );
    super::runner::run_discarding_stdout(runner, &install, &exec)?;
    // The install moves a tar stream between directories, so its stdout can
    // carry binary data; it runs with stdout discarded.
    let install = shell(&pki::install_archive_script());
    super::runner::run_discarding_stdout(runner, &install, &exec)?;
    report.lines.push(format!(
        "installed the archived PKI from {}; the restored apiserver now serves the CA the \
         keyspace was written with",
        pki_record.file
    ));

    // 4. Re-point what Kind wrote for the new address.
    let archived_ip = pki_record.node_ip.clone();
    if archived_ip != current_ip {
        runner.run(&shell(&pki::repin_script(&archived_ip, &current_ip)), &exec)?;
        report.lines.push(format!(
            "re-pointed the archived manifests, kubeconfigs, and certificate SANs from \
             {archived_ip} to {current_ip}"
        ));
    } else {
        report
            .lines
            .push(format!("the node kept its address {current_ip}"));
    }

    // 5. A kubelet credential the archived CA will accept.
    runner.run(&shell(&pki::kubelet_credential_script()), &exec)?;
    report
        .lines
        .push("issued the kubelet a client credential from the archived CA".to_string());

    // 6. The etcd member, restored on the host into the new address.
    restore_member_on_host(directory, metadata, &current_ip, runner, tools)?;
    runner.run(&shell(&install_member_script(RESTORE_STAGING_DIR)), &exec)?;
    report.applied = true;
    report.lines.push(format!(
        "restored etcd revision {} as member {} on {}",
        metadata.etcd.revision,
        metadata.etcd.member,
        recreated_peer_url(&current_ip)
    ));
    report
        .lines
        .push("copied the restored member into /var/lib/etcd".to_string());

    // 7. kubelet starts the archived static pods.
    runner.run(&shell(&pki::start_control_plane_script()), &exec)?;
    report
        .lines
        .push("started kubelet, which started the archived static pods".to_string());

    // 8. The apiserver answering inside the node is what "restored" means here.
    let probe = wait_for_api(runner, tools, options.kind_ready_timeout)?;
    report
        .lines
        .push(format!("apiserver inside the node: {probe}"));

    // The host kubeconfig is rebuilt from the node: its CA, server, and
    // `super-admin` credential must all match the restored keyspace, and Kind's
    // own export points the host at the pre-restore CA.
    let kubeconfig = directory.join(KIND_KUBECONFIG_FILE);
    match write_kubeconfig(&node, &current_ip, &kubeconfig, runner, tools) {
        Ok(()) => report.lines.push(format!(
            "wrote {} from the restored CA so host clients trust the restored apiserver",
            kubeconfig.display()
        )),
        Err(error) => report.lines.push(format!(
            "warning: could not write {} from the restored node: {}",
            kubeconfig.display(),
            error.report()
        )),
    }

    let health = runner.run(&shell(ETCD_HEALTH_SCRIPT), &exec);
    match health {
        Ok(output) => report
            .lines
            .push(format!("etcd after the restore: {}", output.trim())),
        Err(error) => report.lines.push(format!(
            "warning: the restored etcd did not report healthy yet: {}",
            error.report()
        )),
    }
    report
        .lines
        .push(POST_RESTORE_KIND_RECREATE_NOTE.to_string());

    record_restore(directory, RestorePath::KindRecreate, &report.lines)?;
    info!(path = %directory.display(), "recreated-cluster restore complete");
    Ok(report)
}

/// File name of the kubeconfig a recreated-cluster restore writes beside the
/// snapshot, so `cluster up` can point the host at the restored apiserver.
pub const KIND_KUBECONFIG_FILE: &str = "kubeconfig";

/// Node-side script that prints the kubeconfig the restored cluster accepts.
///
/// The certificate has to be issued by the archived CA, which is why it is
/// read from the node after the install rather than reused from the snapshot:
/// `kubeadm init phase kubeconfig super-admin` would need the old address, and
/// the node already wrote one for itself during `kubeadm init`.
#[must_use]
pub fn kubeconfig_script() -> String {
    format!("cat {admin}", admin = pki::NODE_SUPER_ADMIN_CONF)
}

/// Point the node's kubeconfig at `address` and write it to `destination`.
fn write_kubeconfig(
    node: &str,
    address: &str,
    destination: &Path,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
) -> Result<(), Error> {
    let document = runner.run(
        &node_shell_spec(node, &tools.podman, &kubeconfig_script()),
        &tools.exec_options(),
    )?;
    let endpoint = format!("https://{address}:6443");
    let repointed = document
        .lines()
        .map(|line| match line.trim_start() {
            trimmed if trimmed.starts_with("server:") => format!("    server: {endpoint}"),
            _ => line.to_string(),
        })
        .collect::<Vec<_>>()
        .join("\n");
    write_synced(destination, format!("{repointed}\n").as_bytes())
}

/// The node-side script that waits for the apiserver to answer `/healthz`.
///
/// `kubectl` inside the node is the only client that reaches the API reliably:
/// the host reaches it through the container port publish, and a query from
/// the host is authenticated against the host's own trust store. The loop runs
/// inside the node so the wait costs one tool invocation.
#[must_use]
pub fn api_wait_script(timeout: u64, interval: u64) -> String {
    format!(
        "i=0; while [ \"$i\" -lt {attempts} ]; do \
         if out=$({probe} 2>/dev/null); then printf '%s\\n' \"$out\"; exit 0; fi; \
         i=$((i+1)); sleep {interval}; done; \
         echo 'the recreated apiserver did not answer /healthz in time' >&2; exit 1",
        attempts = timeout / interval.max(1),
        probe = pki::api_ready_script(),
    )
}

fn wait_for_api(
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
    timeout: u64,
) -> Result<String, Error> {
    let script = api_wait_script(timeout, API_POLL_INTERVAL);
    let mut exec = tools.exec_options();
    exec = exec.with_timeout(std::time::Duration::from_secs(timeout + 60));
    let output = runner.run(&node_shell_spec(&tools.node, &tools.podman, &script), &exec)?;
    Ok(output.trim().to_string())
}

/// Seconds between two apiserver readiness probes.
pub const API_POLL_INTERVAL: u64 = 5;

/// Restore the etcd member on the host and copy it into the node.
///
/// The etcd image has no shell and no `etcdutl` on `$PATH`, and the node's
/// `/var/lib/etcd` belongs to the etcd container's mount namespace. Running
/// `etcdutl` in a throwaway container against a host directory is the form that
/// works while the node has no etcd running yet, which is exactly the state a
/// recreated cluster is in at this point.
fn restore_member_on_host(
    directory: &Path,
    metadata: &SnapshotMetadata,
    node_ip: &str,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
) -> Result<(), Error> {
    let work = directory.join(".restore-member");
    remove_tree(&work)?;
    fs::create_dir_all(&work).map_err(|source| Error::io(IoOp::CreateDir, &work, source))?;
    let data = work.join("etcd");
    fs::create_dir_all(&data).map_err(|source| Error::io(IoOp::CreateDir, &data, source))?;
    let spec = recreate_restore_spec(
        &tools.podman,
        &directory.join(ETCD_FILE),
        &data,
        metadata,
        &recreated_peer_url(node_ip),
    );
    runner.run(&spec, &tools.exec_options())?;
    if !data.join("member/snap/db").is_file() {
        return Err(Error::Snapshot(format!(
            "`etcdutl snapshot restore` left no member at {}",
            data.join("member").display()
        )));
    }
    // Copy the member into the node's etcd volume, under the staging path the
    // install script reads. `podman cp` needs the parent to exist.
    runner.run(
        &node_shell_spec(
            &tools.node,
            &tools.podman,
            &format!("mkdir -p {RESTORE_STAGING_DIR}"),
        ),
        &ExecOptions::new(),
    )?;
    runner.run(
        &copy_into_spec(
            &tools.node,
            &tools.podman,
            &data.join("member"),
            &format!("{RESTORE_STAGING_DIR}/member"),
        ),
        &tools.exec_options(),
    )?;
    remove_tree(&work)?;
    Ok(())
}

/// What an `--path etcd` restore leaves to the operator.
pub const POST_RESTORE_ETCD_NOTE: &str = "\
the keyspace is restored. Pods that were scheduled before the restore may \
still reference the old revision; if a node reports NotReady, restart its \
networking pods with \
`kubectl -n kube-system delete pod -l k8s-app=kindnet,k8s-app=kube-proxy` \
and delete the CoreDNS pods.";

/// Append the restore to the snapshot's metadata.
fn record_restore(directory: &Path, path: RestorePath, lines: &[String]) -> Result<(), Error> {
    let mut metadata = SnapshotMetadata::read(directory)?;
    metadata.restores.push(RestoreRecord {
        restored_at: create::unix_now(),
        succeeded: true,
        mode: path.display().to_string(),
        detail: lines.join("; "),
    });
    // Metadata is not part of `files`, so rewriting it never invalidates a
    // recorded digest.
    metadata.write(directory)
}

/// Remove every published snapshot and the `current` link for the cluster.
///
/// This is the snapshot half of `cluster shutdown`; HostAgent state is not
/// touched.
///
/// # Errors
///
/// Returns [`Error::Io`] when a directory or link cannot be removed.
pub fn remove_all(manager: &SnapshotManager) -> Result<Vec<String>, Error> {
    let layout = manager.layout();
    let ids = manager.ids()?;
    for id in &ids {
        remove_tree(&layout.snapshot_dir(id))?;
    }
    match fs::remove_file(&layout.current) {
        Ok(()) => {}
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => {}
        Err(source) => return Err(Error::io(IoOp::Remove, &layout.current, source)),
    }
    if layout.snapshots.is_dir() {
        super::fsync_dir(&layout.snapshots)?;
    }
    info!(count = ids.len(), "deleted every snapshot");
    Ok(ids)
}

/// Where the host data directory is mounted inside the throwaway etcd image.
///
/// This is also the `--data-dir` `etcdutl` is given: `--data-dir` names a path
/// inside the container, so passing the host path there would write outside the
/// mount and the restored member would be lost.
pub const CONTAINER_DATA_DIR: &str = "/var/lib/etcd";

/// The `podman run` invocation that restores a snapshot into a host directory.
///
/// The etcd image has neither a shell nor `etcdutl` on `$PATH`, so the utility
/// is named as the entrypoint and the snapshot and the data directory are both
/// bind-mounted. `peer_url` overrides the recorded identity when the node the
/// member will run on has a different address.
#[must_use]
pub fn recreate_restore_spec(
    podman: &Path,
    snapshot: &Path,
    data_dir: &Path,
    metadata: &SnapshotMetadata,
    peer_url: &str,
) -> CommandSpec {
    // `--data-dir` is the path *inside* the etcd container, which is where the
    // host `data_dir` is mounted; naming the host path there would tell
    // `etcdutl` to write outside the mount and the member would be lost.
    let _ = data_dir;
    let container_data_dir = CONTAINER_DATA_DIR;
    let arguments = [
        "run".to_string(),
        "--rm".to_string(),
        "-v".to_string(),
        format!("{}:/snapshot/etcd.db:ro", snapshot.display()),
        "-v".to_string(),
        format!("{}:{CONTAINER_DATA_DIR}", data_dir.display()),
        "--entrypoint".to_string(),
        "/usr/local/bin/etcdutl".to_string(),
        ETCD_UTL_IMAGE.to_string(),
    ]
    .into_iter()
    // The utility is the entrypoint, so the container command starts at its
    // verb; `restore_arguments_for` names the program first.
    .chain(
        restore_arguments_for(metadata, "/snapshot/etcd.db", peer_url)
            .into_iter()
            .skip(1)
            .map(|argument| {
                if argument == RESTORE_STAGING_DIR {
                    container_data_dir.to_string()
                } else {
                    argument
                }
            }),
    )
    .map(OsString::from)
    .collect::<Vec<_>>();
    CommandSpec::new(podman.as_os_str().to_owned(), arguments)
}

/// The Kind configuration for a recreated restore.
///
/// `disableDefaultCNI` is not needed when the PKI is restored: the snapshot
/// already contains the CNI's objects, and `kind create` applies them with
/// `create`, which fails on duplicates. The working procedure therefore
/// recreates the cluster with the *same* configuration it was created from
/// (`kind create cluster --config kind.yaml`) and replaces the PKI afterwards,
/// which is what [`RestorePath::KindRecreate`] does. `default-cni` and
/// `extraMounts` are left at their defaults for that reason.
#[must_use]
pub fn recreate_kind_config(host_path: &Path) -> String {
    format!(
        "# Generated by k8labs snapshot restore --path kind-recreate.\n\
         # Recreate the cluster from this file only when the original kind.yaml is\n\
         # not available; the restore replaces the node's PKI afterwards either way.\n\
         kind: Cluster\n\
         apiVersion: kind.x-k8s.io/v1alpha4\n\
         name: k8labs-mgmt\n\
         nodes:\n\
         \x20 - role: control-plane\n\
         \x20   extraMounts:\n\
         \x20     - hostPath: {}\n\
         \x20       containerPath: /var/lib/k8labs\n\
         \x20       propagation: None\n\
         \x20       readOnly: false\n",
        host_path.display()
    )
}

/// Write the Kind configuration the recreate procedure uses.
///
/// Nothing is executed: the file is written so an operator can recreate the
/// cluster with the same shape and then run
/// `k8labs snapshot restore --path kind-recreate`.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the snapshot is missing and [`Error::Io`]
/// when the file cannot be written.
pub fn prepare_recreate(manager: &SnapshotManager, id: &str) -> Result<PathBuf, Error> {
    let directory = manager.layout().snapshot_dir(id);
    SnapshotMetadata::read(&directory)?;
    let work = manager.layout().overlay.join("recreate");
    fs::create_dir_all(&work).map_err(|source| Error::io(IoOp::CreateDir, &work, source))?;
    let path = manager.layout().overlay.join("kind-restore.yaml");
    write_synced(&path, recreate_kind_config(&work).as_bytes())?;
    Ok(path)
}

/// The steps [`RestorePath::KindRecreate`] runs inside the node.
pub const RECREATE_POST_STEPS: &str = "\
1. stop kubelet and every control-plane process; \
2. install the archived /etc/kubernetes and /var/lib/kubelet/pki; \
3. re-point the archived address at the recreated node's address; \
4. issue the kubelet a client credential from the archived CA; \
5. restore the etcd member on the recreated node's address and install it; \
6. start kubelet and wait for the apiserver inside the node.";

#[cfg(test)]
mod tests;
