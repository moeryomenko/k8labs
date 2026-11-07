//! Fluent builders for the external tools the CLI drives.
//!
//! Each builder is a thin, pure renderer: it stores the options the caller set
//! and turns them into a [`CommandSpec`] whose argument vector is in the order
//! the tool expects global flags before the verb. `args()` can be asserted in a
//! unit test, `record()` feeds the [`MockRecorder`] to prove a whole workflow
//! sequence without the tools installed, and `run()` executes for real.
//!
//! The shapes follow what `scripts/bootstrap_management.py` and
//! `scripts/host_agent.py` invoke, including the `kubectl create --dry-run
//! -o yaml` → `kubectl apply --server-side -f -` pipeline, which
//! [`pipe_into`] wires by feeding one builder's stdout into the next one's
//! stdin.

use std::ffi::OsString;

use super::{
    execute, execute_with_retry, ExecError, ExecOptions, ExecResult, MockRecorder, RetryPolicy,
    Stdin, REDACTED,
};
use crate::error::Error;

/// Namespace arguments carry the value when they name no namespace.
fn optional_namespace(namespace: &Option<String>) -> Vec<OsString> {
    namespace
        .iter()
        .flat_map(|namespace| [OsString::from("-n"), OsString::from(namespace)])
        .collect()
}

/// `kubectl --context <ctx> [--namespace <ns>] [global flags] <verb ...>`.
#[derive(Debug, Clone, Default)]
pub struct KubectlBuilder {
    program: Option<OsString>,
    context: Option<String>,
    namespace: Option<String>,
    cache_dir: Option<String>,
    kubeconfig: Option<String>,
    args: Vec<OsString>,
    options: ExecOptions,
    retry: Option<RetryPolicy>,
    merged: bool,
}

impl KubectlBuilder {
    /// A builder for `kubectl` resolved through `PATH`.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Use the tool path from `global.tools.kubectl` instead of `PATH`.
    #[must_use]
    pub fn program(mut self, program: impl Into<OsString>) -> Self {
        self.program = Some(program.into());
        self
    }

    /// `--context`.
    #[must_use]
    pub fn context(mut self, context: impl Into<String>) -> Self {
        self.context = Some(context.into());
        self
    }

    /// `-n`.
    #[must_use]
    pub fn namespace(mut self, namespace: impl Into<String>) -> Self {
        self.namespace = Some(namespace.into());
        self
    }

    /// `--cache-dir`, isolating discovery state between clusters.
    #[must_use]
    pub fn cache_dir(mut self, cache_dir: impl Into<String>) -> Self {
        self.cache_dir = Some(cache_dir.into());
        self
    }

    /// `--kubeconfig`, for the exported workload admin kubeconfig.
    #[must_use]
    pub fn kubeconfig(mut self, kubeconfig: impl Into<String>) -> Self {
        self.kubeconfig = Some(kubeconfig.into());
        self
    }

    /// The verb and its positional arguments, appended after the global flags.
    #[must_use]
    pub fn command(mut self, args: impl IntoIterator<Item = impl Into<OsString>>) -> Self {
        self.args = args.into_iter().map(Into::into).collect();
        self
    }

    /// Replace the execution options.
    #[must_use]
    pub fn options(mut self, options: ExecOptions) -> Self {
        self.options = options;
        self
    }

    /// Kill the invocation after `timeout`.
    #[must_use]
    pub fn timeout(mut self, timeout: std::time::Duration) -> Self {
        self.options.timeout = Some(timeout);
        self
    }

    /// Capture stderr in `K8LABS_LOG_DIR`; see [`super::STDERR_LOG`].
    #[must_use]
    pub fn stderr_log_dir(mut self, directory: impl Into<OsString>) -> Self {
        self.options
            .env
            .insert(OsString::from("K8LABS_LOG_DIR"), directory.into());
        self
    }

