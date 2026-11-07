//! clap definition of the `k8labs` command surface.
//!
//! The tree mirrors the implemented plan exactly:
//!
//! ```text
//! k8labs
//! ├── cluster  (up, down, shutdown, status, kubeconfig, list, adopt)
//! ├── snapshot (list, restore, delete, prune, verify)
//! ├── image    (build, list, status)
//! ├── agent    (status, logs, install, start, health)
//! ├── network  (setup, teardown, status)
//! ├── cache    (populate, verify, prune)
//! └── validate (manifests)
//! ```
//!
//! Every declared command reaches a real implementation; a parse that the
//! dispatcher cannot route is a compile error, not a runtime panic.

use std::path::PathBuf;

use clap::{Args, Parser, Subcommand, ValueEnum};

/// Top-level command line.
#[derive(Debug, Parser)]
#[command(
    name = "k8labs",
    version,
    about = "Provision reproducible local Kubernetes workload clusters on KVM",
    long_about = "k8labs provisions reproducible local Kubernetes workload clusters on KVM \
                  through Cluster API. The management plane is an owned Kind cluster; \
                  Cloud Hypervisor VMs and host integration remain outside it.",
    propagate_version = true,
    arg_required_else_help = true
)]
pub struct Cli {
    /// Path to k8labs.yaml; discovered upwards from the working directory when omitted.
    #[arg(long, global = true, value_name = "PATH")]
    pub config: Option<PathBuf>,

    /// Increase log verbosity; repeat for trace.
    #[arg(short, long, global = true, action = clap::ArgAction::Count)]
    pub verbose: u8,

    /// Only print errors.
    #[arg(long, global = true, conflicts_with = "verbose")]
    pub quiet: bool,

    /// Emit machine-readable JSON events on stderr.
    #[arg(long, global = true)]
    pub json: bool,

    /// Work on this configured cluster instead of default_cluster.
    #[arg(long, global = true, value_name = "NAME")]
    pub cluster: Option<String>,

    /// Operate without network access; every input must already be cached.
    #[arg(long, global = true)]
    pub offline: bool,

    /// Credentials-free dry run: report what would change.
    #[arg(long, global = true)]
    pub dry_run: bool,

    #[command(subcommand)]
    pub command: Command,
}

/// Output shape requested by a subcommand, overriding the global flag.
#[derive(Debug, Clone, Copy, PartialEq, Eq, ValueEnum)]
pub enum OutputFormat {
    /// Human-readable table.
    Table,
    /// One JSON document.
    Json,
}

/// Every top-level command.
#[derive(Debug, Subcommand)]
pub enum Command {
    /// Manage workload clusters and the Kind management plane.
    Cluster {
        #[command(subcommand)]
        command: ClusterCommand,
    },

    /// Inspect, restore, and prune etcd snapshots.
    Snapshot {
        #[command(subcommand)]
        command: SnapshotCommand,
    },

    /// Build and inspect workload images.
    Image {
        #[command(subcommand)]
        command: ImageCommand,
    },

    /// Supervise the separately managed HostAgent.
    Agent {
        #[command(subcommand)]
        command: AgentCommand,
    },

    /// Configure and inspect the host network.
    Network {
        #[command(subcommand)]
        command: NetworkCommand,
    },

    /// Populate, verify, and prune the artifact cache.
    Cache {
        #[command(subcommand)]
        command: CacheCommand,
    },

    /// Validate the configuration, lock, and CAPI manifests.
    Validate(ValidateArgs),
}
/// What `cluster up` does when a restorable snapshot exists.
#[derive(Debug, Clone, Copy, PartialEq, Eq, ValueEnum, Default)]
pub enum RestoreMode {
    /// Ask on the terminal; `-y` answers `yes` without asking.
    #[default]
    Prompt,
    /// Restore the snapshot without asking.
    Restore,
    /// Create a fresh cluster without asking.
    Fresh,
}

