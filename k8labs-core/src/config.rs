//! Declarative `k8labs.yaml` configuration.
//!
//! The configuration names the lab host paths, the management cluster, the
//! workload clusters, and the tool/timeout/concurrency policy the CLI follows.
//! Parsing is deliberately strict: unknown top-level sections are rejected so
//! a typo cannot silently fall back to a default, and cross-field checks
//! (default cluster exists, CIDR is private, cluster names are DNS-safe) run
//! before any command touches the host.
//!
//! Paths containing `~` are kept verbatim at parse time and expanded to `$HOME`
//! by [`expand_path`] at the point of use, so a configuration file stays
//! portable across hosts and machines.

use std::collections::BTreeMap;
use std::fs;
use std::net::Ipv4Addr;
use std::path::{Path, PathBuf};

use serde::Deserialize;
use tracing::debug;

use crate::error::{ConfigError, Error, IoOp};

/// Schema version understood by this build.
pub const CONFIG_SCHEMA_VERSION: u32 = 1;

/// Default file name searched from the working directory upwards.
pub const DEFAULT_CONFIG_FILE: &str = "k8labs.yaml";

/// Default name of the immutable dependency lock.
pub const DEFAULT_LOCK_FILE: &str = "versions.lock.yaml";

/// Root of the parsed `k8labs.yaml`.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct Config {
    /// Schema version; must equal [`CONFIG_SCHEMA_VERSION`].
    pub schema_version: u32,

    /// Host-wide settings: cache, state, tools, timeouts, concurrency.
    #[serde(default)]
    pub global: GlobalConfig,

    /// The owned Kind management plane.
    #[serde(default)]
    pub management: ManagementConfig,

    /// Workload clusters keyed by name.
    #[serde(default)]
    pub clusters: BTreeMap<String, ClusterConfig>,

    /// Cluster started by commands that do not name one.
    #[serde(default)]
    pub default_cluster: Option<String>,

    /// Snapshot policy applied by `cluster down` and `snapshot prune` to every
    /// cluster: retention, automatic pruning, and whether `cluster down`
    /// captures the cluster at all.
    #[serde(default)]
    pub snapshots: SnapshotsConfig,
}

/// Host-wide policy applied to every command.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct GlobalConfig {
    /// Verified artifact cache root.
    #[serde(default = "default_cache_root")]
    pub cache_root: PathBuf,

    /// HostAgent state and configuration directory.
    #[serde(default = "default_agent_config_dir")]
    pub agent_config_dir: PathBuf,

    /// Root holding snapshots written by `cluster down`.
    #[serde(default = "default_snapshot_dir")]
    pub snapshot_dir: PathBuf,

    /// Base workload image consumed by the provider.
    #[serde(default = "default_base_image")]
    pub base_image: PathBuf,

    /// UEFI firmware image passed to Cloud Hypervisor.
    #[serde(default = "default_firmware")]
    pub firmware: PathBuf,

    /// Directory holding per-cluster advisory lock files.
    #[serde(default = "default_lock_dir")]
    pub lock_dir: PathBuf,

    /// Absolute paths of externally managed tools.
    #[serde(default)]
    pub tools: ToolsConfig,

    /// Timeout policy in seconds.
    #[serde(default)]
    pub timeouts: TimeoutsConfig,

    /// Concurrency limits.
    #[serde(default)]
    pub concurrency: ConcurrencyConfig,

    /// Packer bake used by `image build`.
    #[serde(default)]
    pub build: BuildConfig,
}

impl Default for GlobalConfig {
    fn default() -> Self {
        Self {
            cache_root: default_cache_root(),
            agent_config_dir: default_agent_config_dir(),
            snapshot_dir: default_snapshot_dir(),
            base_image: default_base_image(),
            firmware: default_firmware(),
            lock_dir: default_lock_dir(),
            tools: ToolsConfig::default(),
            timeouts: TimeoutsConfig::default(),
            concurrency: ConcurrencyConfig::default(),
            build: BuildConfig::default(),
        }
    }
}

/// The Packer bake `image build` runs.
#[derive(Debug, Clone, Deserialize)]
#[serde(default)]
pub struct BuildConfig {
    /// Rootless bake container image holding Packer, the Cloud Hypervisor
    /// plugin, and `bake-net.sh`.
    pub bake_image: String,
    /// Packer template directory, relative to the configuration root.
    pub template_dir: PathBuf,
    /// Builder the bake selects (`-only`).
    pub only: String,
    /// Variables file inside [`Self::template_dir`].
    pub var_file: PathBuf,
    /// Command run before the bake, relative to the configuration root.
    pub prepare: Option<PathBuf>,
}

impl Default for BuildConfig {
    fn default() -> Self {
        Self {
            bake_image: "localhost/k8labs-bake:dev".to_string(),
            template_dir: PathBuf::from("packer"),
            only: "cloud-hypervisor.base".to_string(),
            var_file: PathBuf::from("vars.pkrvars.hcl"),
            prepare: Some(PathBuf::from("scripts/prepare-esp-image.sh")),
        }
    }
}

/// Absolute paths of the tools the CLI shells out to.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ToolsConfig {
    /// Path to `kind`.
    #[serde(default = "default_kind")]
    pub kind: PathBuf,
    /// Path to `kubectl`.
    #[serde(default = "default_kubectl")]
    pub kubectl: PathBuf,
    /// Path to `clusterctl`.
    #[serde(default = "default_clusterctl")]
    pub clusterctl: PathBuf,
    /// Path to `podman`.
    #[serde(default = "default_podman")]
    pub podman: PathBuf,
    /// Path to `skopeo`.
    #[serde(default = "default_skopeo")]
    pub skopeo: PathBuf,
    /// Path to `cloud-hypervisor`.
    #[serde(default = "default_cloud_hypervisor")]
    pub cloud_hypervisor: PathBuf,
    /// Path to `systemctl`.
    #[serde(default = "default_systemctl")]
    pub systemctl: PathBuf,
    /// Path to `openssl`.
    #[serde(default = "default_openssl")]
    pub openssl: PathBuf,
    /// Path to `etcdctl`.
    #[serde(default = "default_etcdctl")]
    pub etcdctl: PathBuf,
}

