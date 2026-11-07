//! Snapshot creation: capture the management plane and the workload VMs, then
//! publish the result atomically.
//!
//! The pipeline is one journaled sequence of steps:
//!
//! 1. create `<cluster>/staging/<id>/` and write the intent journal;
//! 2. `etcdctl snapshot save` inside the Kind node, copy `etcd.db` out, and
//!    read its revision with `etcdutl snapshot status`;
//! 3. copy the Kind configuration;
//! 4. copy the Cluster API objects the management plane currently holds;
//! 5. archive the Kind control-plane PKI, static pod manifests, kubeconfigs,
//!    and kubelet certificates, which a recreated cluster needs to
//!    authenticate the restored keyspace;
//! 6. copy every workload VM disk with `cp --reflink=auto`, recording whether
//!    reflink worked;
//! 7. hash every file into `metadata.json`;
//! 8. sync the tree and mark the journal complete;
//! 9. rename the directory into `snapshots/` and replace `current`.
//!
//! Any failure in steps 1–8 removes the staging directory and returns the
//! original error; the previous snapshot and the `current` symlink are never
//! touched, because publication is the only operation that changes them.
//!
//! The host commands are rendered here as [`CommandSpec`]s and executed through
//! [`CommandRunner`]: [`SystemRunner`] runs them for real, [`RecordingRunner`]
//! records them so the exact sequence is asserted without a cluster.

use std::ffi::OsString;
use std::fs;
use std::path::{Path, PathBuf};
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use serde_json::Value;
use tracing::{debug, info, warn};

use super::etcd::{
    copy_out_spec, etcd_container_spec, etcd_inspect_spec, etcd_manifest_spec, parse_etcd_pid,
    snapshot_save_script,
};
use super::journal::{JournalStep, SnapshotJournal};
use super::metadata::{
    DiskCopy, EtcdSnapshot, KindClusterIdentity, MetadataPaths, RestorePathMode, SnapshotFile,
    SnapshotMetadata, SnapshotStatus, SNAPSHOT_SCHEMA_VERSION,
};
use super::pki::{self, KindPkiArchive};
use super::{
    publish, write_synced, SnapshotManager, CAPI_STATE_FILE, ETCD_FILE, KIND_CONFIG_FILE,
    KIND_PKI_FILE,
};
use crate::error::{Error, IoOp};
use crate::exec::builders::{KindBuilder, KubectlBuilder};
use crate::exec::{CommandSpec, ExecError, ExecOptions, MockRecorder};
use crate::progress::{json, Reporter, Span};
pub use crate::snapshot::etcd::EtcdAuth;
pub use crate::snapshot::metadata::CopyMode;

/// Program used to copy VM disks with reflink.
pub const COPY_PROGRAM: &str = "cp";
/// Machine name segment that marks a control-plane VM.
pub const CONTROL_PLANE_MARKER: &str = "control-plane";
/// Columns `etcdutl snapshot status` must report for a snapshot to be trusted.
pub const REQUIRED_ETCD_COLUMNS: [&str; 3] = ["REVISION", "TOTAL KEYS", "TOTAL SIZE"];

/// Runs the external tools a snapshot needs.
///
/// Every method receives the exact argv that will run, so a test double can
/// record the sequence and a production implementation can execute it.
pub trait CommandRunner {
    /// Run `spec` and return its captured standard output.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when the tool is missing or exits non-zero.
    fn run(&self, spec: &CommandSpec, options: &ExecOptions) -> Result<String, Error>;

    /// Copy `source` to `destination` with reflink when the filesystem can, and
    /// report which mode the copy ended up using.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when `cp` fails.
    fn copy_reflink(&self, source: &Path, destination: &Path) -> Result<CopyMode, Error>;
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

    /// Run `cp --reflink=auto` and report whether the copy shares extents.
    ///
    /// The mode is measured from the link count of the destination: a reflink
    /// copy is a second link to the same inode, a full copy is a new inode.
    /// This is the observable meaning of `--reflink=auto`, which falls back to
    /// a byte copy on a filesystem that cannot share extents.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when `cp` cannot start or exits non-zero.
    pub fn copy_with_mode(source: &Path, destination: &Path) -> Result<CopyMode, Error> {
        let spec = copy_spec(source, destination);
        let output = std::process::Command::new(&spec.program)
            .args(&spec.args)
            .env("LC_ALL", "C")
            .output()
            .map_err(|error| {
                Error::Exec(ExecError::Spawn {
                    program: COPY_PROGRAM.to_string(),
                    reason: error.to_string(),
                })
            })?;
        if !output.status.success() {
            return Err(Error::Exec(ExecError::Exit {
                command: spec.redacted(),
                status: format!("exit code {}", output.status.code().unwrap_or(-1)),
                code: output.status.code(),
                captured: String::from_utf8_lossy(&output.stderr).into_owned(),
            }));
        }
        Ok(detect_copy_mode(destination))
    }
}

impl CommandRunner for SystemRunner {
    fn run(&self, spec: &CommandSpec, options: &ExecOptions) -> Result<String, Error> {
        super::runner::run(Path::new(&spec.program), &spec.args, options, &self.secrets)
    }

    fn copy_reflink(&self, source: &Path, destination: &Path) -> Result<CopyMode, Error> {
        Self::copy_with_mode(source, destination)
    }
}

/// A copy recorded by [`RecordingRunner`].
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CopiedDisk {
    /// Machine the disk belongs to.
    pub machine: String,
    /// Source path.
    pub source: PathBuf,
    /// Destination path inside the snapshot.
    pub destination: PathBuf,
    /// Whether the copy shares extents with the source.
    pub copy_mode: CopyMode,
}

