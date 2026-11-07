//! Command dispatch from the parsed CLI to the core library.
//!
//! `validate`, the `cache` verbs, the `network` verbs, the `agent` verbs, the
//! `snapshot` verbs, and the `cluster` verbs are implemented. The remaining leaf
//! commands are dispatched through [`unimplemented`], which reports the command
//! and the phase that will add it.
//! Dispatch is synchronous except for `cache populate`, which awaits the
//! download and pull supervisor.

use std::path::Path;
use std::sync::atomic::{AtomicBool, Ordering};

use k8labs_core::config::{expand_path, LoadedConfig};
use k8labs_core::error::Error;
use k8labs_core::lock::LockFile;
use serde::Serialize;
use tracing::info;

use crate::cli::{
    AgentCommand, CacheCommand, Cli, Command, ImageCommand, NetworkCommand, OutputFormat,
    SnapshotCommand, ValidateArgs, ValidateCommand, ValidateManifestsArgs,
};

/// The global `--dry-run` flag of the invocation being dispatched.
///
/// Only `snapshot prune` reads it: the flag means "report what would change",
/// and a prune is the one snapshot verb that changes disk space. It is stored
/// here rather than in [`Context`] because every other command already either
/// has its own `--dry-run` or takes no action the flag could describe.
static DRY_RUN: AtomicBool = AtomicBool::new(false);

/// Whether the invocation asked for a dry run.
#[must_use]
pub fn global_dry_run() -> bool {
    DRY_RUN.load(Ordering::Relaxed)
}

/// Everything a command needs that is derived from the global flags *and* the
/// configuration file.
#[derive(Debug)]
pub struct Context {
    /// The configuration and the path it was loaded from.
    pub loaded: LoadedConfig,
    /// The working directory used to resolve relative paths.
    pub working_dir: std::path::PathBuf,
    /// The cluster selected by `--cluster`, or `default_cluster`.
    pub cluster: String,
}

impl Context {
    /// Resolve a configured path, expanding `~` and anchoring relative paths at
    /// the working directory.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when `~` cannot be expanded.
    pub fn resolve(&self, path: &Path) -> Result<std::path::PathBuf, Error> {
        let expanded = expand_path(path)?;
        if expanded.is_absolute() {
            Ok(expanded)
        } else {
            Ok(self.working_dir.join(expanded))
        }
    }
}

/// Load configuration and build the execution context.
///
/// # Errors
///
/// Returns the configuration error when the file is missing or invalid.
pub fn prepare(cli: &Cli) -> Result<Context, Error> {
    let working_dir = std::env::current_dir()
        .map_err(|source| Error::io(k8labs_core::error::IoOp::Read, ".", source))?;
    let loaded = LoadedConfig::discover(cli.config.as_deref(), &working_dir)?;
    let cluster = resolve_selected(&loaded, cli)?;
    Ok(Context {
        loaded,
        working_dir,
        cluster,
    })
}

