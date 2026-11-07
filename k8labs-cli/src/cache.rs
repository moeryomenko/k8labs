//! Implementation of `k8labs cache populate|verify|prune`.
//!
//! The commands are thin: they resolve the cache root and the lock from the
//! configuration, then call [`k8labs_core::cache`]. All cache semantics — the
//! lock digest, the metadata files, checksum verification, OCI layout checks,
//! and the completion marker — live in the library so `Taskfile.yml` targets
//! and the CLI cannot drift apart.
//!
//! `--offline` and `OFFLINE=1` are both honoured: either one forbids
//! `cache populate`, which is the only verb that reaches the network.

use std::path::{Path, PathBuf};

use k8labs_core::cache::{self, CacheManager};
use k8labs_core::error::Error;
use k8labs_core::lock::LockFile;
use serde::Serialize;
use tracing::{debug, info};

use crate::cli::{CachePopulateArgs, CachePruneArgs, CacheVerifyArgs, OutputFormat};
use crate::dispatch::Context;
use crate::progress;

/// The report printed by `k8labs cache verify`.
#[derive(Debug, Serialize)]
struct VerifyReport {
    ok: bool,
    cache_dir: String,
    lock_sha256: String,
    artifacts: usize,
    oci_images: usize,
    problems: Vec<String>,
}

/// The report printed by `k8labs cache populate`.
#[derive(Debug, Serialize)]
struct PopulateReport {
    cache_dir: String,
    lock_sha256: String,
    downloaded_artifacts: usize,
    skipped_artifacts: usize,
    pulled_images: usize,
    skipped_images: usize,
}

/// The report printed by `k8labs cache prune`.
#[derive(Debug, Serialize)]
struct PruneReport {
    active: String,
    dry_run: bool,
    removed: Vec<String>,
}

/// Resolve the cache root configured for `context`.
fn cache_root(context: &Context) -> Result<PathBuf, Error> {
    context.resolve(context.loaded.config.cache_root())
}

/// Load the immutable lock named by the configuration.
fn load_lock(context: &Context) -> Result<(PathBuf, LockFile), Error> {
    let path = context.resolve(&context.loaded.config.management.lock_file)?;
    let lock = LockFile::load(&path)?;
    Ok((path, lock))
}

/// `k8labs cache populate`.
///
/// Each artifact download and each image pull is one step of a progress bar,
/// and each finished step is one JSON `progress` event under `--json`.
///
/// # Errors
///
/// Returns [`Error::Cache`] when offline mode forbids the run or a download
/// fails, and any error raised while loading the lock.
pub async fn populate(
    context: &Context,
    args: &CachePopulateArgs,
    offline: bool,
    json: bool,
) -> Result<(), Error> {
    let reporter = progress::reporter();
    let root = cache_root(context)?;
    let (lock_path, lock) = load_lock(context)?;
    debug!(lock = %lock_path.display(), root = %root.display(), "populating artifact cache");
    if offline || cache::offline_enabled() {
        return Err(Error::Cache(
            "OFFLINE=1 forbids cache population from the network".to_string(),
        ));
    }
    let manager = CacheManager::new(&root, &lock)?;
    let report = cache::populate_with(&manager, &lock, args.force, &reporter).await?;
    let summary = PopulateReport {
        cache_dir: report.directory.display().to_string(),
        lock_sha256: manager.digest().to_string(),
        downloaded_artifacts: report.downloaded_artifacts,
        skipped_artifacts: report.skipped_artifacts,
        pulled_images: report.pulled_images,
        skipped_images: report.skipped_images,
    };
    let rendered = serde_json::to_string_pretty(&summary)
        .map_err(|error| Error::Cache(format!("failed to render cache report: {error}")))?;
    if json {
        // `--json` owns standard output: one document carrying the counters,
        // after the event stream that reported each artifact and image.
        println!("{rendered}");
    } else if !reporter.is_quiet() {
        println!("artifact cache ready: {}", summary.cache_dir);
        println!(
            "  artifacts: {} downloaded, {} already verified",
            summary.downloaded_artifacts, summary.skipped_artifacts
        );
        println!(
            "  OCI images: {} pulled, {} already valid",
            summary.pulled_images, summary.skipped_images
        );
    }
    info!(cache = %summary.cache_dir, "cache populated");
    debug!(report = %rendered, "populate summary");
    Ok(())
}