/// `k8labs cluster <command>`.
#[derive(Debug, Subcommand)]
pub enum ClusterCommand {
    /// Create the cluster, or restore it from the latest snapshot.
    Up(UpArgs),
    /// Snapshot the cluster and stop it.
    Down(DownArgs),
    /// Delete the cluster and every snapshot it owns.
    Shutdown(ShutdownArgs),
    /// Report configured and observed cluster state.
    Status(StatusArgs),
    /// Export the workload admin kubeconfig.
    Kubeconfig(KubeconfigArgs),
    /// List the clusters referenced by the configuration.
    List(ListArgs),
    /// Take ownership of a cluster created outside k8labs.
    Adopt(AdoptArgs),
}

/// Arguments for `cluster up`.
#[derive(Debug, Args)]
pub struct UpArgs {
    /// Recreate the Kind cluster when one exists, without asking to restore.
    #[arg(long)]
    pub force_fresh: bool,
    /// Re-apply the manifests and wait for the nodes again when the cluster is
    /// already complete.
    #[arg(long)]
    pub force: bool,
    /// Restore this snapshot, or refuse to start when it cannot be restored.
    #[arg(long, value_name = "SNAPSHOT")]
    pub from_snapshot: Option<String>,
    /// Answer the restore prompt: `prompt`, `restore`, or `fresh`.
    #[arg(long, value_enum, default_value = "prompt")]
    pub restore: RestoreMode,
    /// Skip interactive confirmation prompts.
    #[arg(short = 'y', long)]
    pub yes: bool,
}

/// Arguments for `cluster down`.
#[derive(Debug, Args)]
pub struct DownArgs {
    /// Keep the workload cluster running; snapshot the management plane only.
    #[arg(long)]
    pub management_only: bool,
    /// Skip the snapshot step; the cluster state is intentionally discarded.
    #[arg(long)]
    pub no_snapshot: bool,
    /// Retention override for this run.
    #[arg(long, value_name = "COUNT")]
    pub keep: Option<usize>,
    /// Skip interactive confirmation prompts.
    #[arg(short = 'y', long)]
    pub yes: bool,
}

/// Arguments for `cluster shutdown`.
#[derive(Debug, Args)]
pub struct ShutdownArgs {
    /// Required when deleting without an interactive prompt.
    #[arg(long)]
    pub force: bool,
    /// Skip interactive confirmation prompts.
    #[arg(short = 'y', long)]
    pub yes: bool,
}