/// Execute one parsed invocation.
///
/// Each implemented command loads what it needs itself: `validate` requires the
/// configuration, while commands that are not implemented yet fail before
/// touching the filesystem.
///
/// # Errors
///
/// Returns [`Error::NotImplemented`] for commands that arrive in a later phase,
/// and any error raised by an implemented command.
pub fn run(cli: &Cli) -> Result<(), Error> {
    DRY_RUN.store(cli.dry_run, Ordering::Relaxed);
    match &cli.command {
        Command::Validate(args) => match &args.command {
            Some(ValidateCommand::Manifests(manifests)) => validate_manifests(manifests, cli.json),
            None => {
                let context = prepare(cli)?;
                validate(&context, args, cli.json)
            }
        },
        Command::Cache { command } => match command {
            CacheCommand::Verify(args) => {
                let context = prepare(cli)?;
                crate::cache::verify(&context, args, cli.json)
            }
            CacheCommand::Prune(args) => {
                let context = prepare(cli)?;
                crate::cache::prune(&context, args)
            }
            CacheCommand::Populate(_) => Err(Error::Cache(
                "`cache populate` must run on the async path".to_string(),
            )),
        },
        Command::Network { command } => {
            let context = prepare(cli)?;
            match command {
                NetworkCommand::Setup(args) => crate::network::setup(&context, args),
                NetworkCommand::Teardown(args) => crate::network::teardown(&context, args),
                NetworkCommand::Status(args) => crate::network::status(&context, args, cli.json),
            }
        }
        Command::Agent { command } => {
            let context = prepare(cli)?;
            match command {
                AgentCommand::Install(args) => crate::agent::install(&context, args),
                AgentCommand::Start(args) => crate::agent::start(&context, args),
                AgentCommand::Status(args) => crate::agent::status(&context, args, cli.json),
                AgentCommand::Logs(args) => crate::agent::logs(&context, args),
                AgentCommand::Health(args) => crate::agent::health(&context, args),
            }
        }
        Command::Snapshot { command } => {
            let context = prepare(cli)?;
            match command {
                SnapshotCommand::List(args) => crate::snapshot::list(&context, args, cli.json),
                SnapshotCommand::Restore(args) => {
                    crate::snapshot::restore_command(&context, args, cli.json)
                }
                SnapshotCommand::Delete(args) => crate::snapshot::delete(&context, args, cli.json),
                SnapshotCommand::Verify(args) => crate::snapshot::verify(&context, args, cli.json),
                SnapshotCommand::Prune(args) => crate::snapshot::prune(&context, args, cli.json),
            }
        }
        Command::Cluster { command } => {
            let context = prepare(cli)?;
            crate::cluster::run(&context, command, cli.json)
        }
        Command::Image { command } => {
            let context = prepare(cli)?;
            match command {
                ImageCommand::Build(args) => crate::image::build(&context, args),
                ImageCommand::List(args) => crate::image::list(&context, args),
                ImageCommand::Status(args) => crate::image::status(&context, args),
            }
        }
    }
}

/// Execute one parsed invocation on the async runtime.
///
/// Only [`Command::Cache`] with `populate` needs an async runtime, so the whole
/// command tree is awaited here and [`run`] remains the synchronous surface for
/// callers that have a runtime already.
///
/// # Errors
///
/// Any error raised by the dispatched command.
pub async fn run_async(cli: &Cli) -> Result<(), Error> {
    match &cli.command {
        Command::Cache {
            command: CacheCommand::Populate(args),
        } => {
            let context = prepare(cli)?;
            crate::cache::populate(&context, args, cli.offline, cli.json).await
        }
        _ => run(cli),
    }
}

/// The report printed by `k8labs validate`.
#[derive(Debug, Serialize)]
struct ValidationReport {
    ok: bool,
    config: String,
    clusters: Vec<String>,
    default_cluster: String,
    lock: String,
    lock_artifacts: usize,
    lock_oci_images: usize,
    manifests: Vec<ManifestReport>,
    /// Configuration and lock failures; manifest failures make `ok` false and
    /// are listed under `manifests`.
    problems: Vec<String>,
}

impl ValidationReport {
    /// Whether the configuration and the lock are usable, independent of the
    /// manifests.
    fn configuration_ok(&self) -> bool {
        self.problems
            .iter()
            .all(|problem| problem.starts_with("clusters.") && problem.contains("does not exist"))
    }
}

/// The manifest half of the report, one entry per configured cluster.
#[derive(Debug, Serialize)]
struct ManifestReport {
    cluster: String,
    files: Vec<String>,
    objects: usize,
    ok: bool,
    problems: Vec<String>,
}

impl ManifestReport {
    fn new(cluster: &str, report: k8labs_core::validation::ValidationReport) -> Self {
        Self {
            cluster: cluster.to_string(),
            objects: report.objects.len(),
            ok: report.ok,
            problems: report.render_problems(),
            files: report.files,
        }
    }

    /// Print the summary; a failure repeats the problems on stderr.
    fn print(&self) {
        println!(
            "Manifests {}: {}",
            if self.ok { "valid" } else { "invalid" },
            self.cluster
        );
        for file in &self.files {
            println!("  file: {file}");
        }
        println!("  {} object(s) checked", self.objects);
        for problem in &self.problems {
            println!("  - {problem}");
        }
    }

    fn into_json(self) -> Result<(), Error> {
        let rendered = serde_json::to_string_pretty(&self)
            .map_err(|error| Error::Validation(format!("failed to render report: {error}")))?;
        println!("{rendered}");
        Ok(())
    }
}