/// `k8labs cache verify`.
///
/// # Errors
///
/// Returns [`Error::Cache`] when the generation is incomplete or inconsistent,
/// listing every problem found.
pub fn verify(context: &Context, args: &CacheVerifyArgs, json: bool) -> Result<(), Error> {
    let root = cache_root(context)?;
    let (_, lock) = load_lock(context)?;
    let digest = cache::lock_digest(&lock)?;
    let directory = root.join("locks").join(&digest);
    // A missing generation is reported, not created: `cache verify` must never
    // write into the cache it is inspecting.
    let manager = CacheManager::new(&root, &lock)?;
    let problems = if directory.is_dir() {
        manager.verify()?
    } else {
        vec![format!(
            "cache directory is missing: {}",
            directory.display()
        )]
    };

    let report = VerifyReport {
        ok: problems.is_empty(),
        cache_dir: directory.display().to_string(),
        lock_sha256: digest,
        artifacts: manager.artifacts().len(),
        oci_images: manager.images().len(),
        problems: problems.clone(),
    };
    let wants_json = matches!(args.output, Some(OutputFormat::Json)) || json;
    if wants_json {
        let rendered = serde_json::to_string_pretty(&report)
            .map_err(|error| Error::Cache(format!("failed to render cache report: {error}")))?;
        println!("{rendered}");
    } else if report.ok {
        println!("artifact cache ready: {}", report.cache_dir);
        println!(
            "  lock {} pins {} artifact(s) and {} OCI image(s)",
            report.lock_sha256, report.artifacts, report.oci_images
        );
    } else {
        for problem in &report.problems {
            eprintln!("ERROR: {problem}");
        }
    }

    if report.ok {
        Ok(())
    } else {
        Err(Error::Cache(format!(
            "cache {} is not usable: {} problem(s)",
            report.cache_dir,
            report.problems.len()
        )))
    }
}

/// `k8labs cache prune`.
///
/// # Errors
///
/// Returns [`Error::Io`] when a stale generation cannot be removed.
pub fn prune(context: &Context, args: &CachePruneArgs) -> Result<(), Error> {
    let root = cache_root(context)?;
    let (_, lock) = load_lock(context)?;
    let digest = cache::lock_digest(&lock)?;
    let dry_run = args.dry_run;
    let removed = cache::prune_for_digest(&root, &digest, dry_run)?;
    for path in &removed {
        let verb = if dry_run { "would remove" } else { "removed" };
        println!("{verb} {}", display_relative(path, &root));
    }
    if removed.is_empty() {
        println!(
            "no stale cache generations under {}",
            root.join("locks").display()
        );
    }
    let report = PruneReport {
        active: digest,
        dry_run,
        removed: removed
            .iter()
            .map(|path| path.display().to_string())
            .collect(),
    };
    debug!(
        active = %report.active,
        removed = report.removed.len(),
        dry_run,
        "pruned cache generations"
    );
    Ok(())
}

/// Show a generation relative to the cache root, which is what an operator
/// recognises, falling back to the absolute path.
fn display_relative(path: &Path, root: &Path) -> String {
    path.strip_prefix(root).map_or_else(
        |_| path.display().to_string(),
        |relative| relative.display().to_string(),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn display_relative_strips_the_cache_root() {
        assert_eq!(
            display_relative(
                Path::new("/var/cache/k8labs/locks/abc"),
                Path::new("/var/cache/k8labs")
            ),
            "locks/abc"
        );
        assert_eq!(
            display_relative(Path::new("/elsewhere/abc"), Path::new("/var/cache/k8labs")),
            "/elsewhere/abc"
        );
    }

    #[test]
    fn reports_render_as_json() {
        let report = VerifyReport {
            ok: true,
            cache_dir: "/var/cache/k8labs/locks/abc".to_string(),
            lock_sha256: "abc".to_string(),
            artifacts: 3,
            oci_images: 2,
            problems: Vec::new(),
        };
        let rendered = serde_json::to_string(&report).expect("report renders");
        assert!(rendered.contains("\"ok\":true"), "{rendered}");
        assert!(rendered.contains("\"oci_images\":2"), "{rendered}");
    }
}
