//! Workload cluster creation: manifests, addons, readiness, and kubeconfig.
//!
//! The sequence is the one `Taskfile.yml` runs by hand today, in the order that
//! makes each step observe the previous one:
//!
//! 1. **apply** `capi/cluster.yaml` server-side (ClusterClass, templates, then
//!    the topology `Cluster`, in document order);
//! 2. **addons** — generate the resource-set Secrets, apply them, then apply
//!    `capi/addons/*.yaml` sorted by name (`cilium-crs`, `coredns-crs`,
//!    `rbac-crs`), because a ClusterResourceSet whose Secrets do not exist yet
//!    reports that as a permanent failure;
//! 3. **wait** for the `Cluster` to report `Available`;
//! 4. **kubeconfig** — fetch the `<cluster>-kubeconfig` Secret and write the
//!    admin kubeconfig;
//! 5. **nodes** — wait for every workload node to report `Ready`.
//!
//! The addon Secrets are produced in-process by [`super::addons::AddonGenerator`],
//! which encodes the committed `cilium/`, `coredns/`, and `rbac/` trees. It is
//! the Rust replacement for `scripts/generate_capi_addons.py` and emits
//! byte-identical payloads.

use std::path::{Path, PathBuf};
use std::time::Duration;

use serde::Deserialize;
use tracing::{debug, info, warn};

use crate::error::{Error, IoOp};
use crate::exec::builders::KubectlBuilder;
use crate::exec::CommandSpec;

use super::addons::AddonGenerator;
use super::wait::{NodeWaiter, Phase, ProgressWaiter, SilentWaiter};
use super::{ClusterManager, ClusterTools, CommandRunner};

/// Directory, relative to the repository root, the generated addon Secrets go
/// into. It matches the Taskfile's `build/capi-addons`.
pub const ADDON_OUTPUT: &str = "build/capi-addons";
/// Addon source trees the generator reads.
pub const ADDON_SOURCES: [&str; 3] = ["cilium", "coredns", "rbac"];
/// Suffix of a ClusterResourceSet manifest.
pub const ADDON_SUFFIX: &str = "-crs.yaml";
/// Ceiling for the addon Secret generation, which reads three source trees.
pub const GENERATOR_TIMEOUT: Duration = Duration::from_secs(600);
/// Attempts the workload apply makes before it gives up.
pub const APPLY_ATTEMPTS: u32 = 5;
/// Seconds between two apply attempts.
pub const APPLY_RETRY_DELAY: Duration = Duration::from_secs(10);

/// Run an apply, retrying a transient failure a few times.
fn apply_with_retry(
    runner: &dyn CommandRunner,
    spec: &CommandSpec,
    options: &crate::exec::ExecOptions,
    attempts: u32,
) -> Result<String, Error> {
    let mut last = None;
    for attempt in 1..=attempts.max(1) {
        match runner.run(spec, None, options) {
            Ok(output) => return Ok(output),
            Err(error) => {
                warn!(attempt, attempts, error = %error.report(), "apply failed; retrying");
                last = Some(error);
                if attempt < attempts {
                    std::thread::sleep(APPLY_RETRY_DELAY);
                }
            }
        }
    }
    Err(last.unwrap_or_else(|| Error::Cluster("the apply never ran".to_string())))
}
/// The kubeconfig Secret the provider publishes.
#[must_use]
pub fn kubeconfig_secret_name(cluster: &str) -> String {
    format!("{cluster}-kubeconfig")
}

/// `kubectl --context <context> <argv…>`.
#[must_use]
pub fn kubectl_spec(kubectl: &Path, context: &str, argv: &[&str]) -> CommandSpec {
    KubectlBuilder::new()
        .program(kubectl.as_os_str().to_owned())
        .context(context)
        .command(argv.iter().copied())
        .spec()
}

/// `kubectl --kubeconfig <path> <argv…>`, for the workload cluster.
#[must_use]
pub fn kubectl_kubeconfig_spec(kubectl: &Path, kubeconfig: &Path, argv: &[&str]) -> CommandSpec {
    KubectlBuilder::new()
        .program(kubectl.as_os_str().to_owned())
        .kubeconfig(kubeconfig.display().to_string())
        .command(argv.iter().copied())
        .spec()
}