    /// Set one environment variable for the invocation.
    #[must_use]
    pub fn env(mut self, key: impl Into<OsString>, value: impl Into<OsString>) -> Self {
        self.options.env.insert(key.into(), value.into());
        self
    }

    /// Write `text` to standard input, the `-f -` form.
    #[must_use]
    pub fn stdin(mut self, text: impl Into<String>) -> Self {
        self.options.stdin = Stdin::Text(text.into());
        self
    }

    /// Feed the invocation from a manifest file.
    #[must_use]
    pub fn manifest_file(mut self, path: impl Into<std::path::PathBuf>) -> Self {
        self.options.stdin = Stdin::File(path.into());
        self
    }

    /// Retry transient failures with `policy`.
    #[must_use]
    pub fn retry(mut self, policy: RetryPolicy) -> Self {
        self.retry = Some(policy);
        self
    }

    /// `kubectl create <args> --dry-run=client -o yaml`, whose stdout is a
    /// manifest the apply builder consumes.
    #[must_use]
    pub fn create_dry_run(self, args: impl IntoIterator<Item = impl Into<OsString>>) -> Self {
        self.command(
            [OsString::from("create")]
                .into_iter()
                .chain(args.into_iter().map(Into::into))
                .chain([
                    OsString::from("--dry-run=client"),
                    OsString::from("-o"),
                    OsString::from("yaml"),
                ]),
        )
    }

    /// `apply --server-side -f -`, reading the manifest from stdin.
    #[must_use]
    pub fn apply_server_side_stdin(self) -> Self {
        self.command(["apply", "--server-side", "-f", "-"])
    }

    /// `apply --server-side --force-conflicts -f <path>`.
    #[must_use]
    pub fn apply_server_side_file(self, path: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("apply"),
            OsString::from("--server-side"),
            OsString::from("--force-conflicts"),
            OsString::from("-f"),
            path.into(),
        ])
    }

    /// `apply --server-side --force-conflicts -k <path>`.
    #[must_use]
    pub fn apply_server_side_kustomize(self, path: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("apply"),
            OsString::from("--server-side"),
            OsString::from("--force-conflicts"),
            OsString::from("-k"),
            path.into(),
        ])
    }

    /// The same invocation with stdout and stderr merged onto standard out.
    ///
    /// A kubectl command configured with `K8LABS_LOG_DIR` writes its stderr to
    /// that file. `status_of` needs stderr (the `-o name` value) on stdout, so
    /// it switches the log off and merges the streams.
    #[must_use]
    pub fn with_merged_streams(mut self) -> Self {
        self.options.env.remove(&OsString::from("K8LABS_LOG_DIR"));
        self.merged = true;
        self
    }

    /// Run and return trimmed standard output, or `None` when the command
    /// exits non-zero.
    ///
    /// This is the read-only counterpart of `run()`: it swallows a failure
    /// whose stderr a caller treats as "not found" instead of failing.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] only when the command could not run at all.
    pub async fn status_of(&self) -> Result<Option<String>, Error> {
        let builder = self.clone().with_merged_streams();
        match builder.run().await {
            Ok(result) => {
                let text = result.stdout_trimmed().to_string();
                Ok(if text.is_empty() { None } else { Some(text) })
            }
            Err(Error::Exec(ExecError::Exit { .. })) => Ok(None),
            Err(error) => Err(error),
        }
    }

    /// The rendered invocation.
    #[must_use]
    pub fn spec(&self) -> super::CommandSpec {
        let mut args = Vec::new();
        if let Some(context) = &self.context {
            args.push(OsString::from("--context"));
            args.push(OsString::from(context));
        }
        args.extend(optional_namespace(&self.namespace));
        if let Some(cache_dir) = &self.cache_dir {
            args.push(OsString::from("--cache-dir"));
            args.push(OsString::from(cache_dir));
        }
        if let Some(kubeconfig) = &self.kubeconfig {
            args.push(OsString::from("--kubeconfig"));
            args.push(OsString::from(kubeconfig));
        }
        args.extend(self.args.iter().cloned());
        super::CommandSpec::new(
            self.program
                .clone()
                .unwrap_or_else(|| OsString::from("kubectl")),
            args,
        )
    }

    /// The exact argument vector, excluding the program.
    #[must_use]
    pub fn args(&self) -> Vec<String> {
        self.spec()
            .args
            .iter()
            .map(|arg| arg.to_string_lossy().into_owned())
            .collect()
    }

    /// Record the invocation instead of running it.
    pub fn record(&self, recorder: &mut MockRecorder) {
        record(recorder, &self.spec(), &self.effective_options())
    }

    /// The options this invocation runs with.
    #[must_use]
    pub fn effective_options(&self) -> ExecOptions {
        self.options.clone().into_spec(self.spec())
    }

    /// Run the invocation, honouring a configured retry policy.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] wrapping the [`ExecError`].
    pub async fn run(&self) -> Result<ExecResult, Error> {
        let spec = self.spec();
        let options = self.options.clone().into_spec(spec.clone());
        match &self.retry {
            Some(policy) => execute_with_retry(&spec, &options, policy)
                .await
                .map_err(wrap),
            None => execute_spec_run(&spec, &options).await,
        }
    }
}