/// A [`CommandRunner`] that records every invocation instead of running it.
///
/// Answers are keyed by the joined `program` and arguments, either as an exact
/// match or as a substring match, so a test can answer `nsenter` calls and the
/// `crictl` probes independently. Copies are simulated by writing a marker file
/// so the pipeline's own file handling is still exercised.
#[derive(Debug, Clone)]
pub struct RecordingRunner {
    recorder: std::rc::Rc<std::cell::RefCell<MockRecorder>>,
    stdout: std::collections::BTreeMap<String, String>,
    failing: std::collections::BTreeMap<String, String>,
    copy_mode: CopyMode,
    copies: std::rc::Rc<std::cell::RefCell<Vec<CopiedDisk>>>,
}

impl Default for RecordingRunner {
    fn default() -> Self {
        Self {
            recorder: std::rc::Rc::default(),
            stdout: std::collections::BTreeMap::new(),
            failing: std::collections::BTreeMap::new(),
            copy_mode: CopyMode::Full,
            copies: std::rc::Rc::default(),
        }
    }
}

impl RecordingRunner {
    /// A runner that simulates reflink-capable copies.
    #[must_use]
    pub fn new() -> Self {
        Self {
            copy_mode: CopyMode::Reflink,
            ..Self::default()
        }
    }

    /// Record copies as full copies instead of reflinks.
    #[must_use]
    pub fn with_copy_mode(mut self, copy_mode: CopyMode) -> Self {
        self.copy_mode = copy_mode;
        self
    }

    /// Answer every invocation whose joined argv contains `key` with `stdout`.
    #[must_use]
    pub fn with_stdout(mut self, key: impl Into<String>, stdout: impl Into<String>) -> Self {
        self.stdout.insert(key.into(), stdout.into());
        self
    }

    /// Fail every invocation whose joined argv contains `key`.
    #[must_use]
    pub fn failing(mut self, key: impl Into<String>, reason: impl Into<String>) -> Self {
        self.failing.insert(key.into(), reason.into());
        self
    }

    /// Recorded invocations as `program` followed by its arguments.
    #[must_use]
    pub fn argv(&self) -> Vec<Vec<String>> {
        self.recorder.borrow().argv()
    }

    /// Recorded copies, in order.
    #[must_use]
    pub fn copies(&self) -> Vec<CopiedDisk> {
        self.copies.borrow().clone()
    }
}

/// The arguments of `spec` as one space-joined line.
#[must_use]
pub fn arguments(spec: &CommandSpec) -> String {
    spec.argv()[1..].join(" ")
}

/// Answer for `key`: an exact match first, then the longest matching needle.
/// Needles are matched against the arguments only, which is what a test sees
/// in [`RecordingRunner::argv`].
fn lookup<'a>(
    answers: &'a std::collections::BTreeMap<String, String>,
    arguments: &str,
) -> Option<&'a String> {
    answers.get(arguments).or_else(|| {
        answers
            .iter()
            .filter(|(needle, _)| arguments.contains(needle.as_str()))
            .max_by_key(|(needle, _)| needle.len())
            .map(|(_, value)| value)
    })
}

impl CommandRunner for RecordingRunner {
    fn run(&self, spec: &CommandSpec, options: &ExecOptions) -> Result<String, Error> {
        self.recorder.borrow_mut().record(spec, options);
        let arguments = arguments(spec);
        if let Some(reason) = lookup(&self.failing, &arguments) {
            return Err(Error::Exec(ExecError::Exit {
                command: spec.redacted(),
                status: "exit code 1".to_string(),
                code: Some(1),
                captured: format!("\n  stderr:\n    {reason}\n"),
            }));
        }
        Ok(lookup(&self.stdout, &arguments)
            .cloned()
            .unwrap_or_default())
    }

    fn copy_reflink(&self, source: &Path, destination: &Path) -> Result<CopyMode, Error> {
        let spec = copy_spec(source, destination);
        self.recorder
            .borrow_mut()
            .record(&spec, &ExecOptions::new());
        if let Some(reason) = lookup(&self.failing, "cp --reflink=auto") {
            return Err(Error::Exec(ExecError::Exit {
                command: spec.redacted(),
                status: "exit code 1".to_string(),
                code: Some(1),
                captured: format!("\n  stderr:\n    {reason}\n"),
            }));
        }
        fs::copy(source, destination)
            .map_err(|error| Error::io(IoOp::Write, destination, error))?;
        let machine = destination
            .file_stem()
            .and_then(|name| name.to_str())
            .map(|name| name.strip_prefix(super::VM_PREFIX).unwrap_or(name))
            .unwrap_or_default()
            .to_string();
        self.copies.borrow_mut().push(CopiedDisk {
            machine,
            source: source.to_path_buf(),
            destination: destination.to_path_buf(),
            copy_mode: self.copy_mode,
        });
        Ok(self.copy_mode)
    }
}

/// Whether `path` shares its inode with another file.
fn detect_copy_mode(destination: &Path) -> CopyMode {
    use std::os::unix::fs::MetadataExt as _;
    match fs::metadata(destination) {
        Ok(metadata) if metadata.nlink() > 1 => CopyMode::Reflink,
        Ok(_) => CopyMode::Full,
        Err(_) => CopyMode::Full,
    }
}

/// `cp --reflink=auto <source> <destination>`.
#[must_use]
pub fn copy_spec(source: &Path, destination: &Path) -> CommandSpec {
    CommandSpec::new(
        COPY_PROGRAM,
        [
            OsString::from("--reflink=auto"),
            source.as_os_str().to_owned(),
            destination.as_os_str().to_owned(),
        ],
    )
}