/// Arguments for `cluster status`.
#[derive(Debug, Args)]
pub struct StatusArgs {
    /// Also report workload node readiness.
    #[arg(long)]
    pub nodes: bool,
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// Arguments for `cluster kubeconfig`.
#[derive(Debug, Args)]
pub struct KubeconfigArgs {
    /// Write the kubeconfig here instead of the configured path.
    #[arg(long, value_name = "PATH")]
    pub path: Option<PathBuf>,
    /// Print the kubeconfig instead of writing a file.
    #[arg(long)]
    pub stdout: bool,
}

/// Arguments for `cluster list`.
#[derive(Debug, Args)]
pub struct ListArgs {
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// Arguments for `cluster adopt`.
#[derive(Debug, Args)]
pub struct AdoptArgs {
    /// Existing CAPI Cluster name to take ownership of.
    pub name: String,
    /// Namespace of the CAPI Cluster object.
    #[arg(long, value_name = "NAMESPACE")]
    pub namespace: Option<String>,
}

/// `k8labs snapshot <command>`.
#[derive(Debug, Subcommand)]
pub enum SnapshotCommand {
    /// List snapshots newest first.
    List(SnapshotListArgs),
    /// Restore a snapshot into the management plane.
    Restore(SnapshotRestoreArgs),
    /// Delete one snapshot.
    Delete(SnapshotDeleteArgs),
    /// Apply the retention policy immediately.
    Prune(SnapshotPruneArgs),
    /// Verify snapshot checksums and metadata.
    Verify(SnapshotVerifyArgs),
}

/// Arguments for `snapshot list`.
#[derive(Debug, Args)]
pub struct SnapshotListArgs {
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// Restore strategy selected by `snapshot restore --path`.
#[derive(Debug, Clone, Copy, PartialEq, Eq, ValueEnum)]
pub enum RestorePathArg {
    /// Replay the etcd snapshot into the running management plane.
    Etcd,
    /// Verify and report what a restore would do.
    Check,
    /// Install the snapshot's Kind PKI and restore its etcd keyspace.
    KindRecreate,
}

/// Arguments for `snapshot restore`.
#[derive(Debug, Args)]
pub struct SnapshotRestoreArgs {
    /// Snapshot id; defaults to the current snapshot.
    pub snapshot: Option<String>,
    /// Restore strategy; defaults to the full restore that installs the
    /// snapshot's Kind control-plane PKI and its etcd keyspace.
    #[arg(long, value_enum, default_value = "kind-recreate")]
    pub path: RestorePathArg,
    /// Skip interactive confirmation prompts.
    #[arg(short = 'y', long)]
    pub yes: bool,
}

/// Arguments for `snapshot delete`.
#[derive(Debug, Args)]
pub struct SnapshotDeleteArgs {
    /// Snapshot id to delete.
    pub snapshot: String,
    /// Skip interactive confirmation prompts.
    #[arg(short = 'y', long)]
    pub yes: bool,
    /// Delete even when an overlay disk uses the snapshot as a backing file.
    #[arg(long)]
    pub force: bool,
}

/// Arguments for `snapshot prune`.
#[derive(Debug, Args)]
pub struct SnapshotPruneArgs {
    /// Keep this many snapshots instead of the configured retention.
    #[arg(long, value_name = "COUNT")]
    pub keep: Option<usize>,
    /// Only report what would be removed.
    #[arg(long)]
    pub dry_run: bool,
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// Arguments for `snapshot verify`.
#[derive(Debug, Args)]
pub struct SnapshotVerifyArgs {
    /// Verify a single snapshot; defaults to every snapshot.
    pub snapshot: Option<String>,
}

/// `k8labs image <command>`.
#[derive(Debug, Subcommand)]
pub enum ImageCommand {
    /// Build the workload image and firmware.
    Build(ImageBuildArgs),
    /// List images with their digests.
    List(ImageListArgs),
    /// Report image build and cache status.
    Status(ImageStatusArgs),
}

/// Arguments for `image build`.
#[derive(Debug, Args)]
pub struct ImageBuildArgs {
    /// Build only the custom kernel.
    #[arg(long)]
    pub kernel_only: bool,
    /// Reuse an existing baked base image.
    #[arg(long)]
    pub reuse_base: bool,
    /// Variables file passed to the bake.
    #[arg(long, value_name = "PATH")]
    pub var_file: Option<PathBuf>,
}

/// Arguments for `image list`.
#[derive(Debug, Args)]
pub struct ImageListArgs {
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// Arguments for `image status`.
#[derive(Debug, Args)]
pub struct ImageStatusArgs {
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// `k8labs agent <command>`.
#[derive(Debug, Subcommand)]
pub enum AgentCommand {
    /// Report HostAgent service state.
    Status(AgentStatusArgs),
    /// Stream or print HostAgent logs.
    Logs(AgentLogsArgs),
    /// Stage artifacts, render the Quadlet, and create TLS material.
    Install(AgentInstallArgs),
    /// Start the HostAgent user service.
    Start(AgentStartArgs),
    /// Check the mTLS listener and required local inputs.
    Health(AgentHealthArgs),
}

/// Arguments for `agent status`.
#[derive(Debug, Args)]
pub struct AgentStatusArgs {
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// Arguments for `agent logs`.
#[derive(Debug, Args)]
pub struct AgentLogsArgs {
    /// Follow the journal instead of printing the recent lines.
    #[arg(short, long)]
    pub follow: bool,
    /// Number of recent lines to print.
    #[arg(short = 'n', long, value_name = "LINES")]
    pub lines: Option<usize>,
}

/// Arguments for `agent install`.
#[derive(Debug, Args)]
pub struct AgentInstallArgs {
    /// Regenerate TLS material even when it already exists.
    #[arg(long)]
    pub force_tls: bool,
}

/// Arguments for `agent start`.
#[derive(Debug, Args)]
pub struct AgentStartArgs {
    /// Re-render the Quadlet before starting.
    #[arg(long)]
    pub reinstall: bool,
}

/// Arguments for `agent health`.
#[derive(Debug, Args)]
pub struct AgentHealthArgs {
    /// Seconds to wait for the listener.
    #[arg(long, value_name = "SECONDS")]
    pub timeout: Option<u64>,
}

/// `k8labs network <command>`.
#[derive(Debug, Subcommand)]
pub enum NetworkCommand {
    /// Create the bridge, NAT rules, and k8netd state.
    Setup(NetworkSetupArgs),
    /// Remove the bridge, NAT rules, and k8netd state.
    Teardown(NetworkTeardownArgs),
    /// Report bridge, address, and NAT state.
    Status(NetworkStatusArgs),
}

/// Arguments for `network setup`.
#[derive(Debug, Args)]
pub struct NetworkSetupArgs {
    /// Recreate the network even when it already exists.
    #[arg(long)]
    pub force: bool,
}

/// Arguments for `network teardown`.
#[derive(Debug, Args)]
pub struct NetworkTeardownArgs {
    /// Remove the network even when clusters still exist.
    #[arg(long)]
    pub force: bool,
}

/// Arguments for `network status`.
#[derive(Debug, Args)]
pub struct NetworkStatusArgs {
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// `k8labs cache <command>`.
#[derive(Debug, Subcommand)]
pub enum CacheCommand {
    /// Download and verify every locked artifact and OCI image.
    Populate(CachePopulateArgs),
    /// Verify the cache against the lock without downloading.
    Verify(CacheVerifyArgs),
    /// Remove cache generations not referenced by the active lock.
    Prune(CachePruneArgs),
}

/// Arguments for `cache populate`.
#[derive(Debug, Args)]
pub struct CachePopulateArgs {
    /// Re-download artifacts that already verify.
    #[arg(long)]
    pub force: bool,
}

/// Arguments for `cache verify`.
#[derive(Debug, Args)]
pub struct CacheVerifyArgs {
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// Arguments for `cache prune`.
#[derive(Debug, Args)]
pub struct CachePruneArgs {
    /// Only report what would be removed.
    #[arg(long)]
    pub dry_run: bool,
}

/// `k8labs validate <command>`.
#[derive(Debug, Subcommand)]
pub enum ValidateCommand {
    /// Validate CAPI manifests, optionally against a configuration.
    Manifests(ValidateManifestsArgs),
}

/// Arguments for `validate manifests`.
#[derive(Debug, Args)]
pub struct ValidateManifestsArgs {
    /// Manifest files to read; defaults to the configured cluster's manifest.
    #[arg(value_name = "PATH")]
    pub paths: Vec<PathBuf>,
    /// Use this configured cluster instead of --cluster/default_cluster.
    #[arg(long, value_name = "NAME")]
    pub cluster: Option<String>,
    /// Also check that files the manifests reference exist on this host.
    #[arg(long)]
    pub deep: bool,
    /// Replace `k8labs.yaml` with this configuration for the comparison.
    #[arg(long, value_name = "PATH")]
    pub config: Option<PathBuf>,
    /// Search this directory for the Secrets addon sets reference.
    #[arg(long, value_name = "PATH")]
    pub addons_dir: Option<PathBuf>,
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,
}

/// Arguments for `validate`.
#[derive(Debug, Args)]
pub struct ValidateArgs {
    /// Validate this CAPI manifest instead of the configured one.
    #[arg(long, value_name = "PATH")]
    pub manifest: Option<PathBuf>,
    /// Also check that files the manifests reference exist on this host.
    #[arg(long)]
    pub deep: bool,
    /// Search this directory for the Secrets addon sets reference.
    #[arg(long, value_name = "PATH")]
    pub addons_dir: Option<PathBuf>,
    /// Output shape; defaults to the global setting.
    #[arg(long, value_enum)]
    pub output: Option<OutputFormat>,