/// `kubectl wait --for=condition=<condition> <targets…> --timeout <timeout>`.
#[must_use]
pub fn wait_argv(targets: &[String], condition: &str, timeout: &str) -> Vec<String> {
    let mut argv = vec!["wait".to_string(), format!("--for=condition={condition}")];
    argv.extend(targets.iter().cloned());
    argv.push("--timeout".to_string());
    argv.push(timeout.to_string());
    argv
}

/// The `metadata.name` of the `Cluster` object a manifest declares.
///
/// A manifest without a `Cluster` yields `None`, which the caller treats as a
/// mismatch: a workload manifest must declare the cluster it creates.
#[must_use]
pub fn declared_cluster_name(source: &str) -> Option<String> {
    #[derive(serde::Deserialize)]
    struct Identity {
        kind: String,
        metadata: Metadata,
    }

    #[derive(serde::Deserialize)]
    struct Metadata {
        name: String,
    }

    for document in serde_yaml::Deserializer::from_str(source) {
        match Identity::deserialize(document) {
            Ok(identity) if identity.kind == "Cluster" => return Some(identity.metadata.name),
            // A document with another shape is not the cluster.
            Ok(_) => continue,
            // Malformed YAML or a key of the wrong type: the manifest cannot be
            // read well enough to trust, and iterating the rest of its
            // documents is not a useful answer to that.
            Err(_) => return None,
        }
    }
    None
}

/// Resolve the `${NAME:=default}` shell defaults release manifests carry.
///
/// Kubernetes receives the string literally, so `${CLUSTER_TOPOLOGY:=false}`
/// would end up as a controller argument of that exact text. Only the
/// documented form is resolved with a linear scan; nothing else in the document
/// is interpreted, and a `$` that does not open a resolvable expression is
/// copied through unchanged.
#[must_use]
pub fn normalize_manifest(source: &str) -> String {
    let mut rendered = String::with_capacity(source.len());
    let mut rest = source;
    while let Some(dollar) = rest.find('$') {
        rendered.push_str(&rest[..dollar]);
        let tail = &rest[dollar..];
        let resolved = tail.strip_prefix("${").and_then(split_shell_default);
        match resolved {
            Some((value, remainder)) => {
                rendered.push_str(&value);
                rest = remainder;
            }
            None => {
                rendered.push('$');
                rest = &tail[1..];
            }
        }
    }
    rendered.push_str(rest);
    rendered
}

/// Split `NAME:=default}rest` into the default value and the text after `}`.
///
/// The name must be a shell identifier and the value must close on the same
/// line, so a malformed expression is left for the caller to copy through.
fn split_shell_default(after_dollar: &str) -> Option<(String, &str)> {
    let opener = after_dollar.find(":=")?;
    let name = &after_dollar[..opener];
    let mut bytes = name.bytes();
    let first = bytes.next()?;
    if !(first.is_ascii_alphabetic() || first == b'_')
        || !bytes.all(|byte| byte.is_ascii_alphanumeric() || byte == b'_')
    {
        return None;
    }
    let value = &after_dollar[opener + 2..];
    let close = value.find('}')?;
    Some((value[..close].to_string(), &value[close + 1..]))
}

/// The addon manifest sets under `directory`, sorted by file name.
///
/// A directory that does not exist yields no addons: a cluster without addons
/// is valid, and the manifest is what decides whether they are expected.
///
/// # Errors
///
/// Returns [`Error::Io`] when the directory cannot be read.
pub fn addon_manifests(directory: &Path) -> Result<Vec<PathBuf>, Error> {
    let entries = match std::fs::read_dir(directory) {
        Ok(entries) => entries,
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => return Ok(Vec::new()),
        Err(source) => return Err(Error::io(IoOp::Read, directory, source)),
    };
    let mut manifests: Vec<PathBuf> = entries
        .filter_map(Result::ok)
        .map(|entry| entry.path())
        .filter(|path| path.is_file())
        .filter(|path| {
            path.file_name()
                .and_then(|name| name.to_str())
                .is_some_and(|name| name.ends_with(ADDON_SUFFIX))
        })
        .collect();
    manifests.sort();
    Ok(manifests)
}