/// Everything [`SnapshotManager::create`] needs beyond its own configuration.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SnapshotRequest {
    /// Configured cluster name, recorded in metadata.
    pub cluster: String,
    /// Kind cluster name.
    pub kind_cluster: String,
    /// Kind configuration file to capture.
    pub kind_config: PathBuf,
    /// HostAgent state root holding `vms/`.
    pub host_state: PathBuf,
    /// Machine names whose disks are captured.
    pub machines: Vec<String>,
    /// Snapshot id to create; the wall clock when unset.
    pub snapshot_id: Option<String>,
    /// Clock used for the journal and metadata.
    pub now: u64,
    /// Version string recorded in metadata.
    pub tool_version: String,
}

impl SnapshotRequest {
    /// A request for `cluster` naming its Kind cluster, Kind configuration, and
    /// HostAgent state root.
    #[must_use]
    pub fn new(
        cluster: impl Into<String>,
        kind_cluster: impl Into<String>,
        kind_config: impl Into<PathBuf>,
        host_state: impl Into<PathBuf>,
    ) -> Self {
        Self {
            cluster: cluster.into(),
            kind_cluster: kind_cluster.into(),
            kind_config: kind_config.into(),
            host_state: host_state.into(),
            machines: Vec::new(),
            snapshot_id: None,
            now: unix_now(),
            tool_version: env!("CARGO_PKG_VERSION").to_string(),
        }
    }

    /// Capture the disks of `machines`.
    #[must_use]
    pub fn with_machines(mut self, machines: impl IntoIterator<Item = String>) -> Self {
        self.machines = machines.into_iter().collect();
        self
    }

    /// Use `snapshot_id` instead of deriving it from the clock.
    #[must_use]
    pub fn with_snapshot_id(mut self, snapshot_id: impl Into<String>) -> Self {
        self.snapshot_id = Some(snapshot_id.into());
        self
    }

    /// Use `now` as the creation time.
    #[must_use]
    pub fn with_now(mut self, now: u64) -> Self {
        self.now = now;
        self
    }
}

/// The wall clock in Unix seconds, or zero when it predates the epoch.
#[must_use]
pub fn unix_now() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|elapsed| elapsed.as_secs())
        .unwrap_or_default()
}

/// The infrastructure a snapshot talks to.
#[derive(Debug, Clone)]
pub struct SnapshotInputs {
    /// Configured cluster name.
    pub cluster: String,
    /// Kind cluster name.
    pub kind_cluster: String,
    /// Kind configuration to capture.
    pub kind_config: PathBuf,
    /// HostAgent state root.
    pub host_state: PathBuf,
    /// Machines whose disks are captured.
    pub machines: Vec<String>,
    /// Id to publish under.
    pub snapshot_id: String,
    /// Creation time in Unix seconds.
    pub now: u64,
    /// Version recorded in metadata.
    pub tool_version: String,
}

impl SnapshotInputs {
    /// Build inputs from a request, resolving the snapshot id.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the id is neither given nor derivable,
    /// or is not `YYYY-MM-DDTHH-MM-SSZ`.
    pub fn resolve(request: &SnapshotRequest) -> Result<Self, Error> {
        let snapshot_id = match &request.snapshot_id {
            Some(id) => id.clone(),
            None => super::format_timestamp(request.now)?,
        };
        if !super::is_snapshot_id(&snapshot_id) {
            return Err(Error::Snapshot(format!(
                "{snapshot_id:?} is not a snapshot id; expected YYYY-MM-DDTHH-MM-SSZ"
            )));
        }
        Ok(Self {
            cluster: request.cluster.clone(),
            kind_cluster: request.kind_cluster.clone(),
            kind_config: request.kind_config.clone(),
            host_state: request.host_state.clone(),
            machines: request.machines.clone(),
            snapshot_id,
            now: request.now,
            tool_version: request.tool_version.clone(),
        })
    }
}

/// Path of the Kind node container for `kind_cluster`.
///
/// On a Docker-backed host Kind names the node `<cluster>-control-plane`. The
/// Podman provider names it after the Pod IP instead, which is why
/// [`SnapshotTools::discover_node`] asks Kind for the name it really used and
/// this helper is only the documented fallback.
#[must_use]
pub fn node_name(kind_cluster: &str) -> String {
    format!("{kind_cluster}-control-plane")
}

/// `kind get nodes --name <cluster>`.
#[must_use]
pub fn kind_nodes_spec(kind: &Path, kind_cluster: &str) -> CommandSpec {
    KindBuilder::new()
        .program(kind.as_os_str().to_owned())
        .command(["get", "nodes", "--name", kind_cluster])
        .spec()
}

/// The first node name in a `kind get nodes` listing, or the conventional name.
#[must_use]
pub fn parse_node(document: &str, kind_cluster: &str) -> String {
    document
        .lines()
        .map(str::trim)
        .find(|line| !line.is_empty())
        .map_or_else(|| node_name(kind_cluster), str::to_string)
}

/// Statistics read from an `etcdutl snapshot status` table.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct EtcdStatus {
    /// HASH column, kept for diagnostics.
    pub hash: String,
    /// REVISION column.
    pub revision: u64,
    /// TOTAL KEYS column.
    pub keys: u64,
    /// Bytes parsed out of TOTAL SIZE.
    pub size: u64,
}