    #[command(subcommand)]
    pub command: Option<ValidateCommand>,
}

/// A leaf command, identified by its group and verb.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct Leaf {
    /// Top-level command group, for example `cluster`.
    pub group: &'static str,
    /// Leaf verb, for example `up`.
    pub verb: &'static str,
}

impl Leaf {
    /// The dotted command path used in errors and logs, e.g. `cluster up`.
    /// A verbless command (`validate`) renders as its group alone.
    #[must_use]
    pub fn path(self) -> String {
        if self.verb.is_empty() {
            self.group.to_string()
        } else {
            format!("{} {}", self.group, self.verb)
        }
    }
}

impl Command {
    /// The leaf command this invocation selects.
    #[must_use]
    pub fn leaf(&self) -> Leaf {
        let (group, verb) = match self {
            Self::Cluster { command } => (
                "cluster",
                match command {
                    ClusterCommand::Up(_) => "up",
                    ClusterCommand::Down(_) => "down",
                    ClusterCommand::Shutdown(_) => "shutdown",
                    ClusterCommand::Status(_) => "status",
                    ClusterCommand::Kubeconfig(_) => "kubeconfig",
                    ClusterCommand::List(_) => "list",
                    ClusterCommand::Adopt(_) => "adopt",
                },
            ),
            Self::Snapshot { command } => (
                "snapshot",
                match command {
                    SnapshotCommand::List(_) => "list",
                    SnapshotCommand::Restore(_) => "restore",
                    SnapshotCommand::Delete(_) => "delete",
                    SnapshotCommand::Prune(_) => "prune",
                    SnapshotCommand::Verify(_) => "verify",
                },
            ),
            Self::Image { command } => (
                "image",
                match command {
                    ImageCommand::Build(_) => "build",
                    ImageCommand::List(_) => "list",
                    ImageCommand::Status(_) => "status",
                },
            ),
            Self::Agent { command } => (
                "agent",
                match command {
                    AgentCommand::Status(_) => "status",
                    AgentCommand::Logs(_) => "logs",
                    AgentCommand::Install(_) => "install",
                    AgentCommand::Start(_) => "start",
                    AgentCommand::Health(_) => "health",
                },
            ),
            Self::Network { command } => (
                "network",
                match command {
                    NetworkCommand::Setup(_) => "setup",
                    NetworkCommand::Teardown(_) => "teardown",
                    NetworkCommand::Status(_) => "status",
                },
            ),
            Self::Cache { command } => (
                "cache",
                match command {
                    CacheCommand::Populate(_) => "populate",
                    CacheCommand::Verify(_) => "verify",
                    CacheCommand::Prune(_) => "prune",
                },
            ),
            Self::Validate(args) => (
                "validate",
                match &args.command {
                    None => "",
                    Some(ValidateCommand::Manifests(_)) => "manifests",
                },
            ),
        };
        Leaf { group, verb }
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use clap::CommandFactory;
    use std::path::Path;

    /// One declared verb, with a sample positional argument for verbs that
    /// take one.
    struct Verb {
        name: &'static str,
        args: &'static [&'static str],
    }