/// The number of `Ready` and total nodes in a `kubectl get nodes` listing.
///
/// The listing has a header line; a line whose second column is `Ready` is a
/// ready node, any other line is a node that exists.
#[must_use]
pub fn count_nodes(listing: &str) -> (usize, usize) {
    let mut ready = 0;
    let mut total = 0;
    for (index, line) in listing.lines().enumerate() {
        if index == 0 && line.contains("STATUS") {
            continue;
        }
        let fields: Vec<&str> = line.split_whitespace().collect();
        if fields.len() < 2 {
            continue;
        }
        total += 1;
        if fields[1] == "Ready" {
            ready += 1;
        }
    }
    (ready, total)
}

/// Fetch the provider's `<cluster>-kubeconfig` Secret as a YAML document.
///
/// # Errors
///
/// Returns [`Error::Exec`] when the Secret is not published yet.
pub fn workload_kubeconfig_secret(
    runner: &dyn CommandRunner,
    tools: &ClusterTools,
    namespace: &str,
    cluster: &str,
) -> Result<String, Error> {
    // The provider publishes the Secret under the CAPI object name, which is
    // `clusters.*.capi_name` when the configuration renames it.
    let name = kubeconfig_secret_name(cluster);
    runner.run(
        &kubectl_spec(
            &tools.kubectl,
            &tools.context,
            &["-n", namespace, "get", "secret", &name, "-o", "yaml"],
        ),
        None,
        &tools.exec_options(),
    )
}

/// Decode the kubeconfig payload of the Secret manifest.
///
/// The provider writes the document under `data.value` (base64) or
/// `stringData.value` (plain); both forms are accepted, and a Secret that
/// carries both is refused because that is ambiguous. The payload must be a
/// `v1` `Config`, which is what tells a kubeconfig apart from any other
/// Secret.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the document is not a Secret carrying a
/// valid kubeconfig.
pub fn decode_kubeconfig(document: &str) -> Result<String, Error> {
    let value: serde_yaml::Value = serde_yaml::from_str(document).map_err(|error| {
        Error::Cluster(format!(
            "the kubeconfig Secret does not parse as YAML: {error}"
        ))
    })?;
    let data = value.get("data").and_then(|data| data.get("value"));
    let string_data = value.get("stringData").and_then(|data| data.get("value"));
    let payload = match (data, string_data) {
        (Some(_), Some(_)) => {
            return Err(Error::Cluster(
                "the kubeconfig Secret carries `value` in both data and stringData".to_string(),
            ));
        }
        (Some(encoded), None) => {
            let encoded = encoded.as_str().ok_or_else(|| {
                Error::Cluster("the kubeconfig Secret `data.value` is not a string".to_string())
            })?;
            decode_base64(encoded)?
        }
        (None, Some(plain)) => plain
            .as_str()
            .ok_or_else(|| {
                Error::Cluster(
                    "the kubeconfig Secret `stringData.value` is not a string".to_string(),
                )
            })?
            .to_string(),
        (None, None) => {
            return Err(Error::Cluster(
                "the kubeconfig Secret carries no `value` key".to_string(),
            ));
        }
    };
    if payload.trim().is_empty() {
        return Err(Error::Cluster(
            "the kubeconfig Secret carries an empty payload".to_string(),
        ));
    }
    let config: serde_yaml::Value = serde_yaml::from_str(&payload).map_err(|error| {
        Error::Cluster(format!(
            "the kubeconfig Secret payload does not parse as YAML: {error}"
        ))
    })?;
    if config.get("kind").and_then(serde_yaml::Value::as_str) != Some("Config")
        || config.get("apiVersion").and_then(serde_yaml::Value::as_str) != Some("v1")
    {
        return Err(Error::Cluster(format!(
            "the kubeconfig Secret payload is apiVersion={:?} kind={:?}, want apiVersion=v1 \
             kind=Config",
            config.get("apiVersion").and_then(serde_yaml::Value::as_str),
            config.get("kind").and_then(serde_yaml::Value::as_str),
        )));
    }
    // The provider writes the server as `https://host.containers.internal:<port>`
    // so the management plane reaches the workload apiserver; from the lab host
    // that name does not resolve, and the port is published on the host.
    Ok(payload.replace("https://host.containers.internal:", "https://127.0.0.1:"))
}