/// `podman <args>`, for inspecting the Kind network and running the query
/// container.
#[derive(Debug, Clone, Default)]
pub struct PodmanBuilder {
    program: Option<OsString>,
    args: Vec<OsString>,
    options: ExecOptions,
}

impl PodmanBuilder {
    /// A builder for `podman` resolved through `PATH`.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Use the configured tool path.
    #[must_use]
    pub fn program(mut self, program: impl Into<OsString>) -> Self {
        self.program = Some(program.into());
        self
    }

    /// The verb and its arguments.
    #[must_use]
    pub fn command(mut self, args: impl IntoIterator<Item = impl Into<OsString>>) -> Self {
        self.args = args.into_iter().map(Into::into).collect();
        self
    }

    /// Replace the execution options.
    #[must_use]
    pub fn options(mut self, options: ExecOptions) -> Self {
        self.options = options;
        self
    }

    /// `exec <container> <args>`, as used to read a Kind node's `/etc/hosts`.
    #[must_use]
    pub fn exec(
        self,
        container: impl Into<OsString>,
        args: impl IntoIterator<Item = impl Into<OsString>>,
    ) -> Self {
        self.command(
            [OsString::from("exec"), container.into()]
                .into_iter()
                .chain(args.into_iter().map(Into::into)),
        )
    }

    /// `network inspect <name>`.
    #[must_use]
    pub fn network_inspect(self, name: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("network"),
            OsString::from("inspect"),
            name.into(),
        ])
    }

    /// The rendered invocation.
    #[must_use]
    pub fn spec(&self) -> super::CommandSpec {
        super::CommandSpec::new(
            self.program
                .clone()
                .unwrap_or_else(|| OsString::from("podman")),
            self.args.iter().cloned(),
        )
    }

    /// The exact argument vector, excluding the program.
    #[must_use]
    pub fn args(&self) -> Vec<String> {
        self.args
            .iter()
            .map(|arg| arg.to_string_lossy().into_owned())
            .collect()
    }

    /// Record the invocation instead of running it.
    pub fn record(&self, recorder: &mut MockRecorder) {
        record(
            recorder,
            &self.spec(),
            &self.options.clone().into_spec(self.spec()),
        )
    }

    /// Run the invocation.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] wrapping the [`ExecError`].
    pub async fn run(&self) -> Result<ExecResult, Error> {
        execute_spec_run(&self.spec(), &self.options.clone().into_spec(self.spec())).await
    }
}

/// `kind <args>`, for creating, deleting, and exporting the management plane.
#[derive(Debug, Clone, Default)]
pub struct KindBuilder {
    program: Option<OsString>,
    args: Vec<OsString>,
    options: ExecOptions,
}