impl Default for ToolsConfig {
    fn default() -> Self {
        Self {
            kind: default_kind(),
            kubectl: default_kubectl(),
            clusterctl: default_clusterctl(),
            podman: default_podman(),
            skopeo: default_skopeo(),
            cloud_hypervisor: default_cloud_hypervisor(),
            systemctl: default_systemctl(),
            openssl: default_openssl(),
            etcdctl: default_etcdctl(),
        }
    }
}

/// Timeout policy in seconds.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct TimeoutsConfig {
    /// Ceiling for a single external tool invocation.
    #[serde(default = "default_tool_timeout", rename = "default")]
    pub tool: u64,
    /// Waiting for the Kind management cluster.
    #[serde(default = "default_kind_ready")]
    pub kind_ready: u64,
    /// Waiting for CAPI controllers to become available.
    #[serde(default = "default_capi_ready")]
    pub capi_ready: u64,
    /// Waiting for a workload cluster to report ready.
    #[serde(default = "default_cluster_ready")]
    pub cluster_ready: u64,
    /// Waiting for every workload node to report ready.
    #[serde(default = "default_nodes_ready")]
    pub nodes_ready: u64,
    /// Waiting for a workload cluster to be deleted.
    #[serde(default = "default_cluster_delete")]
    pub cluster_delete: u64,
    /// A single etcd snapshot attempt.
    #[serde(default = "default_snapshot")]
    pub snapshot: u64,
}

impl Default for TimeoutsConfig {
    fn default() -> Self {
        Self {
            tool: default_tool_timeout(),
            kind_ready: default_kind_ready(),
            capi_ready: default_capi_ready(),
            cluster_ready: default_cluster_ready(),
            nodes_ready: default_nodes_ready(),
            cluster_delete: default_cluster_delete(),
            snapshot: default_snapshot(),
        }
    }
}

impl TimeoutsConfig {
    /// Ceiling for a single external tool invocation.
    #[must_use]
    pub fn tool(&self) -> std::time::Duration {
        std::time::Duration::from_secs(self.tool)
    }

    /// Waiting for CAPI controllers to become available.
    #[must_use]
    pub fn capi_ready(&self) -> std::time::Duration {
        std::time::Duration::from_secs(self.capi_ready)
    }

    /// Waiting for a workload cluster to report ready.
    #[must_use]
    pub fn cluster_ready(&self) -> std::time::Duration {
        std::time::Duration::from_secs(self.cluster_ready)
    }

    /// Waiting for every workload node to report ready.
    #[must_use]
    pub fn nodes_ready(&self) -> std::time::Duration {
        std::time::Duration::from_secs(self.nodes_ready)
    }

    /// Waiting for a workload cluster to be deleted.
    #[must_use]
    pub fn cluster_delete(&self) -> std::time::Duration {
        std::time::Duration::from_secs(self.cluster_delete)
    }

    /// A single etcd snapshot attempt.
    #[must_use]
    pub fn snapshot(&self) -> std::time::Duration {
        std::time::Duration::from_secs(self.snapshot)
    }
}

/// Concurrency limits.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ConcurrencyConfig {
    /// Parallel artifact downloads.
    #[serde(default = "default_downloads")]
    pub downloads: usize,
    /// Parallel OCI image pulls.
    #[serde(default = "default_image_pulls")]
    pub image_pulls: usize,
    /// Clusters operated on at once.
    #[serde(default = "default_cluster_operations")]
    pub cluster_operations: usize,
}

impl Default for ConcurrencyConfig {
    fn default() -> Self {
        Self {
            downloads: default_downloads(),
            image_pulls: default_image_pulls(),
            cluster_operations: default_cluster_operations(),
        }
    }
}

/// The owned Kind management plane.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ManagementConfig {
    /// Kind cluster name; its context is `kind-<name>`.
    #[serde(default = "default_management_name")]
    pub name: String,
    /// Kind configuration file used on a fresh create.
    #[serde(default = "default_kind_config")]
    pub kind_config: PathBuf,
    /// Immutable dependency lock consumed by the management plane.
    #[serde(default = "default_lock_file")]
    pub lock_file: PathBuf,
    /// Artifact cache, when it differs from `global.cache_root`.
    #[serde(default)]
    pub cache_root: Option<PathBuf>,
    /// Namespace hosting the CAPI controllers.
    #[serde(default = "default_capi_namespace")]
    pub capi_namespace: String,
    /// Namespace hosting the hypervisor provider.
    #[serde(default = "default_provider_namespace")]
    pub provider_namespace: String,
}

impl Default for ManagementConfig {
    fn default() -> Self {
        Self {
            name: default_management_name(),
            kind_config: default_kind_config(),
            lock_file: default_lock_file(),
            cache_root: None,
            capi_namespace: default_capi_namespace(),
            provider_namespace: default_provider_namespace(),
        }
    }
}

impl ManagementConfig {
    /// The kubectl context Kind exports for this cluster.
    #[must_use]
    pub fn context(&self) -> String {
        format!("kind-{}", self.name)
    }
}