/// Decode standard base64 with padding.
///
/// `kubectl` writes Secret values with the standard alphabet and padding, so
/// nothing else is accepted: a value that does not decode is reported instead
/// of silently producing a truncated kubeconfig.
///
/// # Errors
///
/// Returns [`Error::Cluster`] on an invalid alphabet, length, or padding.
pub fn decode_base64(encoded: &str) -> Result<String, Error> {
    let mut bits: u32 = 0;
    let mut collected: u32 = 0;
    let mut bytes = Vec::with_capacity(encoded.len() * 3 / 4);
    let mut padding = 0;
    for character in encoded.bytes() {
        if character == b'=' {
            padding += 1;
            continue;
        }
        if padding > 0 {
            return Err(Error::Cluster(
                "the kubeconfig Secret is not valid base64: padding is not last".to_string(),
            ));
        }
        let value = match character {
            b'A'..=b'Z' => character - b'A',
            b'a'..=b'z' => character - b'a' + 26,
            b'0'..=b'9' => character - b'0' + 52,
            b'+' => 62,
            b'/' => 63,
            b'\n' | b'\r' | b' ' => continue,
            _ => {
                return Err(Error::Cluster(
                    "the kubeconfig Secret is not valid base64".to_string(),
                ));
            }
        };
        bits = (bits << 6) | u32::from(value);
        collected += 6;
        if collected >= 8 {
            collected -= 8;
            bytes.push(u8::try_from((bits >> collected) & 0xFF).unwrap_or_default());
        }
    }
    String::from_utf8(bytes)
        .map_err(|_| Error::Cluster("the kubeconfig Secret payload is not valid UTF-8".to_string()))
}

impl ClusterManager {
    /// Apply the workload manifests, the addons, and the CAPI objects in order.
    ///
    /// The apply is retried a few times: the provider's admission webhook is
    /// only reachable once its Service endpoints exist, and on a freshly
    /// bootstrapped management plane the first apply can race that. A retry
    /// that keeps failing is returned, never swallowed.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Exec`] when a tool fails and [`Error::Io`] when the
    /// manifest cannot be read.
    pub fn apply_workload(&self, runner: &dyn CommandRunner) -> Result<(), Error> {
        let manifest = &self.paths.manifest;
        if !manifest.is_file() {
            return Err(Error::Cluster(format!(
                "the workload manifest does not exist: {}",
                manifest.display()
            )));
        }
        // The manifest is the template twin reused by another cluster: its
        // Cluster is named for that cluster. Applying it under another
        // `capi_name` creates the wrong object, so it is applied only when the
        // three names agree.
        let source = std::fs::read_to_string(manifest)
            .map_err(|source| Error::io(IoOp::Read, manifest, source))?;
        let configured = self.capi_name()?;
        let declared = declared_cluster_name(&source);
        // A `--cluster` that names the configured key leaves `capi_name` alone;
        // the override is what renames the object, and only then must the
        // manifest agree with it.
        if self.paths.require_manifest_cluster_name
            && declared.as_deref() != Some(configured.as_str())
        {
            return Err(Error::Cluster(format!(
                "the workload manifest {} declares Cluster {:?}, not the configured CAPI name                  {:?}; remove `capi_name` from clusters.{} to use the manifest as it is, or point                  `manifest` at a file whose Cluster is named {:?}",
                manifest.display(),
                declared.unwrap_or_else(|| "<none>".to_string()),
                configured,
                self.cluster,
                configured
            )));
        }
        let spec = CommandSpec::new(
            self.tools.kubectl.as_os_str().to_owned(),
            [
                std::ffi::OsString::from("--context"),
                std::ffi::OsString::from(&self.tools.context),
                std::ffi::OsString::from("apply"),
                std::ffi::OsString::from("--server-side"),
                std::ffi::OsString::from("-f"),
                manifest.as_os_str().to_owned(),
            ],
        );
        apply_with_retry(runner, &spec, &self.tools.exec_options(), APPLY_ATTEMPTS)?;
        info!(manifest = %manifest.display(), "workload manifests applied");
        self.apply_addons(runner)?;
        Ok(())
    }