/// Parse the table `etcdutl snapshot status -w table` prints.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the table lacks one of the required
/// columns or a value is not a number.
pub fn parse_status_table(document: &str) -> Result<EtcdStatus, Error> {
    let cells = |line: &str| -> Vec<String> {
        line.trim()
            .trim_matches(|character: char| character == '│' || character == '|')
            .split(['│', '|'])
            .map(|cell| cell.trim().to_string())
            .filter(|cell| !cell.is_empty())
            .collect()
    };
    let rows: Vec<Vec<String>> = document
        .lines()
        .map(str::trim)
        .filter(|line| line.starts_with('│') || line.starts_with('|'))
        .map(cells)
        .filter(|row| !row.is_empty())
        .collect();
    let header = rows
        .first()
        .ok_or_else(|| Error::Snapshot("etcdutl snapshot status printed no table".to_string()))?;
    let value = rows
        .get(1)
        .ok_or_else(|| Error::Snapshot("etcdutl snapshot status printed no row".to_string()))?;
    for name in REQUIRED_ETCD_COLUMNS {
        if !header.iter().any(|cell| cell == name) {
            return Err(Error::Snapshot(format!(
                "etcdutl snapshot status did not report the {name} column: {document}"
            )));
        }
    }
    let column = |name: &str| {
        header
            .iter()
            .position(|cell| cell == name)
            .and_then(|index| value.get(index).cloned())
    };
    let number = |name: &str| -> Result<u64, Error> {
        let raw = column(name)
            .ok_or_else(|| Error::Snapshot(format!("missing {name} column in {document}")))?;
        raw.replace(',', "")
            .parse::<u64>()
            .map_err(|_| Error::Snapshot(format!("{name} {raw:?} is not a number in {document}")))
    };
    Ok(EtcdStatus {
        hash: column("HASH").unwrap_or_default(),
        revision: number("REVISION")?,
        keys: number("TOTAL KEYS")?,
        size: parse_size(&column("TOTAL SIZE").unwrap_or_default()),
    })
}

/// Parse `1.1 MB`-style sizes into bytes.
#[must_use]
pub fn parse_size(value: &str) -> u64 {
    let value = value.trim();
    let Some(index) = value.find(|character: char| !character.is_ascii_digit() && character != '.')
    else {
        return value.parse().unwrap_or_default();
    };
    let (number, unit) = value.split_at(index);
    let Ok(number) = number.parse::<f64>() else {
        return 0;
    };
    let multiplier = match unit.trim() {
        "B" | "" => 1.0,
        "kB" => 1_000.0,
        "MB" => 1_000_000.0,
        "GB" => 1_000_000_000.0,
        "TB" => 1_000_000_000_000.0,
        "KiB" => 1024.0,
        "MiB" => 1_048_576.0,
        "GiB" => 1_073_741_824.0,
        "TiB" => 1_099_511_627_776.0,
        _ => 1.0,
    };
    (number * multiplier) as u64
}

/// The etcd member name from `--name=<name>` in a static pod manifest.
#[must_use]
pub fn parse_member_name(manifest: &str) -> Option<String> {
    manifest.lines().find_map(|line| {
        line.trim()
            .strip_prefix("- --name=")
            .map(|name| name.trim().to_string())
            .filter(|name| !name.is_empty())
    })
}

/// The member peer URL from `--initial-advertise-peer-urls=<url>`.
#[must_use]
pub fn parse_peer_url(manifest: &str) -> Option<String> {
    manifest.lines().find_map(|line| {
        line.trim()
            .strip_prefix("- --initial-advertise-peer-urls=")
            .map(|url| url.trim().to_string())
            .filter(|url| !url.is_empty())
    })
}

/// `kubectl --context <ctx> get clusters.cluster.x-k8s.io --all-namespaces -o yaml`.
#[must_use]
pub fn capi_state_spec(kubectl: &Path, context: &str) -> CommandSpec {
    KubectlBuilder::new()
        .program(kubectl.as_os_str().to_owned())
        .context(context)
        .command([
            "get",
            "clusters.cluster.x-k8s.io",
            "--all-namespaces",
            "-o",
            "yaml",
        ])
        .spec()
}

/// `kubectl --context <ctx> get hypervisormachines... --all-namespaces -o yaml`.
#[must_use]
pub fn hypervisor_machines_spec(kubectl: &Path, context: &str) -> CommandSpec {
    KubectlBuilder::new()
        .program(kubectl.as_os_str().to_owned())
        .context(context)
        .command([
            "get",
            "hypervisormachines.infrastructure.cluster.x-k8s.io",
            "--all-namespaces",
            "-o",
            "yaml",
        ])
        .spec()
}

/// Machine names from a `HypervisorMachine` list.
///
/// The provider names each object after its CAPI `Machine`, falling back to
/// the `spec.machineRef.name` when metadata is absent.
///
/// # Errors
///
/// Returns [`Error::Snapshot`] when the document is not a list with `items`.
pub fn parse_machines(document: &str) -> Result<Vec<String>, Error> {
    let value: Value = serde_yaml::from_str(document)
        .map_err(|error| Error::Snapshot(format!("HypervisorMachine list is not YAML: {error}")))?;
    let items = value
        .get("items")
        .and_then(|items| items.as_array())
        .ok_or_else(|| Error::Snapshot("HypervisorMachine list has no items".to_string()))?;
    let mut machines = Vec::new();
    for item in items {
        let name = item
            .get("metadata")
            .and_then(|metadata| metadata.get("name"))
            .and_then(Value::as_str)
            .or_else(|| {
                item.get("spec")
                    .and_then(|spec| spec.get("machineRef"))
                    .and_then(|reference| reference.get("name"))
                    .and_then(Value::as_str)
            });
        if let Some(name) = name {
            machines.push(name.to_string());
        }
    }
    machines.sort();
    machines.dedup();
    Ok(machines)
}

/// Whether a machine is a control plane, judged by its CAPI-generated name.
#[must_use]
pub fn is_control_plane(machine: &str) -> bool {
    machine.contains(CONTROL_PLANE_MARKER)
}