/// A workload cluster.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct ClusterConfig {
    /// Namespace of the CAPI `Cluster` object.
    #[serde(default = "default_cluster_namespace")]
    pub namespace: String,
    /// CAPI topology cluster name; defaults to the map key.
    #[serde(default)]
    pub capi_name: Option<String>,
    /// Multi-document manifest applied to the management plane.
    #[serde(default = "default_manifest")]
    pub manifest: PathBuf,
    /// Where `cluster kubeconfig` writes the admin kubeconfig.
    #[serde(default)]
    pub kubeconfig: Option<PathBuf>,
    /// Kubernetes version requested from the topology.
    pub kubernetes_version: String,
    /// Host network presented to the workload VMs.
    #[serde(default)]
    pub network: NetworkConfig,
    /// Control-plane machine shape.
    pub control_plane: MachineConfig,
    /// Worker machine deployments in apply order.
    #[serde(default)]
    pub workers: Vec<WorkerConfig>,
    /// Snapshot retention applied by `cluster down` and `snapshot prune`.
    #[serde(default)]
    pub retention: RetentionConfig,
}

impl ClusterConfig {
    /// The CAPI object name, falling back to the configuration key.
    #[must_use]
    pub fn capi_name<'a>(&'a self, key: &'a str) -> &'a str {
        self.capi_name.as_deref().unwrap_or(key)
    }

    /// Number of control-plane machines; the lab runs a single one unless the
    /// configuration says otherwise.
    ///
    /// The field is not modelled because `clusters.*.control_plane` is a
    /// machine shape, not a count, and topology manifests carry the count
    /// explicitly. Keeping the default in one place lets the manifest checks
    /// name the expected value.
    #[must_use]
    pub fn control_plane_count(&self) -> u16 {
        1
    }
}

/// Host network presented to workload VMs.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct NetworkConfig {
    /// Bridge name created on the host.
    #[serde(default = "default_bridge")]
    pub bridge_name: String,
    /// IPv4 CIDR assigned to the bridge.
    #[serde(default = "default_cidr")]
    pub cidr: String,
    /// Gateway served to the VMs; must be inside `cidr`.
    #[serde(default = "default_gateway")]
    pub gateway: Ipv4Addr,
    /// DNS address served to the VMs.
    #[serde(default = "default_gateway")]
    pub dns: Ipv4Addr,
    /// nftables table carrying the NAT rules.
    #[serde(default = "default_nat_table")]
    pub nat_table: String,
    /// WAN interface NAT masquerades to, discovered when unset.
    #[serde(default)]
    pub wan_interface: Option<String>,
}

impl Default for NetworkConfig {
    fn default() -> Self {
        Self {
            bridge_name: default_bridge(),
            cidr: default_cidr(),
            gateway: default_gateway(),
            dns: default_gateway(),
            nat_table: default_nat_table(),
            wan_interface: None,
        }
    }
}

/// Machine shape for a control-plane or worker template.
#[derive(Debug, Clone, Copy, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct MachineConfig {
    /// vCPUs.
    pub cpu: u16,
    /// Memory in MiB.
    pub ram: u64,
    /// Disk in MiB.
    pub disk: u64,
}

/// A worker machine deployment.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct WorkerConfig {
    /// MachineDeployment name; the kernel selector keys off it.
    pub name: String,
    /// ClusterClass worker class.
    pub class: String,
    /// Replica count for this deployment.
    pub replicas: u32,
    /// Machine shape for this deployment.
    pub machine: MachineConfig,
}

/// Snapshot retention policy.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct RetentionConfig {
    /// Number of snapshots kept per cluster.
    #[serde(default = "default_keep")]
    pub keep: usize,
    /// Days a failed staging directory is kept before cleanup.
    #[serde(default = "default_staging_retention_days")]
    pub staging_retention_days: u64,
}

impl Default for RetentionConfig {
    fn default() -> Self {
        Self {
            keep: default_keep(),
            staging_retention_days: default_staging_retention_days(),
        }
    }
}

/// Snapshot policy applied to every cluster.
///
/// The `snapshots` block is optional; its defaults reproduce the behaviour of a
/// build that had no block at all: keep three snapshots per cluster, prune after
/// a successful `cluster down`, and snapshot on `cluster down`.
#[derive(Debug, Clone, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SnapshotsConfig {
    /// How many snapshots a cluster keeps.
    #[serde(default)]
    pub retention: RetentionConfig,
    /// Prune the cluster's snapshots after a successful `cluster down`.
    #[serde(default = "default_auto_prune")]
    pub auto_prune: bool,
    /// Whether `cluster down` captures the cluster before it stops it.
    #[serde(default)]
    pub on_down: OnDownConfig,
}

/// What `cluster down` does when it stops a cluster.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default, Deserialize)]
#[serde(rename_all = "kebab-case")]
pub enum OnDownConfig {
    /// Take a snapshot and point `current` at it.
    #[default]
    Snapshot,
    /// Take no snapshot: the management-plane state is dropped on purpose.
    Skip,
}

impl From<OnDownConfig> for crate::snapshot::OnDown {
    fn from(value: OnDownConfig) -> Self {
        match value {
            OnDownConfig::Snapshot => Self::Snapshot,
            OnDownConfig::Skip => Self::Skip,
        }
    }
}

impl Default for SnapshotsConfig {
    fn default() -> Self {
        Self {
            retention: RetentionConfig::default(),
            auto_prune: default_auto_prune(),
            on_down: OnDownConfig::default(),
        }
    }
}

impl SnapshotsConfig {
    /// The retention policy this block describes.
    #[must_use]
    pub fn policy(&self) -> crate::snapshot::RetentionPolicy {
        crate::snapshot::RetentionPolicy::configured(
            self.retention.keep,
            self.auto_prune,
            self.on_down.into(),
        )
    }
}