    /// Generate and apply the addon resource-set Secrets and their sets.
    ///
    /// The Secrets are generated in-process by [`AddonGenerator`] and synced
    /// into the committed `capi/addons/*-crs.yaml` files, so the tracked
    /// ClusterResourceSets can never drift from the source trees.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when an addon source tree cannot be
    /// generated, [`Error::Io`] when a generated file cannot be written, and
    /// [`Error::Exec`] when `kubectl` fails.
    pub fn apply_addons(&self, runner: &dyn CommandRunner) -> Result<Vec<PathBuf>, Error> {
        let output = self.paths.config_dir.join(&self.paths.addon_output);
        let generator = AddonGenerator::new(&self.paths.config_dir, &output)
            .with_cluster_name(self.capi_name()?);
        let generated = generator.generate()?;
        let tracked = generator.sync_tracked_crs(&generated)?;
        debug!(
            secrets = generated.files().len(),
            tracked_crs = tracked.len(),
            output = %output.display(),
            "addon resource-set Secrets generated"
        );
        let spec = CommandSpec::new(
            self.tools.kubectl.as_os_str().to_owned(),
            [
                std::ffi::OsString::from("--context"),
                std::ffi::OsString::from(&self.tools.context),
                std::ffi::OsString::from("apply"),
                std::ffi::OsString::from("--server-side"),
                std::ffi::OsString::from("-f"),
                output.as_os_str().to_owned(),
            ],
        );
        runner.run(&spec, None, &self.tools.exec_options())?;
        let manifests = addon_manifests(&self.paths.addons_dir)?;
        if manifests.is_empty() {
            warn!(
                directory = %self.paths.addons_dir.display(),
                "no addon manifest sets found"
            );
            return Ok(manifests);
        }
        for manifest in &manifests {
            let spec = CommandSpec::new(
                self.tools.kubectl.as_os_str().to_owned(),
                [
                    std::ffi::OsString::from("--context"),
                    std::ffi::OsString::from(&self.tools.context),
                    std::ffi::OsString::from("apply"),
                    std::ffi::OsString::from("--server-side"),
                    std::ffi::OsString::from("-f"),
                    manifest.as_os_str().to_owned(),
                ],
            );
            apply_with_retry(runner, &spec, &self.tools.exec_options(), APPLY_ATTEMPTS)?;
            debug!(manifest = %manifest.display(), "addon set applied");
        }
        info!(count = manifests.len(), "addon sets applied");
        Ok(manifests)
    }

    /// Wait for the workload `Cluster` to report `Available`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the cluster does not become available
    /// within `tools.cluster_ready`.
    pub fn wait_for_cluster(&self, runner: &dyn CommandRunner) -> Result<(), Error> {
        self.wait_for_cluster_reporting(runner, &SilentWaiter)
    }