/// The root disk of one VM, as the HostAgent stores it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct VmDisk {
    /// Machine the disk belongs to.
    pub machine: String,
    /// Source qcow2 on the host.
    pub source: PathBuf,
}

/// Discover the root disk of each machine under `<host_state>/vms`.
///
/// The HostAgent stores `<machine>-root.qcow2` beside the machine's data
/// directory; a machine without one is skipped with a warning, because a lab
/// that has never started that machine has nothing to copy.
#[must_use]
pub fn discover_disks(host_state: &Path, machines: &[String]) -> Vec<VmDisk> {
    let mut disks = Vec::new();
    for machine in machines {
        let source = host_state.join("vms").join(format!("{machine}-root.qcow2"));
        if source.is_file() {
            disks.push(VmDisk {
                machine: machine.clone(),
                source,
            });
        } else {
            warn!(machine, path = %source.display(), "machine has no root disk to snapshot");
        }
    }
    disks
}

/// The snapshot file name for a VM disk copy.
#[must_use]
pub fn vm_file_name(machine: &str) -> String {
    format!("{}{machine}{}", super::VM_PREFIX, super::VM_SUFFIX)
}

/// Where a snapshot keeps its inputs while it is being built.
#[derive(Debug, Clone)]
pub struct StagingArea {
    /// `<cluster>/staging/<id>`
    pub directory: PathBuf,
}

impl StagingArea {
    /// The path of one input inside the staging directory.
    #[must_use]
    pub fn path(&self, name: &str) -> PathBuf {
        self.directory.join(name)
    }
}

/// The host tools and addressing a snapshot needs.
#[derive(Debug, Clone)]
pub struct SnapshotTools {
    /// `podman`.
    pub podman: PathBuf,
    /// `kubectl`.
    pub kubectl: PathBuf,
    /// `kind`.
    pub kind: PathBuf,
    /// Kubernetes context of the management plane (`kind-<cluster>`).
    pub context: String,
    /// Node container name; [`SnapshotTools::discover_node`] fills it in.
    pub node: String,
    /// Etcd client flags.
    pub auth: EtcdAuth,
    /// Path the snapshot is written to inside the node.
    pub etcd_path: String,
    /// Ceiling for one tool invocation.
    pub timeout: Duration,
}

impl SnapshotTools {
    /// Tools from the configured paths, with the node name discovered later.
    #[must_use]
    pub fn new(podman: &Path, kubectl: &Path, kind: &Path, context: &str) -> Self {
        Self {
            podman: podman.to_path_buf(),
            kubectl: kubectl.to_path_buf(),
            kind: kind.to_path_buf(),
            context: context.to_string(),
            node: String::new(),
            auth: EtcdAuth::default(),
            etcd_path: "/var/lib/etcd/k8labs-snapshot.db".to_string(),
            timeout: Duration::from_secs(120),
        }
    }

    /// Use `node` as the Kind node container instead of discovering it.
    #[must_use]
    pub fn with_node(mut self, node: impl Into<String>) -> Self {
        self.node = node.into();
        self
    }

    /// Use `timeout` as the ceiling for one tool invocation.
    #[must_use]
    pub fn with_timeout(mut self, timeout: Duration) -> Self {
        self.timeout = timeout;
        self
    }

    /// The Kind cluster name behind the context.
    #[must_use]
    pub fn kind_cluster(&self) -> &str {
        self.context.trim_start_matches("kind-")
    }

    /// Ask `kind` which node containers the cluster has.
    ///
    /// The Podman provider names nodes after Pod IPs, so the container name
    /// recorded in `kind.yaml` cannot be assumed.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when `kind` fails.
    pub fn discover_node(&mut self, runner: &dyn CommandRunner) -> Result<String, Error> {
        let spec = kind_nodes_spec(&self.kind, self.kind_cluster());
        let document = runner.run(&spec, &ExecOptions::new())?;
        self.node = parse_node(&document, self.kind_cluster());
        Ok(self.node.clone())
    }

    /// The options every tool invocation runs with.
    #[must_use]
    pub fn exec_options(&self) -> ExecOptions {
        ExecOptions::new().with_timeout(self.timeout)
    }
}

/// Build one snapshot inside `staging`, then publish it.
///
/// This is the transactional core: on any error the staging directory is
/// removed and the error returned, so the caller's previous snapshot and the
/// `current` symlink are untouched.
///
/// A staging directory that already holds a complete, verified snapshot tree is
/// published as-is: that is the shape a prepared or offline restore test uses.
///
/// # Errors
///
/// Returns the first failing step's error.
pub fn build(
    manager: &SnapshotManager,
    staging: StagingArea,
    inputs: &SnapshotInputs,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
) -> Result<PathBuf, Error> {
    build_with(manager, staging, inputs, runner, tools, &Reporter::quiet())
}