/// A parsed configuration together with the path it came from.
#[derive(Debug, Clone)]
pub struct LoadedConfig {
    /// Path of the configuration file as supplied by the caller.
    pub path: PathBuf,
    /// The parsed and validated configuration.
    pub config: Config,
}

impl LoadedConfig {
    /// Load and validate a configuration file.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Config`] when the file is unreadable, is not valid
    /// YAML, or violates the schema contract.
    pub fn load(path: &Path) -> Result<Self, Error> {
        let contents = fs::read_to_string(path)
            .map_err(|source| Error::config_io(IoOp::Read, path, source))?;
        let config = Config::from_yaml_str(&contents).map_err(|error| relocate(error, path))?;
        debug!(
            config = %path.display(),
            clusters = config.clusters.len(),
            "loaded k8labs configuration"
        );
        Ok(Self {
            path: path.to_path_buf(),
            config,
        })
    }

    /// Load the configuration, searching upwards from `start` for the default
    /// file name when `explicit` is `None`.
    ///
    /// # Errors
    ///
    /// Returns an error when no configuration is found or the found file is
    /// invalid.
    pub fn discover(explicit: Option<&Path>, start: &Path) -> Result<Self, Error> {
        let path = match explicit {
            Some(path) => path.to_path_buf(),
            None => find_upwards(start, DEFAULT_CONFIG_FILE).ok_or_else(|| {
                Error::from(ConfigError::invalid(
                    start,
                    vec![format!(
                        "no {DEFAULT_CONFIG_FILE} found in {} or any parent directory; \
                         pass --config or create one",
                        start.display()
                    )],
                ))
            })?,
        };
        Self::load(&path)
    }
}

/// Re-point an inline parse error at the file it really came from.
fn relocate(error: ConfigError, path: &Path) -> ConfigError {
    match error {
        ConfigError::Invalid { problems, .. } => ConfigError::invalid(path, problems),
        ConfigError::Yaml { source, .. } => ConfigError::Yaml {
            path: path.to_path_buf(),
            source,
        },
        ConfigError::Schema { source, .. } => ConfigError::Schema {
            path: path.to_path_buf(),
            source,
        },
        ConfigError::MissingField { field, .. } => ConfigError::MissingField {
            path: path.to_path_buf(),
            field,
        },
        ConfigError::Io { op, source, .. } => ConfigError::Io {
            op,
            path: path.to_path_buf(),
            source,
        },
    }
}
/// Walk from `start` upwards looking for `file_name`.
fn find_upwards(start: &Path, file_name: &str) -> Option<PathBuf> {
    let mut current = Some(start);
    while let Some(directory) = current {
        let candidate = directory.join(file_name);
        if candidate.is_file() {
            return Some(candidate);
        }
        current = directory.parent();
    }
    None
}

impl Config {
    /// Parse and validate configuration from a YAML string.
    ///
    /// # Errors
    ///
    /// Returns [`ConfigError::Yaml`] for malformed YAML and
    /// [`ConfigError::Invalid`] for schema or cross-field violations.
    pub fn from_yaml_str(source: &str) -> Result<Self, ConfigError> {
        let config: Self = serde_yaml::from_str(source).map_err(|error| {
            if error.to_string().contains("missing field `schema_version`") {
                ConfigError::MissingField {
                    path: PathBuf::from("<inline>"),
                    field: "schema_version".to_string(),
                }
            } else {
                ConfigError::Schema {
                    path: PathBuf::from("<inline>"),
                    source: error,
                }
            }
        })?;
        let problems = config.validate();
        if problems.is_empty() {
            Ok(config)
        } else {
            Err(ConfigError::invalid(Path::new("<inline>"), problems))
        }
    }

    /// Collect every schema and cross-field violation.
    ///
    /// An empty result means the configuration is usable.
    #[must_use]
    pub fn validate(&self) -> Vec<String> {
        let mut problems = Vec::new();

        if self.schema_version != CONFIG_SCHEMA_VERSION {
            problems.push(format!(
                "schema_version {} is not supported; this build requires {CONFIG_SCHEMA_VERSION}",
                self.schema_version
            ));
        }

        if self.global.tools.kind.as_os_str().is_empty() {
            problems.push("global.tools.kind must not be empty".to_string());
        }
        if self.global.timeouts.tool == 0 {
            problems.push("global.timeouts.default must be greater than zero".to_string());
        }
        for (field, value) in [
            (
                "global.concurrency.downloads",
                self.global.concurrency.downloads,
            ),
            (
                "global.concurrency.image_pulls",
                self.global.concurrency.image_pulls,
            ),
            (
                "global.concurrency.cluster_operations",
                self.global.concurrency.cluster_operations,
            ),
        ] {
            if value == 0 {
                problems.push(format!("{field} must be greater than zero"));
            }
        }
        check_cluster_name(&self.management.name, "management.name", &mut problems);

        if self.snapshots.retention.keep == 0 {
            problems.push("snapshots.retention.keep must be greater than zero".to_string());
        }

        for (name, cluster) in &self.clusters {
            validate_cluster(name, cluster, &mut problems);
        }

        match &self.default_cluster {
            None => problems.push(match self.cluster_names() {
                names if names.is_empty() => {
                    "default_cluster is required and no clusters are defined under clusters"
                        .to_string()
                }
                names => format!(
                    "default_cluster is required; set it to one of: {}",
                    names.join(", ")
                ),
            }),
            Some(name) if !self.clusters.contains_key(name) => problems.push(format!(
                "default_cluster {name:?} is not defined under clusters (defined: {})",
                self.cluster_names().join(", ")
            )),
            Some(_) => {}
        }

        problems
    }