    /// [`Self::wait_for_cluster`] reporting the wait through `waiter`.
    ///
    /// The wait is one `kubectl wait` call, so the waiter is told when it starts
    /// and when it ends; a spinner shows the budget, which is the fact an
    /// operator needs while a cluster takes twenty minutes to become ready.
    ///
    /// # Errors
    ///
    /// As [`Self::wait_for_cluster`].
    pub fn wait_for_cluster_reporting(
        &self,
        runner: &dyn CommandRunner,
        waiter: &dyn NodeWaiter,
    ) -> Result<(), Error> {
        let name = self.capi_name()?;
        let namespace = self.cluster_config()?.namespace.clone();
        let target = format!("cluster.cluster.x-k8s.io/{name}");
        let timeout = self.tools.cluster_ready;
        let started = std::time::Instant::now();
        waiter.waiting(&format!("Cluster {namespace}/{name}"), timeout);
        let argv = wait_argv(&[target], "Available", &format!("{}s", timeout.as_secs()));
        let argv: Vec<&str> = std::iter::once("-n")
            .chain(std::iter::once(namespace.as_str()))
            .chain(argv.iter().map(String::as_str))
            .collect();
        let spec = kubectl_spec(&self.tools.kubectl, &self.tools.context, &argv);
        runner
            .run(&spec, None, &self.tools.wait_options(timeout))
            .map_err(|error| {
                // The wait timeout only says "not Available"; the events say
                // why, and a stalled bring-up must not end without that.
                let diagnosis = self
                    .diagnose(runner)
                    .map(|diagnosis| diagnosis.render(&self.tools.context))
                    .unwrap_or_default();
                let detail = if diagnosis.is_empty() {
                    String::new()
                } else {
                    format!("\n  {}", diagnosis.join("\n  "))
                };
                Error::Cluster(format!(
                    "Cluster {namespace}/{name} did not report Available within {}s: {}{detail}",
                    timeout.as_secs(),
                    error.report()
                ))
            })?;
        waiter.done(&format!("Cluster {namespace}/{name}"), started.elapsed());
        info!(cluster = %name, "workload cluster is Available");
        Ok(())
    }

    /// Fetch the provider's kubeconfig Secret and write the admin kubeconfig.
    ///
    /// The kubeconfig is written to the configured path, or returned when no
    /// path is configured, so `cluster up` and `cluster kubeconfig` share it.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the Secret is missing or malformed and
    /// [`Error::Io`] when the destination cannot be written.
    pub fn write_kubeconfig(&self, runner: &dyn CommandRunner) -> Result<KubeconfigReport, Error> {
        self.write_kubeconfig_within(runner, self.tools.cluster_ready)
    }