impl KindBuilder {
    /// A builder for `kind` resolved through `PATH`.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Use the configured tool path.
    #[must_use]
    pub fn program(mut self, program: impl Into<OsString>) -> Self {
        self.program = Some(program.into());
        self
    }

    /// The verb and its arguments.
    #[must_use]
    pub fn command(mut self, args: impl IntoIterator<Item = impl Into<OsString>>) -> Self {
        self.args = args.into_iter().map(Into::into).collect();
        self
    }

    /// Replace the execution options.
    #[must_use]
    pub fn options(mut self, options: ExecOptions) -> Self {
        self.options = options;
        self
    }

    /// Kill the invocation after `timeout`.
    #[must_use]
    pub fn timeout(mut self, timeout: std::time::Duration) -> Self {
        self.options.timeout = Some(timeout);
        self
    }

    /// `create cluster --name <name> --config <config>`.
    #[must_use]
    pub fn create_cluster(self, name: impl Into<OsString>, config: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("create"),
            OsString::from("cluster"),
            OsString::from("--name"),
            name.into(),
            OsString::from("--config"),
            config.into(),
        ])
    }

    /// `delete cluster --name <name>`.
    #[must_use]
    pub fn delete_cluster(self, name: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("delete"),
            OsString::from("cluster"),
            OsString::from("--name"),
            name.into(),
        ])
    }

    /// `export kubeconfig --name <name>`.
    #[must_use]
    pub fn export_kubeconfig(self, name: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("export"),
            OsString::from("kubeconfig"),
            OsString::from("--name"),
            name.into(),
        ])
    }

    /// `get clusters`.
    #[must_use]
    pub fn get_clusters(self) -> Self {
        self.command(["get", "clusters"])
    }

    /// The rendered invocation.
    #[must_use]
    pub fn spec(&self) -> super::CommandSpec {
        super::CommandSpec::new(
            self.program
                .clone()
                .unwrap_or_else(|| OsString::from("kind")),
            self.args.iter().cloned(),
        )
    }

    /// The exact argument vector, excluding the program.
    #[must_use]
    pub fn args(&self) -> Vec<String> {
        self.args
            .iter()
            .map(|arg| arg.to_string_lossy().into_owned())
            .collect()
    }

    /// Record the invocation instead of running it.
    pub fn record(&self, recorder: &mut MockRecorder) {
        record(
            recorder,
            &self.spec(),
            &self.options.clone().into_spec(self.spec()),
        )
    }

    /// Run the invocation.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] wrapping the [`ExecError`].
    pub async fn run(&self) -> Result<ExecResult, Error> {
        execute_spec_run(&self.spec(), &self.options.clone().into_spec(self.spec())).await
    }
}

/// `systemctl [--user] <verb> <unit>`.
///
/// The HostAgent and registry run as unprivileged user units, so `--user` is
/// the default and `system()` is the explicit escape hatch.
#[derive(Debug, Clone)]
pub struct SystemctlBuilder {
    program: Option<OsString>,
    user: bool,
    args: Vec<OsString>,
    options: ExecOptions,
}

impl Default for SystemctlBuilder {
    fn default() -> Self {
        Self {
            program: None,
            user: true,
            args: Vec::new(),
            options: ExecOptions::default(),
        }
    }
}

impl SystemctlBuilder {
    /// A builder for `systemctl --user` resolved through `PATH`.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Use the configured tool path.
    #[must_use]
    pub fn program(mut self, program: impl Into<OsString>) -> Self {
        self.program = Some(program.into());
        self
    }

    /// Target the system manager instead of the user manager.
    #[must_use]
    pub fn system_scope(mut self) -> Self {
        self.user = false;
        self
    }

    /// The verb followed by the unit and any extra arguments.
    #[must_use]
    pub fn command(mut self, args: impl IntoIterator<Item = impl Into<OsString>>) -> Self {
        self.args = args.into_iter().map(Into::into).collect();
        self
    }