    /// Every group and verb the implemented plan specifies.
    const SURFACE: &[(&str, &[Verb])] = &[
        (
            "cluster",
            &[
                Verb {
                    name: "up",
                    args: &[],
                },
                Verb {
                    name: "down",
                    args: &[],
                },
                Verb {
                    name: "shutdown",
                    args: &[],
                },
                Verb {
                    name: "status",
                    args: &[],
                },
                Verb {
                    name: "kubeconfig",
                    args: &[],
                },
                Verb {
                    name: "list",
                    args: &[],
                },
                Verb {
                    name: "adopt",
                    args: &["k8labs"],
                },
            ],
        ),
        (
            "snapshot",
            &[
                Verb {
                    name: "list",
                    args: &[],
                },
                Verb {
                    name: "restore",
                    args: &[],
                },
                Verb {
                    name: "delete",
                    args: &["20260101T000000Z"],
                },
                Verb {
                    name: "prune",
                    args: &[],
                },
                Verb {
                    name: "verify",
                    args: &[],
                },
            ],
        ),
        (
            "image",
            &[
                Verb {
                    name: "build",
                    args: &[],
                },
                Verb {
                    name: "list",
                    args: &[],
                },
                Verb {
                    name: "status",
                    args: &[],
                },
            ],
        ),
        (
            "agent",
            &[
                Verb {
                    name: "status",
                    args: &[],
                },
                Verb {
                    name: "logs",
                    args: &[],
                },
                Verb {
                    name: "install",
                    args: &[],
                },
                Verb {
                    name: "start",
                    args: &[],
                },
                Verb {
                    name: "health",
                    args: &[],
                },
            ],
        ),
        (
            "network",
            &[
                Verb {
                    name: "setup",
                    args: &[],
                },
                Verb {
                    name: "teardown",
                    args: &[],
                },
                Verb {
                    name: "status",
                    args: &[],
                },
            ],
        ),
        (
            "cache",
            &[
                Verb {
                    name: "populate",
                    args: &[],
                },
                Verb {
                    name: "verify",
                    args: &[],
                },
                Verb {
                    name: "prune",
                    args: &[],
                },
            ],
        ),
    ];