/// [`build`] reporting each step, and each copied VM disk, through `progress`.
///
/// The snapshot is one operation with two visible levels: a spinner names the
/// step that is running (`etcd`, `kind pki`, `vm disks`, …), and a bar counts
/// the disks as they are copied, so a four-minute disk copy never looks like a
/// hang.
///
/// # Errors
///
/// As [`build`].
pub fn build_with(
    manager: &SnapshotManager,
    staging: StagingArea,
    inputs: &SnapshotInputs,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
    progress: &Reporter,
) -> Result<PathBuf, Error> {
    let span = Span::start("snapshot create");
    let layout = manager.ensure_layout()?;
    let mut steps = progress.start_spinner("snapshot");
    if is_prebuilt(&staging.directory) {
        info!(snapshot = %inputs.snapshot_id, "publishing a prepared snapshot tree");
        steps.set_message("publishing a prepared snapshot tree");
        return publish_tree(&layout, staging);
    }
    let mut journal = SnapshotJournal::begin(&manager.cluster, &inputs.snapshot_id, inputs.now);
    match build_inner(
        &layout,
        &staging,
        inputs,
        runner,
        tools,
        &mut journal,
        &steps,
        progress,
    ) {
        Ok(()) => {
            let published = publish_tree(&layout, staging);
            let elapsed = span.end();
            match &published {
                Ok(path) => {
                    steps.finish(&format!("snapshot published at {}", path.display()));
                    if !progress.is_quiet() {
                        progress.event(
                            &json::JsonEvent::end(
                                json::Operation::new("snapshot").step("create"),
                                elapsed,
                                &format!("snapshot {} published", inputs.snapshot_id),
                            )
                            .with_item(&inputs.snapshot_id)
                            .with_origin("k8labs"),
                        );
                    }
                }
                Err(error) => steps.fail(&format!("publishing the snapshot failed: {error}")),
            }
            published
        }
        Err(error) => {
            steps.fail(&format!("snapshot failed: {}", error.report()));
            journal.fail(error.report(), unix_now());
            cleanup(&layout, &staging, &mut journal, &error);
            Err(error)
        }
    }
}

/// Whether a staging directory already holds a complete snapshot tree.
fn is_prebuilt(directory: &Path) -> bool {
    if !directory.is_dir() {
        return false;
    }
    match SnapshotJournal::read(directory) {
        Ok(journal) if journal.is_complete() => SnapshotMetadata::read(directory).is_ok(),
        Ok(_) => false,
        // A staging directory without a journal is not a prepared tree; the
        // pipeline overwrites it below.
        Err(_) => false,
    }
}

/// Rename a finished staging directory into the published tree.
fn publish_tree(layout: &super::SnapshotLayout, staging: StagingArea) -> Result<PathBuf, Error> {
    let id = match staging.directory.file_name().and_then(|name| name.to_str()) {
        Some(name) if super::is_snapshot_id(name) => name.to_string(),
        _ => {
            return Err(Error::Snapshot(format!(
                "staging directory {} is not named after a snapshot id",
                staging.directory.display()
            )))
        }
    };
    match publish(layout, &id, &staging.directory) {
        Ok(path) => Ok(path),
        Err(error) => {
            match fs::remove_dir_all(&staging.directory) {
                Ok(()) => warn!(error = %error, "publication failed; staging removed"),
                Err(remove) if remove.kind() == std::io::ErrorKind::NotFound => {}
                Err(remove) => {
                    warn!(error = %error, %remove, "publication failed and staging could not be removed");
                }
            }
            Err(error)
        }
    }
}

/// Remove a failed staging directory, keeping the previous snapshot untouched.
fn cleanup(
    layout: &super::SnapshotLayout,
    staging: &StagingArea,
    journal: &mut SnapshotJournal,
    error: &Error,
) {
    if staging.directory.is_dir() {
        if let Err(write) = journal.write(&staging.directory) {
            debug!(error = %write, "could not record the failure in the journal");
        }
    }
    match fs::remove_dir_all(&staging.directory) {
        Ok(()) => warn!(
            snapshot = %journal.snapshot,
            path = %staging.directory.display(),
            error = %error.report(),
            "snapshot failed; staging removed and the previous snapshot kept"
        ),
        Err(remove) if remove.kind() == std::io::ErrorKind::NotFound => {}
        Err(remove) => warn!(
            path = %staging.directory.display(),
            error = %remove,
            "snapshot failed and its staging directory could not be removed"
        ),
    }
    if let Err(sync) = super::fsync_dir(&layout.staging) {
        debug!(error = %sync, "could not sync the staging directory");
    }
}