    /// Replace the execution options.
    #[must_use]
    pub fn options(mut self, options: ExecOptions) -> Self {
        self.options = options;
        self
    }

    /// `daemon-reload`.
    #[must_use]
    pub fn daemon_reload(self) -> Self {
        self.command(["daemon-reload"])
    }

    /// `reload-or-restart <unit>`.
    #[must_use]
    pub fn reload_or_restart(self, unit: impl Into<OsString>) -> Self {
        self.command([OsString::from("reload-or-restart"), unit.into()])
    }

    /// `is-active --quiet <unit>`.
    #[must_use]
    pub fn is_active(self, unit: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("is-active"),
            OsString::from("--quiet"),
            unit.into(),
        ])
    }

    /// The rendered invocation.
    #[must_use]
    pub fn spec(&self) -> super::CommandSpec {
        let mut args = Vec::new();
        if self.user {
            args.push(OsString::from("--user"));
        }
        args.extend(self.args.iter().cloned());
        super::CommandSpec::new(
            self.program
                .clone()
                .unwrap_or_else(|| OsString::from("systemctl")),
            args,
        )
    }

    /// The exact argument vector, excluding the program.
    #[must_use]
    pub fn args(&self) -> Vec<String> {
        self.spec()
            .args
            .iter()
            .map(|arg| arg.to_string_lossy().into_owned())
            .collect()
    }

    /// Record the invocation instead of running it.
    pub fn record(&self, recorder: &mut MockRecorder) {
        record(
            recorder,
            &self.spec(),
            &self.options.clone().into_spec(self.spec()),
        )
    }

    /// Run the invocation.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] wrapping the [`ExecError`].
    pub async fn run(&self) -> Result<ExecResult, Error> {
        execute_spec_run(&self.spec(), &self.options.clone().into_spec(self.spec())).await
    }
}

/// `etcdctl --endpoints <urls> [--cacert ...] <verb ...>`.
///
/// The Kind control-plane runs etcd inside the node container, so the
/// endpoints point at the loopback client port with the node's embedded
/// certificates mounted from `/etc/kubernetes/pki/etcd`.
#[derive(Debug, Clone, Default)]
pub struct EtcdctlBuilder {
    program: Option<OsString>,
    endpoints: Vec<String>,
    cacert: Option<String>,
    cert: Option<String>,
    key: Option<String>,
    args: Vec<OsString>,
    options: ExecOptions,
}

impl EtcdctlBuilder {
    /// A builder for `etcdctl` resolved through `PATH`.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Use the configured tool path.
    #[must_use]
    pub fn program(mut self, program: impl Into<OsString>) -> Self {
        self.program = Some(program.into());
        self
    }

    /// `--endpoints`, as one comma-joined value.
    #[must_use]
    pub fn endpoints(mut self, endpoints: impl IntoIterator<Item = impl Into<String>>) -> Self {
        self.endpoints = endpoints.into_iter().map(Into::into).collect();
        self
    }

    /// `--cacert`.
    #[must_use]
    pub fn cacert(mut self, path: impl Into<String>) -> Self {
        self.cacert = Some(path.into());
        self
    }

    /// `--cert`.
    #[must_use]
    pub fn cert(mut self, path: impl Into<String>) -> Self {
        self.cert = Some(path.into());
        self
    }

    /// `--key`; the key path is registered as a secret so it never appears in
    /// a log line.
    #[must_use]
    pub fn key(mut self, path: impl Into<String>) -> Self {
        self.key = Some(path.into());
        self
    }

    /// The verb and its arguments.
    #[must_use]
    pub fn command(mut self, args: impl IntoIterator<Item = impl Into<OsString>>) -> Self {
        self.args = args.into_iter().map(Into::into).collect();
        self
    }

    /// Replace the execution options.
    #[must_use]
    pub fn options(mut self, options: ExecOptions) -> Self {
        self.options = options;
        self
    }

    /// Kill the invocation after `timeout`.
    #[must_use]
    pub fn timeout(mut self, timeout: std::time::Duration) -> Self {
        self.options.timeout = Some(timeout);
        self
    }