    /// Cluster names in declaration order, for error messages.
    #[must_use]
    pub fn cluster_names(&self) -> Vec<String> {
        self.clusters.keys().cloned().collect()
    }

    /// The cluster selected by `--cluster`, falling back to `default_cluster`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when the selector names an unknown cluster
    /// or when no cluster can be selected at all.
    pub fn resolve_cluster(&self, selector: Option<&str>) -> Result<(&str, &ClusterConfig), Error> {
        let name = selector
            .or(self.default_cluster.as_deref())
            .ok_or_else(|| {
                Error::Validation("no cluster selected and default_cluster is unset".to_string())
            })?;
        self.clusters
            .get_key_value(name)
            .map(|(key, value)| (key.as_str(), value))
            .ok_or_else(|| {
                Error::Validation(format!(
                    "unknown cluster {name:?}; defined clusters: {}",
                    self.cluster_names().join(", ")
                ))
            })
    }

    /// Artifact cache root, preferring the management override.
    #[must_use]
    pub fn cache_root(&self) -> &Path {
        self.management
            .cache_root
            .as_deref()
            .unwrap_or(&self.global.cache_root)
    }
}

fn validate_cluster(name: &str, cluster: &ClusterConfig, problems: &mut Vec<String>) {
    let prefix = format!("clusters.{name}");
    check_cluster_name(name, &prefix, problems);
    if cluster.kubernetes_version.trim().is_empty() {
        problems.push(format!("{prefix}.kubernetes_version must not be empty"));
    }
    if cluster.control_plane.cpu == 0 {
        problems.push(format!(
            "{prefix}.control_plane.cpu must be greater than zero"
        ));
    }
    if cluster.control_plane.ram == 0 || cluster.control_plane.disk == 0 {
        problems.push(format!(
            "{prefix}.control_plane.ram and {prefix}.control_plane.disk must be greater than zero"
        ));
    }
    let mut seen_workers = std::collections::BTreeSet::new();
    for worker in &cluster.workers {
        if !seen_workers.insert(worker.name.as_str()) {
            problems.push(format!(
                "{prefix}.workers contains a duplicate name {:?}",
                worker.name
            ));
        }
        if worker.replicas == 0 {
            problems.push(format!(
                "{prefix}.workers[{}].replicas must be greater than zero",
                worker.name
            ));
        }
        if worker.machine.cpu == 0 || worker.machine.ram == 0 || worker.machine.disk == 0 {
            problems.push(format!(
                "{prefix}.workers[{}].machine cpu, ram, and disk must be greater than zero",
                worker.name
            ));
        }
    }
    problems.extend(network_problems(&cluster.network, &prefix));
    if cluster.retention.keep == 0 {
        problems.push(format!("{prefix}.retention.keep must be greater than zero"));
    }
}

fn network_problems(network: &NetworkConfig, prefix: &str) -> Vec<String> {
    let mut problems = Vec::new();
    match parse_ipv4_cidr(&network.cidr) {
        None => problems.push(format!(
            "{prefix}.network.cidr {:?} is not an IPv4 CIDR such as 192.168.124.0/24",
            network.cidr
        )),
        Some((address, prefix_len)) => {
            if !address.is_private() {
                problems.push(format!(
                    "{prefix}.network.cidr {} must use a private IPv4 range",
                    network.cidr
                ));
            }
            if prefix_len > 30 {
                problems.push(format!(
                    "{prefix}.network.cidr {} leaves no address for a VM",
                    network.cidr
                ));
            }
            if !contains(address, prefix_len, network.gateway) {
                problems.push(format!(
                    "{prefix}.network.gateway {} is outside {}",
                    network.gateway, network.cidr
                ));
            }
            if !contains(address, prefix_len, network.dns) {
                problems.push(format!(
                    "{prefix}.network.dns {} is outside {}",
                    network.dns, network.cidr
                ));
            }
        }
    }
    if network.bridge_name.trim().is_empty() {
        problems.push(format!("{prefix}.network.bridge_name must not be empty"));
    } else if network.bridge_name.len() > 15 {
        problems.push(format!(
            "{prefix}.network.bridge_name {:?} exceeds the 15-byte interface limit",
            network.bridge_name
        ));
    }
    if network.nat_table.trim().is_empty() {
        problems.push(format!("{prefix}.network.nat_table must not be empty"));
    }
    problems
}

fn contains(network: Ipv4Addr, prefix_len: u8, address: Ipv4Addr) -> bool {
    let mask = if prefix_len == 0 {
        0
    } else {
        u32::MAX << (32 - u32::from(prefix_len))
    };
    u32::from(network) & mask == u32::from(address) & mask
}

/// Parse `a.b.c.d/len` into the network address and prefix length.
fn parse_ipv4_cidr(cidr: &str) -> Option<(Ipv4Addr, u8)> {
    let (address, prefix) = cidr.split_once('/')?;
    let address: Ipv4Addr = address.parse().ok()?;
    let prefix_len: u8 = prefix.parse().ok()?;
    if prefix_len > 32 {
        return None;
    }
    Some((address, prefix_len))
}

fn check_cluster_name(name: &str, location: &str, problems: &mut Vec<String>) {
    if name.is_empty() {
        problems.push(format!("{location} must not be empty"));
        return;
    }
    if name.len() > 63 {
        problems.push(format!("{location} {name:?} exceeds 63 characters"));
    }
    let valid = name.chars().all(|character| {
        character.is_ascii_lowercase() || character.is_ascii_digit() || character == '-'
    }) && !name.starts_with('-')
        && !name.ends_with('-');
    if !valid {
        problems.push(format!(
            "{location} {name:?} must be lower-case alphanumeric or '-', and must not start or end with '-'"
        ));
    }
}