fn validate(context: &Context, args: &ValidateArgs, json: bool) -> Result<(), Error> {
    let config = &context.loaded.config;
    let lock_path = lock_file(context);
    let lock = LockFile::load(&lock_path)?;
    let mut problems = Vec::new();

    for (name, cluster) in &config.clusters {
        let manifest = context.resolve(&cluster.manifest)?;
        if manifest.is_file() {
            info!(
                cluster = name,
                manifest = %manifest.display(),
                "cluster manifest found"
            );
        } else if args.manifest.is_some() {
            info!(
                cluster = name,
                "skipping manifest check in favour of --manifest"
            );
        } else {
            problems.push(format!(
                "clusters.{name}.manifest does not exist: {}",
                manifest.display()
            ));
        }
    }

    if let Some(manifest) = &args.manifest {
        let manifest = context.resolve(manifest)?;
        if !manifest.is_file() {
            problems.push(format!("--manifest does not exist: {}", manifest.display()));
        }
    }

    let mut manifests = Vec::new();
    for (name, cluster) in &config.clusters {
        let configured = context.resolve(&cluster.manifest)?;
        if !configured.is_file() {
            continue;
        }
        let mut cluster_config = config.clone();
        if let Some(entry) = cluster_config.clusters.get_mut(name) {
            entry.manifest = configured;
        }
        let validator =
            manifest_validator(context, Some(name), args.deep, args.addons_dir.as_deref())?;
        match validator.validate_cluster(&cluster_config, name, &lock, &[]) {
            Ok(report) => manifests.push(ManifestReport::new(name, report)),
            Err(error) => problems.push(error.report()),
        }
    }

    // `--manifest` is a second, self-contained manifest set: validating it
    // together with the configured one would declare every shared object
    // twice.
    if let Some(manifest) = &args.manifest {
        let manifest = context.resolve(manifest)?;
        if manifest.is_file() {
            let validator =
                manifest_validator(context, None, args.deep, args.addons_dir.as_deref())?;
            match validator.validate_files(&[manifest]) {
                Ok(report) => manifests.push(ManifestReport::new("--manifest", report)),
                Err(error) => problems.push(error.report()),
            }
        }
    }

    let report = ValidationReport {
        ok: problems.is_empty() && manifests.iter().all(|manifest| manifest.ok),
        config: context.loaded.path.display().to_string(),
        clusters: config.cluster_names(),
        default_cluster: context.cluster.clone(),
        lock: lock_path.display().to_string(),
        lock_artifacts: lock.bootstrap_artifacts().len(),
        lock_oci_images: lock.oci_images.len(),
        manifests,
        problems,
    };

    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    if wants_json {
        let rendered = serde_json::to_string_pretty(&report).map_err(|error| {
            Error::Validation(format!("failed to render validation report: {error}"))
        })?;
        println!("{rendered}");
    } else {
        if report.configuration_ok() {
            println!("Configuration valid: {}", report.config);
            println!("Dependency lock valid: {}", report.lock);
            println!(
                "  {} cluster(s): {} (default: {})",
                report.clusters.len(),
                report.clusters.join(", "),
                report.default_cluster
            );
            println!(
                "  lock pins {} artifact(s) and {} OCI image(s)",
                report.lock_artifacts, report.lock_oci_images
            );
        }
        for manifest in &report.manifests {
            manifest.print();
        }
    }

    let manifest_problems: Vec<String> = report
        .manifests
        .iter()
        .flat_map(|manifest| manifest.problems.iter().cloned())
        .collect();
    if report.ok {
        info!(config = %report.config, "validation succeeded");
        Ok(())
    } else {
        let mut all = report.problems.clone();
        all.extend(manifest_problems);
        Err(Error::Validation(all.join("; ")))
    }
}

/// Build the validator `--deep` and `--addons-dir` describe.
///
/// The addons directory defaults to `addons/` beside the configured manifest,
/// which is where `capi/addons` sits.
/// `addons/` beside the manifest of the selected cluster, when it exists.
fn configured_addons_dir(context: &Context, cluster: Option<&str>) -> Option<std::path::PathBuf> {
    let cluster = cluster.unwrap_or(&context.cluster);
    let entry = context.loaded.config.clusters.get(cluster)?;
    let directory = context
        .resolve(&entry.manifest)
        .ok()?
        .parent()?
        .join("addons");
    directory.is_dir().then_some(directory)
}