    /// `snapshot save <path>`.
    #[must_use]
    pub fn snapshot_save(self, path: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("snapshot"),
            OsString::from("save"),
            path.into(),
        ])
    }

    /// `snapshot restore <path> --data-dir <dir>`.
    #[must_use]
    pub fn snapshot_restore(
        self,
        path: impl Into<OsString>,
        data_dir: impl Into<OsString>,
    ) -> Self {
        self.command([
            OsString::from("snapshot"),
            OsString::from("restore"),
            path.into(),
            OsString::from("--data-dir"),
            data_dir.into(),
        ])
    }

    /// `snapshot status <path>`.
    #[must_use]
    pub fn snapshot_status(self, path: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("snapshot"),
            OsString::from("status"),
            path.into(),
        ])
    }

    /// The rendered invocation.
    #[must_use]
    pub fn spec(&self) -> super::CommandSpec {
        let mut args = Vec::new();
        if !self.endpoints.is_empty() {
            args.push(OsString::from("--endpoints"));
            args.push(OsString::from(self.endpoints.join(",")));
        }
        for (flag, value) in [
            ("--cacert", &self.cacert),
            ("--cert", &self.cert),
            ("--key", &self.key),
        ] {
            if let Some(value) = value {
                args.push(OsString::from(flag));
                args.push(OsString::from(value));
            }
        }
        args.extend(self.args.iter().cloned());
        let spec = super::CommandSpec::new(
            self.program
                .clone()
                .unwrap_or_else(|| OsString::from("etcdctl")),
            args,
        );
        match &self.key {
            Some(key) => spec.with_secrets([key.clone()]),
            None => spec,
        }
    }

    /// The exact argument vector, excluding the program.
    #[must_use]
    pub fn args(&self) -> Vec<String> {
        self.spec()
            .args
            .iter()
            .map(|arg| arg.to_string_lossy().into_owned())
            .collect()
    }

    /// Record the invocation instead of running it.
    pub fn record(&self, recorder: &mut MockRecorder) {
        record(
            recorder,
            &self.spec(),
            &self.options.clone().into_spec(self.spec()),
        )
    }

    /// Run the invocation.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] wrapping the [`ExecError`].
    pub async fn run(&self) -> Result<ExecResult, Error> {
        execute_spec_run(&self.spec(), &self.options.clone().into_spec(self.spec())).await
    }
}

/// `ip [-n <netns>] <object> <verb> ...`, for bridge and address management.
#[derive(Debug, Clone, Default)]
pub struct IpBuilder {
    program: Option<OsString>,
    netns: Option<String>,
    args: Vec<OsString>,
    options: ExecOptions,
}

impl IpBuilder {
    /// A builder for `ip` resolved through `PATH`.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Use the configured tool path.
    #[must_use]
    pub fn program(mut self, program: impl Into<OsString>) -> Self {
        self.program = Some(program.into());
        self
    }

    /// `-n <netns>`, targeting a container network namespace.
    #[must_use]
    pub fn netns(mut self, netns: impl Into<String>) -> Self {
        self.netns = Some(netns.into());
        self
    }

    /// The object, verb, and their arguments.
    #[must_use]
    pub fn command(mut self, args: impl IntoIterator<Item = impl Into<OsString>>) -> Self {
        self.args = args.into_iter().map(Into::into).collect();
        self
    }

    /// Replace the execution options.
    #[must_use]
    pub fn options(mut self, options: ExecOptions) -> Self {
        self.options = options;
        self
    }