/// Expand a leading `~` to `$HOME`.
///
/// Paths without a leading `~` are returned unchanged. When `HOME` is unset an
/// error is returned rather than silently resolving against `/`.
///
/// # Errors
///
/// Returns [`Error::Validation`] when a `~` path is given and `HOME` is unset.
pub fn expand_path(path: &Path) -> Result<PathBuf, Error> {
    let Some(rest) = path.to_str().and_then(|value| value.strip_prefix('~')) else {
        return Ok(path.to_path_buf());
    };
    let home = std::env::var_os("HOME")
        .filter(|value| !value.is_empty())
        .ok_or_else(|| {
            Error::Validation(format!(
                "cannot expand {:?}: HOME is not set",
                path.display()
            ))
        })?;
    Ok(PathBuf::from(home).join(rest.trim_start_matches('/')))
}

macro_rules! tool_defaults {
    ($($function:ident => $program:literal),+ $(,)?) => {
        $(
            fn $function() -> PathBuf {
                PathBuf::from($program)
            }
        )+
    };
}

tool_defaults! {
    default_kind => "kind",
    default_kubectl => "kubectl",
    default_clusterctl => "clusterctl",
    default_podman => "podman",
    default_skopeo => "skopeo",
    default_cloud_hypervisor => "cloud-hypervisor",
    default_systemctl => "systemctl",
    default_openssl => "openssl",
    default_etcdctl => "etcdctl",
}

/// XDG cache location for k8labs, honouring `K8LABS_CACHE_ROOT`.
///
/// Only absolute environment values are used; relative ones would make the
/// result depend on the working directory and are ignored.
fn default_cache_root() -> PathBuf {
    if let Some(root) = absolute_env("K8LABS_CACHE_ROOT") {
        return root;
    }
    match absolute_env("XDG_CACHE_HOME") {
        Some(root) => root.join("k8labs"),
        None => PathBuf::from("~/.cache/k8labs"),
    }
}

fn default_agent_config_dir() -> PathBuf {
    match absolute_env("XDG_CONFIG_HOME") {
        Some(root) => root.join("k8labs/host-agent"),
        None => PathBuf::from("~/.config/k8labs/host-agent"),
    }
}

fn default_snapshot_dir() -> PathBuf {
    state_relative("snapshots")
}

fn default_lock_dir() -> PathBuf {
    state_relative("locks")
}

/// XDG state location for k8labs, honouring `XDG_STATE_HOME`.
fn state_relative(suffix: &str) -> PathBuf {
    match absolute_env("XDG_STATE_HOME") {
        Some(root) => root.join("k8labs").join(suffix),
        None => PathBuf::from(format!("~/.local/state/k8labs/{suffix}")),
    }
}

fn default_base_image() -> PathBuf {
    PathBuf::from("build/k8labs-base.qcow2")
}

/// Firmware produced by the image build; the default matches the Taskfile
/// variable `FIRMWARE_DEST`.
fn default_firmware() -> PathBuf {
    PathBuf::from("build/CLOUDHV.fd")
}

/// Read an environment variable only when it holds an absolute path.
fn absolute_env(variable: &str) -> Option<PathBuf> {
    let value = std::env::var_os(variable)?;
    if value.is_empty() {
        return None;
    }
    let path = PathBuf::from(value);
    if !path.is_absolute() {
        debug!(
            variable,
            value = %path.display(),
            "ignoring relative environment value"
        );
        return None;
    }
    Some(path)
}

fn default_management_name() -> String {
    "k8labs-mgmt".to_string()
}

fn default_kind_config() -> PathBuf {
    PathBuf::from("kind.yaml")
}

fn default_lock_file() -> PathBuf {
    PathBuf::from(DEFAULT_LOCK_FILE)
}

fn default_capi_namespace() -> String {
    "capi-system".to_string()
}

fn default_provider_namespace() -> String {
    "hypervisor-system".to_string()
}

fn default_cluster_namespace() -> String {
    "default".to_string()
}

fn default_manifest() -> PathBuf {
    PathBuf::from("capi/cluster.yaml")
}

fn default_bridge() -> String {
    "k8sbr0".to_string()
}

fn default_cidr() -> String {
    "192.168.124.0/24".to_string()
}

fn default_gateway() -> Ipv4Addr {
    Ipv4Addr::new(192, 168, 124, 1)
}

fn default_nat_table() -> String {
    "k8slab".to_string()
}

fn default_tool_timeout() -> u64 {
    600
}

fn default_kind_ready() -> u64 {
    300
}

fn default_capi_ready() -> u64 {
    300
}

fn default_cluster_ready() -> u64 {
    1_800
}

fn default_nodes_ready() -> u64 {
    600
}

fn default_cluster_delete() -> u64 {
    600
}

fn default_snapshot() -> u64 {
    120
}

fn default_downloads() -> usize {
    4
}

fn default_image_pulls() -> usize {
    2
}

fn default_cluster_operations() -> usize {
    1
}

fn default_keep() -> usize {
    3
}

fn default_auto_prune() -> bool {
    true
}

fn default_staging_retention_days() -> u64 {
    7
}

/// The minimal configuration shared by the unit tests.
#[cfg(test)]
pub(crate) const MINIMAL_CONFIG: &str = "\
schema_version: 1
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
default_cluster: k8labs
";

/// The full example shipped as `k8labs.yaml` at the repository root.
pub const EXAMPLE_CONFIG: &str = include_str!("../examples/k8labs.yaml");

#[cfg(test)]
mod tests {
    use super::*;