/// Resolve the lock relative to the configuration file that names it.
///
/// `manifest_validator`-independent: `--config /elsewhere/k8labs.yaml` must
/// find `/elsewhere/versions.lock.yaml` the way the configuration's own paths
/// resolve.
fn lock_file(context: &Context) -> std::path::PathBuf {
    let configured = &context.loaded.config.management.lock_file;
    let base = context
        .loaded
        .path
        .parent()
        .map(Path::to_path_buf)
        .unwrap_or_else(|| context.working_dir.clone());
    if configured.is_absolute() {
        return configured.clone();
    }
    base.join(configured)
}

fn manifest_validator(
    context: &Context,
    cluster: Option<&str>,
    deep: bool,
    addons_dir: Option<&Path>,
) -> Result<k8labs_core::validation::ManifestValidator, Error> {
    let addons = match addons_dir {
        Some(directory) => Some(context.resolve(directory)?),
        None => cluster
            .and_then(|cluster| context.loaded.config.clusters.get(cluster))
            .and_then(|cluster| cluster.manifest.parent())
            .map(|parent| parent.join("addons"))
            .map(|directory| context.resolve(&directory))
            .transpose()?
            .filter(|directory| directory.is_dir()),
    };
    Ok(k8labs_core::validation::ManifestValidator::new()
        .deep(deep)
        .addon_dir(addons)
        .image_search_root(image_search_root(context)))
}

/// Where `validate --deep` looks for the images a manifest names.
///
/// A manifest carries the Agent-visible artifact key
/// (`/host-state/images/<file>`), which no host path contains literally. The
/// search root is the directory `base_image` lives in, so an image that was
/// baked and is reachable from the configuration satisfies the check.
fn image_search_root(context: &Context) -> Option<std::path::PathBuf> {
    let base_image = &context.loaded.config.global.base_image;
    let expanded = expand_path(base_image).ok()?;
    let absolute = if expanded.is_absolute() {
        expanded
    } else {
        context.working_dir.join(expanded)
    };
    absolute.parent().map(std::path::Path::to_path_buf)
}

/// `k8labs validate manifests <path...>`.
///
/// The configuration is optional: with `k8labs.yaml` beside the paths, every
/// cross-reference runs; without one, only the checks inside the manifest set
/// run. Paths given explicitly replace the configured manifest.
fn validate_manifests(args: &ValidateManifestsArgs, json: bool) -> Result<(), Error> {
    // A configuration is only used when the caller names one or one is found
    // upwards from the working directory. The inferred `k8labs.yaml` beside a
    // `capi/` directory is never used here: `validate manifests` may describe
    // another cluster, and the cross-references would then compare against the
    // wrong shapes.
    let context = discover_optional(args.config.as_deref())?;
    let cluster = match &context {
        Some(context) => {
            let selected = args
                .cluster
                .as_deref()
                .map(str::to_string)
                .unwrap_or_else(|| context.cluster.clone());
            if !context.loaded.config.clusters.contains_key(&selected) {
                return Err(Error::Validation(format!(
                    "unknown cluster {selected:?}; defined clusters: {}",
                    context.loaded.config.cluster_names().join(", ")
                )));
            }
            Some(selected)
        }
        None => None,
    };

    let mut paths = Vec::with_capacity(args.paths.len());
    for path in &args.paths {
        paths.push(absolute(None, path)?);
    }

    let validator = match (&context, args.addons_dir.as_deref()) {
        (Some(context), Some(directory)) => k8labs_core::validation::ManifestValidator::new()
            .deep(args.deep)
            .addon_dir(Some(context.resolve(directory)?)),
        (Some(context), None) => k8labs_core::validation::ManifestValidator::new()
            .deep(args.deep)
            .addon_dir(configured_addons_dir(context, args.cluster.as_deref())),
        (None, _) => k8labs_core::validation::ManifestValidator::new().deep(args.deep),
    };

    let report = match (&context, cluster.as_deref()) {
        (Some(_), Some(cluster)) if paths.is_empty() => {
            // A topology-only cluster names a ClusterClass another configured
            // cluster declares, so every other configured manifest joins the
            // set: together they are what `cluster up` applies.
            let context = context.as_ref().expect("checked above");
            let lock = LockFile::load(&lock_file(context))?;
            let mut extras = Vec::new();
            for (name, entry) in &context.loaded.config.clusters {
                if name != cluster {
                    let manifest = context.resolve(&entry.manifest)?;
                    if manifest.is_file() {
                        extras.push(manifest);
                    }
                }
            }
            let configured = configured_manifest(context, cluster)?;
            let mut cluster_config = context.loaded.config.clone();
            if let Some(entry) = cluster_config.clusters.get_mut(cluster) {
                entry.manifest = configured;
            }
            validator.validate_cluster(&cluster_config, cluster, &lock, &extras)?
        }
        (_, Some(cluster)) => {
            // Compare the given paths against the configuration of the
            // selected cluster, which supplies the expected name, versions,
            // shapes, and network.
            let context = context.as_ref().expect("a cluster is selected");
            let lock =
                LockFile::load(&context.resolve(&context.loaded.config.management.lock_file)?)?;
            let mut cluster_config = context.loaded.config.clone();
            if let Some(entry) = cluster_config.clusters.get_mut(cluster) {
                entry.manifest = paths[0].clone();
            }
            let extras = paths.get(1..).unwrap_or_default();
            validator.validate_cluster(&cluster_config, cluster, &lock, extras)?
        }
        _ if paths.is_empty() => {
            return Err(Error::Validation(
                "no manifest paths given and no k8labs.yaml found to name one".to_string(),
            ));
        }
        _ => validator.validate_files(&paths)?,
    };

    let summary = ManifestReport::new(cluster.as_deref().unwrap_or("manifests"), report);
    let failed = !summary.ok;
    let problems = summary.problems.clone();
    let summary_label = summary.cluster.clone();
    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    if wants_json {
        summary.into_json()?;
    } else {
        summary.print();
    }
    if failed {
        Err(Error::Validation(format!(
            "{summary_label}:\n  - {}",
            problems.join("\n  - ")
        )))
    } else {
        Ok(())
    }
}