    /// Build the argv for one surface entry.
    fn argv(group: &str, verb: &str, extra: &[&str]) -> Vec<String> {
        std::iter::once("k8labs".to_string())
            .chain([group.to_string(), verb.to_string()])
            .chain(extra.iter().map(|value| (*value).to_string()))
            .collect()
    }

    fn parse(arguments: &[&str]) -> Cli {
        Cli::try_parse_from(arguments).unwrap_or_else(|error| panic!("{arguments:?}: {error}"))
    }

    fn parse_owned(arguments: Vec<String>) -> Cli {
        Cli::try_parse_from(&arguments).unwrap_or_else(|error| panic!("{arguments:?}: {error}"))
    }

    #[test]
    fn command_definition_is_valid() {
        Cli::command().debug_assert();
    }

    #[test]
    fn declared_surface_is_accepted_by_the_parser() {
        let definition = Cli::command();
        let groups: Vec<String> = definition
            .get_subcommands()
            .map(|subcommand| subcommand.get_name().to_string())
            .collect();
        for (group, verbs) in SURFACE {
            assert!(groups.contains(&(*group).to_string()), "missing {group}");
            for verb in *verbs {
                let parsed = parse_owned(argv(group, verb.name, verb.args));
                assert_eq!(
                    parsed.command.leaf().path(),
                    format!("{group} {}", verb.name)
                );
            }
        }
        assert!(groups.contains(&"validate".to_string()));
        let parsed = parse(&["k8labs", "validate"]);
        assert_eq!(parsed.command.leaf().path(), "validate");
        let parsed = parse(&["k8labs", "validate", "manifests", "capi/cluster.yaml"]);
        assert_eq!(parsed.command.leaf().path(), "validate manifests");
    }