    const VALID: &str = "\
schema_version: 1
default_cluster: k8labs
global:
  cache_root: /var/cache/k8labs
clusters:
  k8labs:
    manifest: capi/cluster.yaml
    kubeconfig: build/kubeconfig
    kubernetes_version: v1.37.0
    network:
      bridge_name: k8sbr0
      cidr: 192.168.124.0/24
      gateway: 192.168.124.1
      dns: 192.168.124.1
      nat_table: k8slab
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
    workers:
      - name: md-0
        class: default-worker
        replicas: 1
        machine:
          cpu: 2
          ram: 4096
          disk: 40960
";

    #[test]
    fn valid_config_parses() {
        let config = Config::from_yaml_str(VALID).expect("valid config must parse");
        assert_eq!(config.schema_version, CONFIG_SCHEMA_VERSION);
        assert_eq!(config.default_cluster.as_deref(), Some("k8labs"));
        assert_eq!(config.cache_root(), Path::new("/var/cache/k8labs"));
        let cluster = &config.clusters["k8labs"];
        assert_eq!(cluster.kubernetes_version, "v1.37.0");
        assert_eq!(cluster.network.bridge_name, "k8sbr0");
        assert_eq!(cluster.network.gateway, Ipv4Addr::new(192, 168, 124, 1));
        assert_eq!(cluster.workers.len(), 1);
        assert_eq!(cluster.workers[0].machine.ram, 4096);
        assert_eq!(cluster.capi_name("k8labs"), "k8labs");
    }

    #[test]
    fn field_defaults_apply() {
        let config = Config::from_yaml_str(MINIMAL_CONFIG).expect("minimal config must parse");
        assert_eq!(config.management.name, "k8labs-mgmt");
        assert_eq!(config.management.context(), "kind-k8labs-mgmt");
        assert_eq!(config.management.lock_file, Path::new("versions.lock.yaml"));
        assert_eq!(config.management.kind_config, Path::new("kind.yaml"));
        assert_eq!(config.management.provider_namespace, "hypervisor-system");
        assert_eq!(config.global.tools.kind, Path::new("kind"));
        assert_eq!(config.global.timeouts.tool, 600);
        assert_eq!(config.global.timeouts.tool().as_secs(), 600);
        assert_eq!(config.global.timeouts.cluster_ready().as_secs(), 1_800);
        assert_eq!(config.global.concurrency.downloads, 4);
        assert_eq!(config.global.concurrency.cluster_operations, 1);
        assert_eq!(
            config.global.base_image,
            Path::new("build/k8labs-base.qcow2")
        );
        assert_eq!(config.global.firmware, Path::new("build/CLOUDHV.fd"));
        assert!(config.global.snapshot_dir.starts_with("~"));
        let cluster = &config.clusters["k8labs"];
        assert!(cluster.workers.is_empty());
        assert_eq!(cluster.retention.keep, 3);
        assert_eq!(cluster.retention.staging_retention_days, 7);
        assert_eq!(cluster.network.cidr, "192.168.124.0/24");
        assert_eq!(cluster.network.nat_table, "k8slab");
        assert_eq!(cluster.manifest, Path::new("capi/cluster.yaml"));
        assert_eq!(cluster.namespace, "default");
    }

    #[test]
    fn invalid_schema_version_is_rejected() {
        let source = MINIMAL_CONFIG.replace("schema_version: 1", "schema_version: 99");
        let error = Config::from_yaml_str(&source).expect_err("schema 99 must be rejected");
        let problems = error.problems();
        assert!(
            problems
                .iter()
                .any(|problem| problem.contains("schema_version 99")),
            "unexpected problems: {problems:?}"
        );
    }