/// Anchor a path at the working directory, expanding `~`.
fn absolute(context: Option<&Context>, path: &Path) -> Result<std::path::PathBuf, Error> {
    let expanded = expand_path(path)?;
    if expanded.is_absolute() {
        return Ok(expanded);
    }
    let directory = match context {
        Some(context) => context.working_dir.clone(),
        None => std::env::current_dir()
            .map_err(|source| Error::io(k8labs_core::error::IoOp::Read, ".", source))?,
    };
    Ok(directory.join(expanded))
}

fn configured_manifest(context: &Context, cluster: &str) -> Result<std::path::PathBuf, Error> {
    let entry = context.loaded.config.clusters.get(cluster).ok_or_else(|| {
        Error::Validation(format!(
            "unknown cluster {cluster:?}; defined clusters: {}",
            context.loaded.config.cluster_names().join(", ")
        ))
    })?;
    context.resolve(&entry.manifest)
}

/// Discover a configuration when one is reachable, without requiring one.
fn discover_optional(config: Option<&Path>) -> Result<Option<Context>, Error> {
    let working_dir = std::env::current_dir()
        .map_err(|source| Error::io(k8labs_core::error::IoOp::Read, ".", source))?;
    let loaded = match LoadedConfig::discover(config, &working_dir) {
        Ok(loaded) => loaded,
        Err(Error::Config(_)) if config.is_none() => return Ok(None),
        Err(error) => return Err(error),
    };
    let cluster = loaded
        .config
        .resolve_cluster(None)
        .map(|(name, _)| name.to_string())
        .ok();
    // Paths in the file are relative to the file, not to the directory the
    // command happens to run in: discovery walks upwards, so the two differ
    // whenever the configuration lives above the working directory.
    let working_dir = loaded
        .path
        .parent()
        .map(Path::to_path_buf)
        .unwrap_or(working_dir);
    Ok(cluster.map(|cluster| Context {
        loaded,
        working_dir,
        cluster,
    }))
}

/// Resolve the cluster selected by `--cluster` or `default_cluster`.
fn resolve_selected(loaded: &LoadedConfig, cli: &Cli) -> Result<String, Error> {
    let (name, _) = loaded.config.resolve_cluster(cli.cluster.as_deref())?;
    Ok(name.to_string())
}