    /// `link show <device>`.
    #[must_use]
    pub fn link_show(self, device: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("link"),
            OsString::from("show"),
            device.into(),
        ])
    }

    /// `link set <device> up`.
    #[must_use]
    pub fn link_up(self, device: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("link"),
            OsString::from("set"),
            device.into(),
            OsString::from("up"),
        ])
    }

    /// `addr add <cidr> dev <device>`.
    #[must_use]
    pub fn addr_add(self, cidr: impl Into<OsString>, device: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("addr"),
            OsString::from("add"),
            cidr.into(),
            OsString::from("dev"),
            device.into(),
        ])
    }

    /// The rendered invocation.
    #[must_use]
    pub fn spec(&self) -> super::CommandSpec {
        let mut args = Vec::new();
        if let Some(netns) = &self.netns {
            args.push(OsString::from("-n"));
            args.push(OsString::from(netns));
        }
        args.extend(self.args.iter().cloned());
        super::CommandSpec::new(
            self.program.clone().unwrap_or_else(|| OsString::from("ip")),
            args,
        )
    }

    /// The exact argument vector, excluding the program.
    #[must_use]
    pub fn args(&self) -> Vec<String> {
        self.spec()
            .args
            .iter()
            .map(|arg| arg.to_string_lossy().into_owned())
            .collect()
    }

    /// Record the invocation instead of running it.
    pub fn record(&self, recorder: &mut MockRecorder) {
        record(
            recorder,
            &self.spec(),
            &self.options.clone().into_spec(self.spec()),
        )
    }

    /// Run the invocation.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] wrapping the [`ExecError`].
    pub async fn run(&self) -> Result<ExecResult, Error> {
        execute_spec_run(&self.spec(), &self.options.clone().into_spec(self.spec())).await
    }
}

/// `openssl <verb> ...`.
///
/// A passphrase, a private key, or any value containing `PRIVATE KEY` is
/// registered as a secret, so neither the debug log line nor an error message
/// can leak key material.
#[derive(Debug, Clone, Default)]
pub struct OpensslBuilder {
    program: Option<OsString>,
    args: Vec<OsString>,
    options: ExecOptions,
}

impl OpensslBuilder {
    /// A builder for `openssl` resolved through `PATH`.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Use the configured tool path.
    #[must_use]
    pub fn program(mut self, program: impl Into<OsString>) -> Self {
        self.program = Some(program.into());
        self
    }

    /// The verb and its arguments.
    #[must_use]
    pub fn command(mut self, args: impl IntoIterator<Item = impl Into<OsString>>) -> Self {
        self.args = args.into_iter().map(Into::into).collect();
        self
    }

    /// Replace the execution options.
    #[must_use]
    pub fn options(mut self, options: ExecOptions) -> Self {
        self.options = options;
        self
    }

    /// Register an additional secret such as a passphrase.
    #[must_use]
    pub fn secret(mut self, secret: impl Into<String>) -> Self {
        let secret = secret.into();
        if !secret.is_empty() && !self.options.secrets.contains(&secret) {
            self.options.secrets.push(secret);
        }
        self
    }

    /// `genrsa -out <path> <bits>`.
    #[must_use]
    pub fn genrsa(self, path: impl Into<OsString>, bits: u32) -> Self {
        self.command([
            OsString::from("genrsa"),
            OsString::from("-out"),
            path.into(),
            OsString::from(bits.to_string()),
        ])
    }

    /// `req -new -key <key> -subj <subject> -out <csr>`.
    #[must_use]
    pub fn req_new(
        self,
        key: impl Into<OsString>,
        subject: impl Into<OsString>,
        out: impl Into<OsString>,
    ) -> Self {
        self.command([
            OsString::from("req"),
            OsString::from("-new"),
            OsString::from("-key"),
            key.into(),
            OsString::from("-subj"),
            subject.into(),
            OsString::from("-out"),
            out.into(),
        ])
    }