    #[test]
    fn missing_schema_version_is_rejected() {
        let source = MINIMAL_CONFIG.replace("schema_version: 1\n", "");
        let error = Config::from_yaml_str(&source).expect_err("schema_version is required");
        assert!(
            matches!(error, ConfigError::MissingField { .. }),
            "missing schema_version must be reported as a missing key, got: {error}"
        );
        assert!(
            error.report().contains("schema_version"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn missing_default_cluster_is_rejected() {
        let source = VALID.replace("default_cluster: k8labs\n", "");
        let error = Config::from_yaml_str(&source).expect_err("default_cluster is required");
        let problems = error.problems();
        assert!(
            problems
                .iter()
                .any(|problem| problem.contains("default_cluster is required")),
            "unexpected problems: {problems:?}"
        );
    }

    #[test]
    fn default_cluster_must_exist() {
        let source = VALID.replace("default_cluster: k8labs", "default_cluster: nope");
        let error = Config::from_yaml_str(&source).expect_err("dangling default must fail");
        assert!(error
            .problems()
            .iter()
            .any(|problem| problem.contains("not defined under clusters")));
    }

    #[test]
    fn unknown_top_level_key_is_rejected() {
        let source = format!("{VALID}\nclusterz: {{}}\n");
        let error = Config::from_yaml_str(&source).expect_err("typo must not be ignored");
        assert!(
            matches!(error, ConfigError::Schema { .. }),
            "unknown keys must fail schema parsing, got: {error}"
        );
        assert!(
            error.report().contains("unknown field `clusterz`"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn gateway_outside_cidr_is_rejected() {
        let source = VALID.replace("gateway: 192.168.124.1", "gateway: 10.9.9.1");
        let error = Config::from_yaml_str(&source).expect_err("gateway must be inside cidr");
        assert!(error
            .problems()
            .iter()
            .any(|problem| problem.contains("is outside")));
    }

    #[test]
    fn public_cidr_is_rejected() {
        let source = VALID
            .replace("cidr: 192.168.124.0/24", "cidr: 8.8.8.0/24")
            .replace("gateway: 192.168.124.1", "gateway: 8.8.8.1")
            .replace("dns: 192.168.124.1", "dns: 8.8.8.1");
        let error = Config::from_yaml_str(&source).expect_err("public range must fail");
        assert!(error
            .problems()
            .iter()
            .any(|problem| problem.contains("private IPv4")));
    }

    #[test]
    fn invalid_cluster_name_is_rejected() {
        let source = VALID
            .replace("  k8labs:\n", "  K8Labs:\n")
            .replace("default_cluster: k8labs", "default_cluster: K8Labs");
        let error = Config::from_yaml_str(&source).expect_err("upper-case name must fail");
        assert!(error
            .problems()
            .iter()
            .any(|problem| problem.contains("lower-case")));
    }

    #[test]
    fn zero_concurrency_is_rejected() {
        let source = format!("{MINIMAL_CONFIG}global:\n  concurrency:\n    downloads: 0\n");
        let error = Config::from_yaml_str(&source).expect_err("zero downloads must fail");
        assert!(error
            .problems()
            .iter()
            .any(|problem| problem.contains("global.concurrency.downloads")));
    }

    #[test]
    fn duplicate_worker_name_is_rejected() {
        let duplicated = format!("{VALID}      - name: md-0\n        class: custom-worker\n        replicas: 1\n        machine:\n          cpu: 2\n          ram: 4096\n          disk: 40960\n");
        let error = Config::from_yaml_str(&duplicated).expect_err("duplicate worker must fail");
        assert!(error
            .problems()
            .iter()
            .any(|problem| problem.contains("duplicate name")));
    }

    #[test]
    fn resolve_cluster_prefers_selector() {
        let config = Config::from_yaml_str(VALID).expect("valid config");
        let (name, _) = config.resolve_cluster(None).expect("default resolves");
        assert_eq!(name, "k8labs");
        let error = config
            .resolve_cluster(Some("missing"))
            .expect_err("unknown selector");
        assert!(error.to_string().contains("unknown cluster"));
    }

    #[test]
    fn shipped_example_is_valid() {
        let config = Config::from_yaml_str(EXAMPLE_CONFIG).expect("example config must parse");
        assert_eq!(config.default_cluster.as_deref(), Some("k8labs"));
        let cluster = &config.clusters["k8labs"];
        assert_eq!(cluster.workers.len(), 2);
        assert_eq!(cluster.workers[1].name, "md-custom");
        assert_eq!(config.management.name, "k8labs-mgmt");
        assert_eq!(config.schema_version, CONFIG_SCHEMA_VERSION);
        assert_eq!(config.cluster_names(), vec!["k8labs".to_string()]);
    }

    /// The example lives at the repository root *and* inside the crate; the
    /// two copies must stay byte-identical so `--config k8labs.yaml` validates
    /// exactly what the library tests.
    #[test]
    fn root_example_matches_crate_example() {
        let crate_copy = Path::new(env!("CARGO_MANIFEST_DIR")).join("examples/k8labs.yaml");
        let root_copy = Path::new(env!("CARGO_MANIFEST_DIR")).join("../k8labs.yaml");
        let read = |path: &Path| fs::read_to_string(path).expect("example is readable");
        assert_eq!(read(&crate_copy), read(&root_copy));
    }

    #[test]
    fn cidr_parser_rejects_bad_input() {
        assert!(parse_ipv4_cidr("192.168.0.0/33").is_none());
        assert!(parse_ipv4_cidr("192.168.0.0").is_none());
        assert!(parse_ipv4_cidr("not-a-cidr/24").is_none());
        assert_eq!(
            parse_ipv4_cidr("10.0.0.0/8"),
            Some((Ipv4Addr::new(10, 0, 0, 0), 8))
        );
    }

    #[test]
    fn expand_path_handles_tilde() {
        let home = std::env::var("HOME").expect("HOME is set in the test environment");
        assert_eq!(
            expand_path(Path::new("~/.cache/k8labs")).expect("tilde expands"),
            PathBuf::from(home).join(".cache/k8labs")
        );
        assert_eq!(
            expand_path(Path::new("build/k8labs-base.qcow2")).expect("relative stays"),
            PathBuf::from("build/k8labs-base.qcow2")
        );
    }

    #[test]
    fn load_reports_missing_file() {
        let error = LoadedConfig::load(Path::new("/nonexistent/k8labs.yaml"))
            .expect_err("missing file must fail");
        assert!(error.report().contains("/nonexistent/k8labs.yaml"));
    }

    #[test]
    fn load_reports_invalid_file_with_its_path() {
        let directory = tempfile::tempdir().expect("temp dir");
        let path = directory.path().join("k8labs.yaml");
        fs::write(
            &path,
            MINIMAL_CONFIG.replace("schema_version: 1", "schema_version: 7"),
        )
        .expect("write config");
        let error = LoadedConfig::load(&path).expect_err("bad schema must fail");
        let report = error.report();
        assert!(report.contains("invalid"));
        assert!(report.contains("k8labs.yaml"));
        assert!(report.contains("schema_version 7"));
    }

    #[test]
    fn discover_walks_upwards() {
        let directory = tempfile::tempdir().expect("temp dir");
        let nested = directory.path().join("a/b/c");
        fs::create_dir_all(&nested).expect("create nested dirs");
        let path = directory.path().join(DEFAULT_CONFIG_FILE);
        fs::write(&path, MINIMAL_CONFIG).expect("write config");
        let loaded = LoadedConfig::discover(None, &nested).expect("found upwards");
        assert_eq!(loaded.path, path);
    }
}