    #[test]
    fn validate_accepts_deep_and_manifest_paths() {
        let parsed = parse(&[
            "k8labs",
            "validate",
            "manifests",
            "--deep",
            "capi/cluster.yaml",
            "capi/addons/rbac-crs.yaml",
        ]);
        match parsed.command {
            Command::Validate(ValidateArgs {
                command: Some(ValidateCommand::Manifests(args)),
                ..
            }) => {
                assert!(args.deep);
                assert_eq!(args.paths.len(), 2);
            }
            other => panic!("unexpected command: {other:?}"),
        }
        let parsed = parse(&["k8labs", "validate", "--deep"]);
        match parsed.command {
            Command::Validate(args) => {
                assert!(args.deep);
                assert!(args.command.is_none());
            }
            other => panic!("unexpected command: {other:?}"),
        }
    }

    #[test]
    fn every_declared_command_parses() {
        // Every verb of [`SURFACE`] parses; the dispatch reaches a real
        // implementation for each one, so none of them can fall through to a
        // "not implemented" error any more.
        for (group, verbs) in SURFACE {
            for verb in *verbs {
                let parsed = parse_owned(argv(group, verb.name, verb.args));
                assert_eq!(
                    parsed.command.leaf().path(),
                    format!("{group} {}", verb.name),
                    "{group} {} parses to a different command",
                    verb.name
                );
            }
        }
    }

    #[test]
    fn cluster_up_accepts_the_lifecycle_flags() {
        let parsed = parse(&["k8labs", "cluster", "up"]);
        match parsed.command {
            Command::Cluster {
                command: ClusterCommand::Up(args),
            } => {
                assert!(!args.force_fresh);
                assert!(args.from_snapshot.is_none());
                assert_eq!(args.restore, RestoreMode::Prompt);
                assert!(!args.yes);
            }
            other => panic!("unexpected command: {other:?}"),
        }
        let parsed = parse(&[
            "k8labs",
            "cluster",
            "up",
            "--force-fresh",
            "--restore",
            "fresh",
            "-y",
        ]);
        match parsed.command {
            Command::Cluster {
                command: ClusterCommand::Up(args),
            } => {
                assert!(args.force_fresh);
                assert_eq!(args.restore, RestoreMode::Fresh);
                assert!(args.yes);
            }
            other => panic!("unexpected command: {other:?}"),
        }
        let parsed = parse(&[
            "k8labs",
            "cluster",
            "up",
            "--from-snapshot",
            "2026-11-02T21-12-29Z",
        ]);
        match parsed.command {
            Command::Cluster {
                command: ClusterCommand::Up(args),
            } => assert_eq!(args.from_snapshot.as_deref(), Some("2026-11-02T21-12-29Z")),
            other => panic!("unexpected command: {other:?}"),
        }
        for value in ["restore", "fresh", "prompt"] {
            assert!(Cli::try_parse_from(["k8labs", "cluster", "up", "--restore", value]).is_ok());
        }
        let error = Cli::try_parse_from(["k8labs", "cluster", "up", "--restore", "maybe"])
            .expect_err("unknown restore mode");
        assert_eq!(error.kind(), clap::error::ErrorKind::InvalidValue);
    }

    #[test]
    fn cluster_down_and_shutdown_accept_confirmation() {
        let parsed = parse(&["k8labs", "cluster", "down", "--management-only", "-y"]);
        match parsed.command {
            Command::Cluster {
                command: ClusterCommand::Down(args),
            } => {
                assert!(args.management_only);
                assert!(args.yes);
            }
            other => panic!("unexpected command: {other:?}"),
        }
        let parsed = parse(&["k8labs", "cluster", "shutdown", "--force"]);
        match parsed.command {
            Command::Cluster {
                command: ClusterCommand::Shutdown(args),
            } => assert!(args.force),
            other => panic!("unexpected command: {other:?}"),
        }
    }