    /// `x509 -req -in <csr> -CA <ca> -CAkey <ca_key> -CAcreateserial -out
    /// <cert> -days <days> -sha256 -extfile <ext>`.
    #[must_use]
    pub fn x509_sign(
        self,
        csr: impl Into<OsString>,
        ca: impl Into<OsString>,
        ca_key: impl Into<OsString>,
        out: impl Into<OsString>,
        days: u32,
        extensions: impl Into<OsString>,
    ) -> Self {
        self.command([
            OsString::from("x509"),
            OsString::from("-req"),
            OsString::from("-in"),
            csr.into(),
            OsString::from("-CA"),
            ca.into(),
            OsString::from("-CAkey"),
            ca_key.into(),
            OsString::from("-CAcreateserial"),
            OsString::from("-out"),
            out.into(),
            OsString::from("-days"),
            OsString::from(days.to_string()),
            OsString::from("-sha256"),
            OsString::from("-extfile"),
            extensions.into(),
        ])
    }

    /// `x509 -in <cert> -noout -ext subjectAltName`, whose output the caller
    /// inspects to confirm a certificate carries the expected SANs.
    #[must_use]
    pub fn x509_show_san(self, certificate: impl Into<OsString>) -> Self {
        self.command([
            OsString::from("x509"),
            OsString::from("-in"),
            certificate.into(),
            OsString::from("-noout"),
            OsString::from("-ext"),
            OsString::from("subjectAltName"),
        ])
    }

    /// The rendered invocation.
    #[must_use]
    pub fn spec(&self) -> super::CommandSpec {
        let mut spec = super::CommandSpec::new(
            self.program
                .clone()
                .unwrap_or_else(|| OsString::from("openssl")),
            self.args.iter().cloned(),
        );
        for (index, arg) in self.args.iter().enumerate() {
            let text = arg.to_string_lossy().into_owned();
            let after_passin = index > 0 && self.args[index - 1] == "-passin";
            if after_passin
                || text.contains("PRIVATE KEY")
                || text.contains("-----BEGIN")
                || text == REDACTED
            {
                spec.add_secret(text);
            }
        }
        spec
    }

    /// The exact argument vector, excluding the program.
    #[must_use]
    pub fn args(&self) -> Vec<String> {
        self.spec()
            .args
            .iter()
            .map(|arg| arg.to_string_lossy().into_owned())
            .collect()
    }

    /// Record the invocation instead of running it.
    pub fn record(&self, recorder: &mut MockRecorder) {
        record(recorder, &self.spec(), &self.effective_options())
    }

    /// The options this invocation runs with.
    #[must_use]
    pub fn effective_options(&self) -> ExecOptions {
        self.options.clone().into_spec(self.spec())
    }

    /// Run the invocation.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] wrapping the [`ExecError`].
    pub async fn run(&self) -> Result<ExecResult, Error> {
        execute_spec_run(&self.spec(), &self.effective_options()).await
    }
}

/// Feed `producer`'s standard output into `consumer`'s standard input and run
/// the consumer.
///
/// This is the `kubectl create … -o yaml | kubectl apply --server-side -f -`
/// form. The producer runs first; a producer failure is returned as-is and the
/// consumer never starts.
///
/// # Errors
///
/// Returns [`Error::Exec`] for either failure.
pub async fn pipe_into(
    producer: impl std::future::Future<Output = Result<ExecResult, Error>>,
    consumer_spec: &super::CommandSpec,
    consumer_options: &ExecOptions,
) -> Result<ExecResult, Error> {
    let produced = producer.await?;
    let options = consumer_options.clone().with_stdin(produced.stdout);
    execute_spec_run(consumer_spec, &options).await
}

/// Record one invocation in the mock recorder.
pub(super) fn record(
    recorder: &mut MockRecorder,
    spec: &super::CommandSpec,
    options: &ExecOptions,
) {
    recorder.record(spec, options);
}

/// Wrap an [`ExecError`] so the caller sees it through the shared error type.
fn wrap(error: ExecError) -> Error {
    Error::from(error)
}

/// Run a spec and wrap its failure.
async fn execute_spec_run(
    spec: &super::CommandSpec,
    options: &ExecOptions,
) -> Result<ExecResult, Error> {
    execute(spec.program.clone(), spec.args.clone(), options)
        .await
        .map_err(wrap)
}