#[allow(clippy::too_many_arguments)]
fn build_inner(
    layout: &super::SnapshotLayout,
    staging: &StagingArea,
    inputs: &SnapshotInputs,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
    journal: &mut SnapshotJournal,
    steps: &crate::progress::ProgressTracker,
    progress: &Reporter,
) -> Result<(), Error> {
    // Every step below is guarded so any failure — including a journal write
    // that cannot reach disk — reaches the caller's rollback.
    let step = |journal: &mut SnapshotJournal| -> Result<(), Error> {
        steps.set_message("capturing etcd");
        let etcd = capture_etcd(staging, inputs, runner, tools)?;
        steps.set_message("etcd captured");
        journal.complete_step(JournalStep::Etcd, JournalStep::KindConfig, unix_now());
        journal.write(&staging.directory)?;

        steps.set_message("copying the Kind configuration");
        let kind_config = staging.path(KIND_CONFIG_FILE);
        fs::copy(&inputs.kind_config, &kind_config)
            .map_err(|source| Error::io(IoOp::Write, &kind_config, source))?;
        let config_sha256 = SnapshotFile::record(&staging.directory, KIND_CONFIG_FILE)?.sha256;
        journal.complete_step(JournalStep::KindConfig, JournalStep::CapiState, unix_now());
        journal.write(&staging.directory)?;

        steps.set_message("capturing the Cluster API state");
        capture_capi(staging, runner, tools)?;
        journal.complete_step(JournalStep::CapiState, JournalStep::KindPki, unix_now());
        journal.write(&staging.directory)?;

        steps.set_message("archiving the Kind PKI");
        let kind_pki = capture_kind_pki(staging, runner, tools)?;
        tracing::debug!(node_ip = %kind_pki.node_ip, size = kind_pki.size, "captured the Kind PKI archive");
        journal.complete_step(JournalStep::KindPki, JournalStep::VmDisks, unix_now());
        journal.write(&staging.directory)?;

        let disks = capture_disks(staging, inputs, runner, progress)?;
        journal.complete_step(JournalStep::VmDisks, JournalStep::Metadata, unix_now());
        journal.write(&staging.directory)?;

        steps.set_message("recording metadata");
        let metadata = SnapshotMetadata {
            schema_version: SNAPSHOT_SCHEMA_VERSION,
            id: inputs.snapshot_id.clone(),
            cluster: inputs.cluster.clone(),
            kind_cluster: inputs.kind_cluster.clone(),
            created_at: inputs.now,
            status: SnapshotStatus::Complete,
            tool_version: inputs.tool_version.clone(),
            paths: MetadataPaths {
                kind_pki: Some(kind_pki.file.clone()),
                ..MetadataPaths::default()
            },
            etcd,
            kind: KindClusterIdentity {
                name: inputs.kind_cluster.clone(),
                node: tools.node.clone(),
                config_file: KIND_CONFIG_FILE.to_string(),
                config_sha256,
            },
            kind_pki: Some(kind_pki),
            restore_path: RestorePathMode::KindRecreate,
            files: snapshot_files(staging, &disks)?,
            vm_disks: disks,
            dependencies: Vec::new(),
            restores: Vec::new(),
            note: None,
        };
        metadata.validate()?;
        metadata.write(&staging.directory)?;
        journal.complete_step(JournalStep::Metadata, JournalStep::Sync, unix_now());
        journal.write(&staging.directory)?;

        steps.set_message("syncing the snapshot tree");
        super::fsync_tree(&staging.directory)?;
        journal.complete_step(JournalStep::Sync, JournalStep::Completed, unix_now());
        journal.complete_step(JournalStep::Completed, JournalStep::Completed, unix_now());
        journal.write(&staging.directory)?;

        // `metadata.json` was written while the journal was still running;
        // marking the journal complete changes its digest, so the journal entry
        // is recomputed and metadata rewritten. The journal is the commit
        // marker and is therefore hashed after it is final.
        let files = snapshot_files(staging, &metadata.vm_disks)?;
        let mut final_metadata = metadata;
        final_metadata.files = files;
        final_metadata.write(&staging.directory)?;
        super::fsync_dir(&staging.directory)
    };
    fs::create_dir_all(&staging.directory)
        .map_err(|source| Error::io(IoOp::CreateDir, &staging.directory, source))?;
    journal.write(&staging.directory)?;
    super::fsync_dir(&layout.staging)?;
    step(journal)
}

/// Record every file a snapshot must contain.
fn snapshot_files(staging: &StagingArea, disks: &[DiskCopy]) -> Result<Vec<SnapshotFile>, Error> {
    let mut names = vec![
        ETCD_FILE.to_string(),
        KIND_CONFIG_FILE.to_string(),
        CAPI_STATE_FILE.to_string(),
        KIND_PKI_FILE.to_string(),
        super::JOURNAL_FILE.to_string(),
    ];
    names.extend(disks.iter().map(|disk| disk.file.clone()));
    names
        .iter()
        .map(|name| SnapshotFile::record(&staging.directory, name))
        .collect()
}

/// Archive the Kind control-plane PKI and the state it was written with.
///
/// The node writes one tar stream into its own `/tmp` and `podman cp` moves it
/// into the staging directory, where it is hashed. A node-side failure (a
/// missing directory, no space for the stream) leaves no file, so `podman cp`
/// fails and [`pki::check_archive`] refuses an empty one: either way the whole
/// snapshot rolls back instead of publishing an unusable archive.
fn capture_kind_pki(
    staging: &StagingArea,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
) -> Result<KindPkiArchive, Error> {
    if tools.node.is_empty() {
        return Err(Error::Snapshot(
            "the Kind node container has not been discovered; call SnapshotTools::discover_node"
                .to_string(),
        ));
    }
    let destination = staging.path(KIND_PKI_FILE);
    // `tar` writes one stream into the node; `podman cp` moves it into the
    // snapshot directory. No binary data travels through a command's stdout,
    // which the runner captures and redacts as text.
    let capture = pki::capture_archive_spec(&tools.podman, &tools.node, pki::NODE_ARCHIVE_PATH);
    runner.run(&capture, &tools.exec_options())?;
    let copy = pki::copy_out_archive_spec(
        &tools.podman,
        &tools.node,
        pki::NODE_ARCHIVE_PATH,
        &destination,
    );
    super::runner::run_discarding_stdout(runner, &copy, &tools.exec_options())?;
    pki::check_archive(&destination)?;
    super::fsync_file(&destination)?;
    let record = SnapshotFile::record(&staging.directory, KIND_PKI_FILE)?;

    let node_ip = pki::parse_node_ip(&runner.run(
        &super::etcd::node_shell_spec(&tools.node, &tools.podman, "ip -4 -o addr show eth0"),
        &ExecOptions::new(),
    )?)
    .unwrap_or_default();
    if node_ip.is_empty() {
        return Err(Error::Snapshot(format!(
            "could not read the node's IPv4 address; the archive cannot be re-pointed on restore: \
             {}",
            destination.display()
        )));
    }

    Ok(KindPkiArchive {
        file: KIND_PKI_FILE.to_string(),
        node_ip,
        paths: pki::ARCHIVED_PATHS
            .iter()
            .map(|path| (*path).to_string())
            .collect(),
        size: record.size,
        sha256: record.sha256,
        compression: pki::KIND_PKI_COMPRESSION.to_string(),
    })
}