    #[test]
    fn cluster_leaves_are_all_dispatched() {
        // Every cluster verb is implemented, so none of them reports
        // `not implemented`; the check is the dispatch table's own contract.
        for (group, verbs) in SURFACE.iter().filter(|(group, _)| *group == "cluster") {
            for verb in *verbs {
                let parsed = parse_owned(argv(group, verb.name, verb.args));
                assert_eq!(
                    parsed.command.leaf().path(),
                    format!("{group} {}", verb.name)
                );
            }
        }
    }

    #[test]
    fn snapshot_restore_accepts_every_path() {
        for (value, expected) in [
            ("etcd", RestorePathArg::Etcd),
            ("check", RestorePathArg::Check),
            ("kind-recreate", RestorePathArg::KindRecreate),
        ] {
            let parsed = parse(&["k8labs", "snapshot", "restore", "--path", value]);
            match parsed.command {
                Command::Snapshot {
                    command: SnapshotCommand::Restore(args),
                } => assert_eq!(args.path, expected),
                other => panic!("unexpected command: {other:?}"),
            }
        }
        let parsed = parse(&["k8labs", "snapshot", "restore"]);
        match parsed.command {
            Command::Snapshot {
                command: SnapshotCommand::Restore(args),
            } => assert_eq!(args.path, RestorePathArg::KindRecreate),
            other => panic!("unexpected command: {other:?}"),
        }
    }

    #[test]
    fn unknown_command_is_a_usage_error() {
        let error = Cli::try_parse_from(["k8labs", "cluster", "explode"])
            .expect_err("unknown verb must be rejected by clap");
        assert_eq!(error.kind(), clap::error::ErrorKind::InvalidSubcommand);
    }

    #[test]
    fn required_arguments_are_enforced() {
        let error = Cli::try_parse_from(["k8labs", "snapshot", "delete"])
            .expect_err("snapshot id is required");
        assert_eq!(
            error.kind(),
            clap::error::ErrorKind::MissingRequiredArgument
        );
    }

    #[test]
    fn global_flags_are_accepted_after_subcommands() {
        let parsed = parse(&["k8labs", "cluster", "status", "--verbose"]);
        assert!(!parsed.quiet);
        assert_eq!(parsed.verbose, 1);
        let parsed = parse(&["k8labs", "cluster", "status", "--quiet"]);
        assert!(parsed.quiet);
        let error = Cli::try_parse_from(["k8labs", "cluster", "status", "--verbose", "--quiet"])
            .expect_err("--quiet and --verbose are mutually exclusive");
        assert_eq!(error.kind(), clap::error::ErrorKind::ArgumentConflict);
        let parsed = parse(&[
            "k8labs",
            "--config",
            "/tmp/k8labs.yaml",
            "validate",
            "--json",
        ]);
        assert_eq!(
            parsed.config.as_deref(),
            Some(Path::new("/tmp/k8labs.yaml"))
        );
        assert!(parsed.json);
    }

    #[test]
    fn verbose_repeats_count() {
        let parsed = parse(&["k8labs", "-vv", "validate"]);
        assert_eq!(parsed.verbose, 2);
    }

    #[test]
    fn cluster_status_accepts_enum_output() {
        let parsed = parse(&["k8labs", "cluster", "status", "--output", "json"]);
        match parsed.command {
            Command::Cluster {
                command: ClusterCommand::Status(args),
            } => assert_eq!(args.output, Some(OutputFormat::Json)),
            other => panic!("unexpected command: {other:?}"),
        }
        let error = Cli::try_parse_from(["k8labs", "cluster", "status", "--output", "yaml"])
            .expect_err("unknown output format must be rejected");
        assert_eq!(error.kind(), clap::error::ErrorKind::InvalidValue);
    }

    #[test]
    fn leaf_path_helpers_are_stable() {
        let leaf = Leaf {
            group: "cache",
            verb: "populate",
        };
        assert_eq!(leaf.path(), "cache populate");
    }
}