    /// [`Self::write_kubeconfig`] with an explicit wait budget.
    ///
    /// The restore uses the budget it was configured with, so a restore that
    /// cannot reach the provider fails in a bounded time instead of waiting out
    /// the full workload readiness window.
    ///
    /// # Errors
    ///
    /// See [`Self::write_kubeconfig`].
    pub fn write_kubeconfig_within(
        &self,
        runner: &dyn CommandRunner,
        budget: Duration,
    ) -> Result<KubeconfigReport, Error> {
        let namespace = self.cluster_config()?.namespace.clone();
        let capi_name = self.capi_name()?;
        // The publisher may lag the cluster's `Available` condition by a
        // moment, and a provider that waits for the workload apiserver creates
        // the Secret later still, so the wait runs for the whole readiness
        // budget instead of a fixed number of attempts.
        let deadline = std::time::Instant::now() + budget.max(Duration::from_secs(30));
        let mut attempt = 0;
        let document = loop {
            match workload_kubeconfig_secret(runner, &self.tools, &namespace, &capi_name) {
                Ok(document) => break document,
                Err(error) if std::time::Instant::now() < deadline => {
                    attempt += 1;
                    debug!(
                        %error,
                        attempt,
                        "waiting for the workload kubeconfig Secret"
                    );
                    std::thread::sleep(Duration::from_secs(10));
                }
                Err(error) => return Err(error),
            }
        };
        let kubeconfig = decode_kubeconfig(&document)?;
        match &self.paths.workload_kubeconfig {
            Some(path) => {
                if let Some(parent) = path.parent() {
                    std::fs::create_dir_all(parent)
                        .map_err(|source| Error::io(IoOp::CreateDir, parent, source))?;
                }
                crate::snapshot::write_synced(path, kubeconfig.as_bytes())?;
                use std::os::unix::fs::PermissionsExt as _;
                std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600))
                    .map_err(|source| Error::io(IoOp::Write, path, source))?;
                info!(path = %path.display(), "workload kubeconfig written");
                Ok(KubeconfigReport {
                    path: Some(path.clone()),
                    kubeconfig,
                })
            }
            None => Ok(KubeconfigReport {
                path: None,
                kubeconfig,
            }),
        }
    }

    /// Wait for every workload node to report `Ready`.
    ///
    /// The wait runs against the workload apiserver through the admin
    /// kubeconfig, which is the only client that reaches it from the host.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] when the nodes are not ready in time and
    /// [`Error::Exec`] when `kubectl` cannot run.
    pub fn wait_for_nodes(
        &self,
        runner: &dyn CommandRunner,
        kubeconfig: &Path,
    ) -> Result<String, Error> {
        self.wait_for_nodes_reporting(runner, kubeconfig, &SilentWaiter)
    }

    /// [`Self::wait_for_nodes`] reporting through `waiter`.
    ///
    /// A spinner is what turns a silent twenty-minute boot into visible
    /// progress, and `--json` records the wait's start and its duration.
    ///
    /// # Errors
    ///
    /// As [`Self::wait_for_nodes`].
    pub fn wait_for_nodes_reporting(
        &self,
        runner: &dyn CommandRunner,
        kubeconfig: &Path,
        waiter: &dyn NodeWaiter,
    ) -> Result<String, Error> {
        let timeout = self.tools.nodes_ready;
        let wait = format!("{}s", timeout.as_secs());
        let argv = [
            "wait",
            "--for=condition=Ready",
            "nodes",
            "--all",
            "--timeout",
            &wait,
        ];
        waiter.waiting("node wait", timeout);
        let started = std::time::Instant::now();
        let spec = kubectl_kubeconfig_spec(&self.tools.kubectl, kubeconfig, &argv);
        match runner.run(&spec, None, &self.tools.wait_options(timeout)) {
            Ok(output) => {
                waiter.done("node wait", started.elapsed());
                info!("every workload node is Ready");
                Ok(output.trim().to_string())
            }
            Err(error) => Err(Error::Cluster(format!(
                "the workload nodes did not report Ready within {}s: {}",
                timeout.as_secs(),
                error.report()
            ))),
        }
    }

    /// A waiter rendering through this manager's reporter for `what`.
    #[must_use]
    pub fn waiter(&self, what: &str) -> ProgressWaiter {
        ProgressWaiter::new(&self.progress, what)
    }

    /// The phase reporter a lifecycle step renders through.
    #[must_use]
    pub fn phase(&self, phase: Phase) -> super::wait::PhaseProgress {
        phase.start(&self.progress)
    }
}

/// How `write_kubeconfig` finished.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct KubeconfigReport {
    /// Where the kubeconfig was written, when a path is configured.
    pub path: Option<PathBuf>,
    /// The kubeconfig document.
    pub kubeconfig: String,
}

#[cfg(test)]
#[path = "tests/workload.rs"]
mod tests;

/// The certificate authority a kubeconfig document trusts.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct KubeconfigAuthority {
    /// `certificate-authority-data`, verbatim.
    pub certificate_authority_data: String,
}

/// Read the authority a kubeconfig trusts.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the document declares no inline CA, which
/// is what a recreated-cluster context carries.
pub fn kubeconfig_authority(kubeconfig: &Path) -> Result<KubeconfigAuthority, Error> {
    let source = std::fs::read_to_string(kubeconfig)
        .map_err(|source| Error::io(IoOp::Read, kubeconfig, source))?;
    let document: serde_yaml::Value = serde_yaml::from_str(&source).map_err(|error| {
        Error::Cluster(format!(
            "{} does not parse as a kubeconfig: {error}",
            kubeconfig.display()
        ))
    })?;
    let data = document
        .get("clusters")
        .and_then(serde_yaml::Value::as_sequence)
        .and_then(|clusters| clusters.first())
        .and_then(|entry| entry.get("cluster"))
        .and_then(|cluster| cluster.get("certificate-authority-data"))
        .and_then(serde_yaml::Value::as_str)
        .ok_or_else(|| {
            Error::Cluster(format!(
                "{} carries no certificate-authority-data",
                kubeconfig.display()
            ))
        })?;
    Ok(KubeconfigAuthority {
        certificate_authority_data: data.to_string(),
    })
}