fn capture_etcd(
    staging: &StagingArea,
    inputs: &SnapshotInputs,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
) -> Result<EtcdSnapshot, Error> {
    if tools.node.is_empty() {
        return Err(Error::Snapshot(
            "the Kind node container has not been discovered; call SnapshotTools::discover_node"
                .to_string(),
        ));
    }
    let container = runner.run(
        &etcd_container_spec(&tools.node, &tools.podman),
        &ExecOptions::new(),
    )?;
    let container_id = container.trim().to_string();
    if container_id.is_empty() {
        return Err(Error::Snapshot(format!(
            "no etcd container is running in node {}; is the management plane up?",
            tools.node
        )));
    }
    let inspected = runner.run(
        &etcd_inspect_spec(&tools.node, &tools.podman, &container_id),
        &ExecOptions::new(),
    )?;
    let pid = parse_etcd_pid(&inspected).ok_or_else(|| {
        Error::Snapshot(format!(
            "could not read the etcd host pid from crictl inspect: {}",
            inspected.trim()
        ))
    })?;

    let saved = runner.run(
        &super::etcd::node_shell_spec(
            &tools.node,
            &tools.podman,
            &snapshot_save_script(pid, &tools.auth, &tools.etcd_path),
        ),
        &tools.exec_options(),
    )?;

    let destination = staging.path(ETCD_FILE);
    runner.run(
        &copy_out_spec(&tools.node, &tools.podman, &tools.etcd_path, &destination),
        &tools.exec_options(),
    )?;
    if !destination.is_file() {
        return Err(Error::Snapshot(format!(
            "`podman cp` left no file at {}; the etcd snapshot was not captured",
            destination.display()
        )));
    }

    let status = runner.run(
        &super::etcd::node_shell_spec(
            &tools.node,
            &tools.podman,
            &super::etcd::snapshot_status_script(pid, &tools.etcd_path),
        ),
        &tools.exec_options(),
    )?;
    let status = parse_status_table(&status)?;

    let manifest = runner.run(
        &etcd_manifest_spec(&tools.node, &tools.podman),
        &ExecOptions::new(),
    )?;
    let member = parse_member_name(&manifest).unwrap_or_else(|| node_name(&inputs.kind_cluster));
    let peer_url = parse_peer_url(&manifest).unwrap_or_default();
    let size = fs::metadata(&destination)
        .map_err(|source| Error::io(IoOp::Read, &destination, source))?
        .len();

    Ok(EtcdSnapshot {
        file: ETCD_FILE.to_string(),
        member,
        peer_url,
        endpoint: tools.auth.endpoint.clone(),
        revision: status.revision,
        keys: status.keys,
        size: if status.size == 0 { size } else { status.size },
        server_version: super::etcd::parse_server_version(&saved).unwrap_or_default(),
    })
}

fn capture_capi(
    staging: &StagingArea,
    runner: &dyn CommandRunner,
    tools: &SnapshotTools,
) -> Result<(), Error> {
    // A management plane that has never been bootstrapped has no Cluster API
    // CRDs; `kubectl` then fails and the state is recorded as empty, because
    // the etcd snapshot alone still restores such a cluster.
    let clusters = match runner.run(
        &capi_state_spec(&tools.kubectl, &tools.context),
        &tools.exec_options(),
    ) {
        Ok(document) => document,
        Err(error) => {
            warn!(error = %error, "Cluster API list unavailable; recording it as empty");
            "items: []\n".to_string()
        }
    };
    let machines = match runner.run(
        &hypervisor_machines_spec(&tools.kubectl, &tools.context),
        &tools.exec_options(),
    ) {
        Ok(document) => document,
        Err(error) => {
            warn!(error = %error, "HypervisorMachine list unavailable; recording it as empty");
            "items: []\n".to_string()
        }
    };
    let document = format!(
        "# Cluster API state captured by k8labs. Restoring from etcd is preferred;\n\
         # this document rebuilds the objects when etcd cannot be replayed.\n\
         clusters: |\n{}machines: |\n{}",
        indent(&clusters),
        indent(&machines)
    );
    write_synced(&staging.path(CAPI_STATE_FILE), document.as_bytes())
}

/// Indent every line by two spaces so it nests under a block scalar.
fn indent(document: &str) -> String {
    let mut indented = String::new();
    for line in document.lines() {
        indented.push_str("  ");
        indented.push_str(line);
        indented.push('\n');
    }
    if indented.is_empty() {
        indented.push_str("  \n");
    }
    indented
}

fn capture_disks(
    staging: &StagingArea,
    inputs: &SnapshotInputs,
    runner: &dyn CommandRunner,
    progress: &Reporter,
) -> Result<Vec<DiskCopy>, Error> {
    let candidates = discover_disks(&inputs.host_state, &inputs.machines);
    let mut disks = Vec::new();
    let mut copies = progress.start_items("snapshot disk", &candidates);
    for disk in candidates {
        let file = vm_file_name(&disk.machine);
        let destination = staging.path(&file);
        copies.set_message(&format!("copying {} from {}", file, disk.source.display()));
        let copy_mode = match runner.copy_reflink(&disk.source, &destination) {
            Ok(copy_mode) => copy_mode,
            Err(error) => {
                copies.fail(&format!("{file} failed"));
                return Err(error);
            }
        };
        if !destination.is_file() {
            copies.fail(&format!("{file} failed"));
            return Err(Error::Snapshot(format!(
                "VM disk copy left no file at {}",
                destination.display()
            )));
        }
        super::fsync_file(&destination)?;
        let recorded = SnapshotFile::record(&staging.directory, &file)?;
        copies.done_item(&format!(
            "{file} ({} bytes, {})",
            recorded.size,
            copy_mode.display()
        ));
        disks.push(DiskCopy {
            machine: disk.machine,
            source: disk.source.display().to_string(),
            file,
            copy_mode,
            size: recorded.size,
            sha256: recorded.sha256,
        });
    }
    copies.finish(&format!("{} VM disk(s) copied", disks.len()));
    Ok(disks)
}

#[cfg(test)]
mod tests;