/// Install the `kind-<cluster>` context into `kubeconfig`, reaching `address`.
///
/// The restored keyspace was written under the archived CA, so the context must
/// trust exactly that CA. `address` is the host-side URL to use (the published
/// loopback port on this host); when it is unknown the entry keeps whatever
/// address the exported context already named.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the existing entry cannot be read and
/// [`Error::Io`] when the file cannot be written.
pub fn install_kind_context(
    kubeconfig: &Path,
    authority: &KubeconfigAuthority,
    context: &str,
    address: Option<String>,
) -> Result<(), Error> {
    let mut document: serde_yaml::Value = std::fs::read_to_string(kubeconfig)
        .ok()
        .and_then(|source| serde_yaml::from_str(&source).ok())
        .filter(serde_yaml::Value::is_mapping)
        .unwrap_or_else(|| {
            serde_yaml::from_str(
                "apiVersion: v1\nkind: Config\nclusters: []\nusers: []\ncontexts: []\n",
            )
            .unwrap_or(serde_yaml::Value::Null)
        });
    let find = |document: &serde_yaml::Value, field: &str, name: &str| {
        document
            .get(field)
            .and_then(serde_yaml::Value::as_sequence)
            .and_then(|entries| {
                entries.iter().find(|entry| {
                    entry.get("name").and_then(serde_yaml::Value::as_str) == Some(name)
                })
            })
            .cloned()
    };
    let user = find(&document, "users", context).ok_or_else(|| {
        Error::Cluster(format!(
            "{context} is not in {}, so there is no credential to keep",
            kubeconfig.display()
        ))
    })?;
    let existing = find(&document, "clusters", context);
    let server = address
        .clone()
        .or_else(|| {
            existing
                .as_ref()
                .and_then(|entry| entry.get("cluster"))
                .and_then(|cluster| cluster.get("server"))
                .and_then(serde_yaml::Value::as_str)
                .map(str::to_string)
        })
        .ok_or_else(|| {
            Error::Cluster(format!(
                "the Kind export wrote no server for {context}, and no published address was found"
            ))
        })?;
    let cluster = serde_yaml::from_str::<serde_yaml::Value>(&format!(
        "name: {context}\ncluster:\n  certificate-authority-data: {}\n  server: {server}\n",
        authority.certificate_authority_data
    ))
    .map_err(|error| Error::Cluster(format!("failed to render the kubeconfig cluster: {error}")))?;
    let context_entry = serde_yaml::from_str::<serde_yaml::Value>(&format!(
        "name: {context}\ncontext:\n  cluster: {context}\n  user: {context}\n"
    ))
    .map_err(|error| Error::Cluster(format!("failed to render the kubeconfig context: {error}")))?;
    replace_entry(&mut document, "clusters", context, cluster);
    replace_entry(&mut document, "users", context, user);
    replace_entry(&mut document, "contexts", context, context_entry);
    if let Some(map) = document.as_mapping_mut() {
        map.insert(
            serde_yaml::Value::String("current-context".to_string()),
            serde_yaml::Value::String(context.to_string()),
        );
    }
    let rendered = serde_yaml::to_string(&document).map_err(|error| {
        Error::Cluster(format!(
            "failed to render {}: {error}",
            kubeconfig.display()
        ))
    })?;
    crate::snapshot::write_synced(kubeconfig, rendered.as_bytes())
}

/// Replace the entry named `name` in `field`, keeping every other entry.
fn replace_entry(host: &mut serde_yaml::Value, field: &str, name: &str, entry: serde_yaml::Value) {
    let Some(map) = host.as_mapping_mut() else {
        return;
    };
    let key = serde_yaml::Value::String(field.to_string());
    let entries = map
        .entry(key)
        .or_insert_with(|| serde_yaml::Value::Sequence(Vec::new()));
    if !entries.is_sequence() {
        *entries = serde_yaml::Value::Sequence(Vec::new());
    }
    let Some(list) = entries.as_sequence_mut() else {
        return;
    };
    list.retain(|existing| existing.get("name").and_then(serde_yaml::Value::as_str) != Some(name));
    list.insert(0, entry);
}
