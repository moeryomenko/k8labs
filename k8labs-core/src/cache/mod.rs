//! Lock-keyed artifact and OCI-image cache.
//!
//! This module is a faithful port of `scripts/cache.py`: the Rust and Python
//! tooling must agree on where a cache generation lives and what it contains,
//! because `Taskfile.yml` and the CLI read each other's caches.
//!
//! The layout under a cache root is:
//!
//! ```text
//! <root>/locks/<lock_sha256>/
//! ├── lock.json          canonical lock JSON, byte-identical to scripts/lock.py
//! ├── artifacts.json     the bootstrap artifact inventory
//! ├── oci-images.json    the OCI image inventory
//! ├── checksums.txt      "<sha256>  <cache_path>\n" per artifact
//! ├── complete.json      completion marker, written last
//! ├── manifests/…        downloaded artifacts
//! └── oci/<id>/          OCI layout directories
//! ```
//!
//! `complete.json` is the commit point. It is removed before population starts
//! and only rewritten once every artifact is downloaded, every image is pulled
//! from its registry, and every metadata file is in place. A reader that finds
//! no marker therefore knows the generation is incomplete.
//!
//! The lock digest is the SHA-256 of the canonical JSON rendering of the lock
//! document, so any semantic change to `versions.lock.yaml` selects a fresh
//! generation and leaves the previous one untouched until `prune` removes it.

pub mod download;
pub mod oci;
pub mod verify;

use std::fs;
use std::io::Write as _;
use std::path::{Component, Path, PathBuf};

use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use tracing::{debug, info, warn};

use crate::error::{Error, IoOp};
use crate::lock::{Artifact, LockFile};
use crate::progress::{json, Reporter, Span};

/// File name of the canonical lock copy inside a cache generation.
pub const LOCK_METADATA: &str = "lock.json";
/// File name of the artifact inventory inside a cache generation.
pub const ARTIFACTS_METADATA: &str = "artifacts.json";
/// File name of the OCI image inventory inside a cache generation.
pub const OCI_METADATA: &str = "oci-images.json";
/// File name of the checksum listing inside a cache generation.
pub const CHECKSUMS_METADATA: &str = "checksums.txt";
/// File name of the completion marker inside a cache generation.
pub const COMPLETE_METADATA: &str = "complete.json";
/// Directory holding OCI layouts while they are being pulled.
pub const STAGING_DIR: &str = ".staging";

/// Environment variable that forbids network access when set to `1`.
pub const OFFLINE_VARIABLE: &str = "OFFLINE";

/// `schema_version` written to `complete.json`.
pub const CACHE_SCHEMA_VERSION: u32 = 1;

/// Length of a hexadecimal SHA-256 digest.
const HEX_DIGEST_LENGTH: usize = 64;

/// One downloadable artifact as recorded in a cache inventory.
///
/// The shape matches the Python inventory so `artifacts.json` produced by
/// either implementation compares equal.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ArtifactEntry {
    /// Stable identifier used by the CLI.
    pub id: String,
    /// Cache-relative destination path.
    pub cache_path: String,
    /// Lowercase SHA-256 of the artifact.
    pub sha256: String,
    /// HTTPS source URL.
    pub url: String,
}

/// One OCI image as recorded in a cache inventory.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ImageEntry {
    /// Stable identifier used by the CLI.
    pub id: String,
    /// Cache-relative path of the OCI layout directory.
    pub cache_path: String,
    /// Reference pinned by digest, with any tag removed.
    pub reference: String,
    /// `sha256:<hex>` of the image manifest.
    pub manifest_digest: String,
    /// `os/architecture` the image must resolve to.
    pub platform: String,
}

impl ImageEntry {
    /// Operating system component of [`Self::platform`].
    #[must_use]
    pub fn os(&self) -> &str {
        self.platform.split_once('/').map_or("", |(os, _)| os)
    }

    /// Architecture component of [`Self::platform`].
    #[must_use]
    pub fn architecture(&self) -> &str {
        self.platform.split_once('/').map_or("", |(_, arch)| arch)
    }
}

/// The completion marker written after a generation is fully populated.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct CompletionMarker {
    /// Schema version of this marker.
    pub schema_version: u32,
    /// Digest of the lock the generation was built from.
    pub lock_sha256: String,
    /// Number of artifacts the generation must contain.
    pub artifact_count: usize,
    /// Number of OCI images the generation must contain.
    pub oci_image_count: usize,
}

/// The result of a successful population.
#[derive(Debug, Clone)]
pub struct Populated {
    /// Directory of the populated generation.
    pub directory: PathBuf,
    /// Artifacts that were present and verified before the run.
    pub skipped_artifacts: usize,
    /// Artifacts downloaded by this run.
    pub downloaded_artifacts: usize,
    /// OCI images that were present and valid before the run.
    pub skipped_images: usize,
    /// OCI images pulled by this run.
    pub pulled_images: usize,
}

/// Handle on the cache generation selected by one lock.
#[derive(Debug, Clone)]
pub struct CacheManager {
    root: PathBuf,
    directory: PathBuf,
    digest: String,
    artifacts: Vec<ArtifactEntry>,
    images: Vec<ImageEntry>,
}

impl CacheManager {
    /// Select the generation for `lock` under `root`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cache`] when the lock inventory violates a cache
    /// invariant such as an escaping `cache_path` or a mutable image
    /// reference.
    pub fn new(root: &Path, lock: &LockFile) -> Result<Self, Error> {
        let digest = lock_digest(lock)?;
        let artifacts = artifact_inventory(lock)?;
        let images = oci_inventory(lock)?;
        Ok(Self {
            root: root.to_path_buf(),
            directory: root.join("locks").join(&digest),
            digest,
            artifacts,
            images,
        })
    }

    /// Build the generation handle directly from an inventory.
    ///
    /// Used by [`verify`], which validates a generation without a parsed lock.
    #[must_use]
    pub fn from_inventory(
        root: &Path,
        digest: &str,
        artifacts: Vec<ArtifactEntry>,
        images: Vec<ImageEntry>,
    ) -> Self {
        Self {
            root: root.to_path_buf(),
            directory: root.join("locks").join(digest),
            digest: digest.to_string(),
            artifacts,
            images,
        }
    }

    /// The cache root, i.e. the directory containing `locks/`.
    #[must_use]
    pub fn root(&self) -> &Path {
        &self.root
    }

    /// Directory of this generation.
    #[must_use]
    pub fn directory(&self) -> &Path {
        &self.directory
    }

    /// Digest of the lock that selects this generation.
    #[must_use]
    pub fn digest(&self) -> &str {
        &self.digest
    }

    /// The artifact inventory this generation must hold.
    #[must_use]
    pub fn artifacts(&self) -> &[ArtifactEntry] {
        &self.artifacts
    }

    /// The OCI image inventory this generation must hold.
    #[must_use]
    pub fn images(&self) -> &[ImageEntry] {
        &self.images
    }

    /// Whether the generation is complete and consistent with this inventory.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] only when a file exists but cannot be read.
    pub fn verify(&self) -> Result<Vec<String>, Error> {
        verify::validate(&self.directory, &self.digest, &self.artifacts, &self.images)
    }
}

/// Compute the cache key of a lock.
///
/// This is the SHA-256 of the canonical JSON rendering used by
/// `scripts/lock.py`, so both implementations select the same directory.
///
/// # Errors
///
/// Returns [`Error::Validation`] when the lock has no parsed document.
pub fn lock_digest(lock: &LockFile) -> Result<String, Error> {
    let canonical = lock.canonical_json()?;
    Ok(sha256_hex(&canonical))
}

/// Directory selected by a lock under `root`.
///
/// # Errors
///
/// Returns [`Error::Validation`] when the lock has no parsed document.
pub fn cache_dir(root: &Path, lock: &LockFile) -> Result<PathBuf, Error> {
    Ok(root.join("locks").join(lock_digest(lock)?))
}

/// Lowercase hexadecimal SHA-256 of `bytes`.
#[must_use]
pub fn sha256_hex(bytes: &[u8]) -> String {
    let digest = Sha256::digest(bytes);
    let mut rendered = String::with_capacity(HEX_DIGEST_LENGTH);
    for byte in digest {
        rendered.push_str(&format!("{byte:02x}"));
    }
    rendered
}

/// Lowercase hexadecimal SHA-256 of the file at `path`.
///
/// # Errors
///
/// Returns [`Error::Io`] when the file cannot be opened or read.
pub fn sha256_file(path: &Path) -> Result<String, Error> {
    use std::io::Read as _;

    let mut file = fs::File::open(path).map_err(|source| Error::io(IoOp::Read, path, source))?;
    let mut hasher = Sha256::new();
    let mut buffer = vec![0_u8; 1024 * 1024];
    loop {
        let read = file
            .read(&mut buffer)
            .map_err(|source| Error::io(IoOp::Read, path, source))?;
        if read == 0 {
            break;
        }
        hasher.update(&buffer[..read]);
    }
    Ok(render_hex(hasher.finalize().as_slice()))
}

/// Render bytes as lowercase hexadecimal.
fn render_hex(bytes: &[u8]) -> String {
    let mut rendered = String::with_capacity(bytes.len() * 2);
    for byte in bytes {
        rendered.push_str(&format!("{byte:02x}"));
    }
    rendered
}

/// Whether `value` is a lowercase or uppercase hexadecimal SHA-256.
#[must_use]
pub fn is_sha256(value: &str) -> bool {
    value.len() == HEX_DIGEST_LENGTH
        && value
            .bytes()
            .all(|byte| byte.is_ascii_hexdigit() && !byte.is_ascii_uppercase())
}

/// Reject cache paths that are empty, absolute, or escape the generation.
///
/// # Errors
///
/// Returns [`Error::Cache`] naming the offending location.
pub fn check_safe_cache_path(value: &str, location: &str) -> Result<(), Error> {
    if value.trim().is_empty() {
        return Err(Error::Cache(format!(
            "{location} must be a non-empty relative path"
        )));
    }
    let path = Path::new(value);
    if path.is_absolute()
        || path
            .components()
            .any(|component| matches!(component, Component::ParentDir))
    {
        return Err(Error::Cache(format!(
            "{location} must stay inside the cache"
        )));
    }
    Ok(())
}

/// Whether the environment forbids network access (`OFFLINE=1`).
#[must_use]
pub fn offline_enabled() -> bool {
    std::env::var_os(OFFLINE_VARIABLE).is_some_and(|value| value == "1")
}

/// The bridge artifacts the bootstrap cache must hold.
///
/// # Errors
///
/// Returns [`Error::Cache`] when a field violates an inventory invariant.
pub fn artifact_inventory(lock: &LockFile) -> Result<Vec<ArtifactEntry>, Error> {
    entries_for_artifacts(lock.bootstrap_artifacts(), "lock.artifacts")
}

/// Normalise the version-specific guest artifacts.
///
/// # Errors
///
/// Returns [`Error::Cache`] when a field violates an inventory invariant.
pub fn guest_upgrade_inventory(lock: &LockFile) -> Result<Vec<ArtifactEntry>, Error> {
    entries_for_artifacts(lock.guest_artifacts(), "lock.guest_upgrade_artifacts")
}

/// Collect and de-duplicate the kubelet, control-plane, and CRI-O artifacts
/// referenced by `lock.kubernetes_upgrade_matrix`.
///
/// # Errors
///
/// Returns [`Error::Cache`] when a matrix stage references an artifact the
/// lock does not define.
pub fn kubernetes_upgrade_inventory(lock: &LockFile) -> Result<Vec<ArtifactEntry>, Error> {
    let mut selected: Vec<&Artifact> = Vec::new();
    for (index, stage) in lock.kubernetes_upgrade_matrix.iter().enumerate() {
        for (field, id) in [
            ("kubelet_artifact", &stage.kubelet_artifact),
            ("control_plane_artifact", &stage.control_plane_artifact),
            ("cri_o_artifact", &stage.cri_o_artifact),
        ] {
            let artifact = lock.artifact(id).ok_or_else(|| {
                Error::Cache(format!(
                    "lock.kubernetes_upgrade_matrix[{index}].{field} must reference a locked artifact"
                ))
            })?;
            if !selected.iter().any(|seen| seen.id == artifact.id) {
                selected.push(artifact);
            }
        }
    }
    let owned: Vec<Artifact> = selected.into_iter().cloned().collect();
    entries_for_artifacts(&owned, "matrix")
}

/// Validate one artifact group and render its inventory.
fn entries_for_artifacts(artifacts: &[Artifact], group: &str) -> Result<Vec<ArtifactEntry>, Error> {
    let mut entries = Vec::with_capacity(artifacts.len());
    for (index, artifact) in artifacts.iter().enumerate() {
        let location = format!("{group}[{index}]");
        if artifact.id.trim().is_empty() {
            return Err(Error::Cache(format!(
                "{location}.id must be a non-empty string"
            )));
        }
        check_safe_cache_path(&artifact.cache_path, &format!("{location}.cache_path"))?;
        let digest = artifact.sha256.to_ascii_lowercase();
        if !is_sha256(&digest) {
            return Err(Error::Cache(format!(
                "{location}.sha256 must be a hexadecimal SHA-256 digest"
            )));
        }
        check_https_url(&artifact.url, &format!("{location}.url"))?;
        entries.push(ArtifactEntry {
            id: artifact.id.clone(),
            cache_path: artifact.cache_path.clone(),
            sha256: digest,
            url: artifact.url.clone(),
        });
    }
    Ok(entries)
}

/// Normalise the OCI image inventory.
///
/// Every reference must be pinned by a full digest, and any tag is stripped so
/// the recorded reference is the repository followed by `@sha256:<digest>`.
///
/// # Errors
///
/// Returns [`Error::Cache`] when an image violates an inventory invariant.
pub fn oci_inventory(lock: &LockFile) -> Result<Vec<ImageEntry>, Error> {
    let mut entries = Vec::with_capacity(lock.oci_images.len());
    for (index, image) in lock.oci_images.iter().enumerate() {
        let location = format!("lock.oci_images[{index}]");
        if image.id.trim().is_empty() {
            return Err(Error::Cache(format!(
                "{location}.id must be a non-empty string"
            )));
        }
        check_safe_cache_path(&image.cache_path, &format!("{location}.cache_path"))?;
        let Some((repository, digest)) = image.reference.rsplit_once("@sha256:") else {
            return Err(Error::Cache(format!(
                "{location}.reference must be pinned by a sha256 digest"
            )));
        };
        if repository.is_empty() {
            return Err(Error::Cache(format!(
                "{location}.reference must be pinned by a sha256 digest"
            )));
        }
        let digest = digest.to_ascii_lowercase();
        if !is_sha256(&digest) {
            return Err(Error::Cache(format!(
                "{location}.reference must end with a full sha256 digest"
            )));
        }
        if image.platform.split_once('/').is_none() || image.platform.matches('/').count() != 1 {
            return Err(Error::Cache(format!(
                "{location}.platform must be OS/architecture"
            )));
        }
        entries.push(ImageEntry {
            id: image.id.clone(),
            cache_path: image.cache_path.clone(),
            reference: format!("{}@sha256:{digest}", strip_tag(repository)),
            manifest_digest: format!("sha256:{digest}"),
            platform: image.platform.clone(),
        });
    }
    Ok(entries)
}

/// Remove a `:tag` suffix from the last repository path segment.
///
/// The last segment is checked for a colon because a registry host may carry a
/// port (`registry.example.com:5000/team/app`), which is not a tag.
fn strip_tag(repository: &str) -> &str {
    let (head, last) = match repository.rsplit_once('/') {
        Some((head, last)) => (Some(head), last),
        None => (None, repository),
    };
    let Some((base, _tag)) = last.rsplit_once(':') else {
        return repository;
    };
    match head {
        Some(head) => &repository[..head.len() + 1 + base.len()],
        None => base,
    }
}

/// Reject URLs that cannot be fetched safely.
fn check_https_url(url: &str, location: &str) -> Result<(), Error> {
    let accepted = url
        .strip_prefix("https://")
        .is_some_and(|rest| !rest.is_empty());
    if accepted {
        Ok(())
    } else {
        Err(Error::Cache(format!("{location} must use HTTPS")))
    }
}

/// Prune every generation under `root` except the one `lock` selects.
///
/// # Errors
///
/// Returns [`Error::Validation`] when the lock has no parsed document and
/// [`Error::Io`] when a generation cannot be removed.
pub fn prune(root: &Path, lock: &LockFile, dry_run: bool) -> Result<Vec<PathBuf>, Error> {
    prune_for_digest(root, &lock_digest(lock)?, dry_run)
}

/// Prune every generation under `root` except `active`.
///
/// # Errors
///
/// Returns [`Error::Io`] when the lock directory or a generation cannot be
/// read or removed.
pub fn prune_for_digest(root: &Path, active: &str, dry_run: bool) -> Result<Vec<PathBuf>, Error> {
    let locks = root.join("locks");
    if !locks.is_dir() {
        debug!(root = %locks.display(), "no lock generations to prune");
        return Ok(Vec::new());
    }
    let mut removed = Vec::new();
    let entries = fs::read_dir(&locks).map_err(|source| Error::io(IoOp::Read, &locks, source))?;
    for entry in entries {
        let entry = entry.map_err(|source| Error::io(IoOp::Read, &locks, source))?;
        let candidate = entry.path();
        if !candidate.is_dir() || entry.file_name() == active {
            continue;
        }
        if dry_run {
            info!(path = %candidate.display(), "would remove stale cache generation");
        } else {
            info!(path = %candidate.display(), "removing stale cache generation");
            fs::remove_dir_all(&candidate)
                .map_err(|source| Error::io(IoOp::Remove, &candidate, source))?;
        }
        removed.push(candidate);
    }
    removed.sort();
    Ok(removed)
}

/// Populate every artifact and OCI image the lock requires.
///
/// The completion marker is removed first, so an interrupted run leaves a
/// generation that [`CacheManager::verify`] reports as incomplete. Metadata is
/// rewritten before the marker, which makes the marker the commit point.
///
/// # Errors
///
/// Returns [`Error::Cache`] when offline mode forbids population, and
/// [`Error::Io`] for filesystem failures.
pub async fn populate(
    manager: &CacheManager,
    lock: &LockFile,
    force: bool,
) -> Result<Populated, Error> {
    populate_with(manager, lock, force, &Reporter::quiet()).await
}

/// [`populate`] reporting each artifact and image through `progress`.
///
/// One bar tracks the artifacts and another the images, so an operator sees
/// which half is running; every finished item is one JSON `progress` event in
/// `--json` mode.
///
/// # Errors
///
/// As [`populate`].
pub async fn populate_with(
    manager: &CacheManager,
    lock: &LockFile,
    force: bool,
    progress: &Reporter,
) -> Result<Populated, Error> {
    let span = Span::start("cache populate");
    if offline_enabled() {
        return Err(Error::Cache(format!(
            "{OFFLINE_VARIABLE}=1 forbids cache population from the network"
        )));
    }
    let directory = manager.directory();
    fs::create_dir_all(directory)
        .map_err(|source| Error::io(IoOp::CreateDir, directory, source))?;
    let marker = directory.join(COMPLETE_METADATA);
    if marker.exists() {
        fs::remove_file(&marker).map_err(|source| Error::io(IoOp::Remove, &marker, source))?;
    }

    let mut report = Populated {
        directory: directory.to_path_buf(),
        skipped_artifacts: 0,
        downloaded_artifacts: 0,
        skipped_images: 0,
        pulled_images: 0,
    };
    let mut downloads = progress.start_items("cache download", manager.artifacts());
    for item in manager.artifacts() {
        let outcome = match download::download(directory, item, force).await {
            Ok(outcome) => outcome,
            Err(error) => {
                downloads.fail(&format!("{} failed", item.id));
                return Err(error);
            }
        };
        match outcome {
            download::Outcome::Present => report.skipped_artifacts += 1,
            download::Outcome::Fetched { .. } => report.downloaded_artifacts += 1,
        }
        downloads.done_item(&item.id);
    }
    downloads.finish(&format!(
        "{} artifact(s) downloaded, {} already verified",
        report.downloaded_artifacts, report.skipped_artifacts
    ));

    let mut pulls = progress.start_items("cache pull", manager.images());
    for item in manager.images() {
        let outcome = match oci::populate(directory, item, force, None, oci::DEFAULT_TIMEOUT).await
        {
            Ok(outcome) => outcome,
            Err(error) => {
                pulls.fail(&format!("{} failed", item.id));
                return Err(error);
            }
        };
        match outcome {
            oci::Outcome::Present => report.skipped_images += 1,
            oci::Outcome::Pulled => report.pulled_images += 1,
        }
        pulls.done_item(&item.id);
    }
    pulls.finish(&format!(
        "{} OCI image(s) pulled, {} already valid",
        report.pulled_images, report.skipped_images
    ));
    // The metadata and the marker are the commit point; timing them separately
    // keeps them out of the per-item bars, which have already finished.
    let metadata_span = Span::start("cache metadata");
    write_metadata(directory, manager, lock)?;
    write_marker(directory, manager)?;
    metadata_span.end();
    let elapsed = span.end();
    if !progress.is_quiet() {
        progress.event(
            &json::JsonEvent::end(
                json::Operation::new("cache").step("populate"),
                elapsed,
                &format!("artifact cache ready: {}", directory.display()),
            )
            .with_origin("k8labs"),
        );
    }
    info!(
        directory = %directory.display(),
        artifacts = manager.artifacts().len(),
        images = manager.images().len(),
        "artifact cache populated"
    );
    Ok(report)
}

/// Rewrite every metadata file of a generation, including the marker.
///
/// # Errors
///
/// Returns [`Error::Io`] for filesystem failures and [`Error::Cache`] when the
/// lock cannot be rendered canonically.
pub fn write_metadata(
    directory: &Path,
    manager: &CacheManager,
    lock: &LockFile,
) -> Result<(), Error> {
    fs::create_dir_all(directory)
        .map_err(|source| Error::io(IoOp::CreateDir, directory, source))?;

    let canonical = lock.canonical_json()?;
    write_atomic(&directory.join(LOCK_METADATA), &canonical)?;
    write_json_atomic(&directory.join(ARTIFACTS_METADATA), manager.artifacts())?;
    write_json_atomic(&directory.join(OCI_METADATA), manager.images())?;
    let mut checksums = String::new();
    for item in manager.artifacts() {
        checksums.push_str(&format!("{}  {}\n", item.sha256, item.cache_path));
    }
    write_atomic(&directory.join(CHECKSUMS_METADATA), checksums.as_bytes())?;
    write_marker(directory, manager)?;
    Ok(())
}

/// Write `complete.json`, the commit point of a generation.
fn write_marker(directory: &Path, manager: &CacheManager) -> Result<(), Error> {
    let marker = CompletionMarker {
        schema_version: CACHE_SCHEMA_VERSION,
        lock_sha256: manager.digest().to_string(),
        artifact_count: manager.artifacts().len(),
        oci_image_count: manager.images().len(),
    };
    write_json_atomic(&directory.join(COMPLETE_METADATA), &marker)
}

/// Write `data` through a sibling temporary file and rename it into place.
///
/// # Errors
///
/// Returns [`Error::Io`] when the temporary file cannot be written or renamed.
pub fn write_atomic(path: &Path, data: &[u8]) -> Result<(), Error> {
    let parent = path.parent().unwrap_or_else(|| Path::new("."));
    let name = path
        .file_name()
        .map_or_else(String::new, |name| name.to_string_lossy().into_owned());
    let temporary = parent.join(format!(".{name}.tmp"));
    {
        let mut file = fs::File::create(&temporary)
            .map_err(|source| Error::io(IoOp::Write, &temporary, source))?;
        file.write_all(data)
            .map_err(|source| Error::io(IoOp::Write, &temporary, source))?;
        file.sync_all()
            .map_err(|source| Error::io(IoOp::Write, &temporary, source))?;
    }
    fs::rename(&temporary, path).map_err(|source| Error::io(IoOp::Write, path, source))
}

/// Write `value` as indented JSON plus a trailing newline, exactly as the
/// Python tooling does.
fn write_json_atomic<T: Serialize + ?Sized>(path: &Path, value: &T) -> Result<(), Error> {
    let mut rendered = serde_json::to_string_pretty(value)
        .map_err(|error| Error::Cache(format!("failed to render {}: {error}", path.display())))?;
    rendered.push('\n');
    write_atomic(path, rendered.as_bytes())
}

/// Verify the generation selected by `lock` under `root`.
///
/// # Errors
///
/// Returns [`Error::Cache`] when the lock inventory is invalid and
/// [`Error::Io`] when a metadata file cannot be read.
pub fn verify(root: &Path, lock: &LockFile) -> Result<Vec<String>, Error> {
    CacheManager::new(root, lock)?.verify()
}

/// Read the inventory of an existing generation and verify it against that
/// inventory.
///
/// This is the standalone `k8labs cache verify` path: it needs the generation
/// directory rather than a parsed lock, and it validates every layout recorded
/// in `oci-images.json` exactly as `scripts/cache.py --check` does. Unlike
/// [`verify`] it does not need the lock document, so `lock.json` is only
/// checked for being a JSON object.
///
/// # Errors
///
/// Returns [`Error::Cache`] when the generation directory or its inventories are
/// unreadable, and [`Error::Io`] when a metadata file exists but cannot be read.
pub fn verify_generation(directory: &Path) -> Result<Vec<String>, Error> {
    if !directory.is_dir() {
        return Ok(vec![format!(
            "cache directory is missing: {}",
            directory.display()
        )]);
    }
    let digest = directory
        .file_name()
        .map_or_else(String::new, |name| name.to_string_lossy().into_owned());
    let mut problems = Vec::new();
    for name in verify::REQUIRED_METADATA {
        note_stale_temporary(&directory.join(name));
        if !directory.join(name).is_file() {
            problems.push(format!("missing cache metadata: {name}"));
        }
    }
    if !problems.is_empty() {
        return Ok(problems);
    }
    let artifacts = read_inventory::<ArtifactEntry>(&directory.join(ARTIFACTS_METADATA))?;
    let images = read_inventory::<ImageEntry>(&directory.join(OCI_METADATA))?;
    verify::validate(directory, &digest, &artifacts, &images)
}

/// Read a JSON array inventory, failing with a cache error when it is malformed.
fn read_inventory<T: serde::de::DeserializeOwned>(path: &Path) -> Result<Vec<T>, Error> {
    let text = fs::read_to_string(path).map_err(|source| Error::io(IoOp::Read, path, source))?;
    serde_json::from_str(&text)
        .map_err(|error| Error::Cache(format!("invalid inventory {}: {error}", path.display())))
}

/// Read and parse a JSON metadata file, recording a problem instead of failing.
pub(crate) fn read_json<T: serde::de::DeserializeOwned>(
    path: &Path,
    description: &str,
    problems: &mut Vec<String>,
) -> Option<T> {
    let text = match fs::read_to_string(path) {
        Ok(text) => text,
        Err(error) => {
            problems.push(format!("invalid {description}: {error}"));
            return None;
        }
    };
    match serde_json::from_str(&text) {
        Ok(value) => Some(value),
        Err(error) => {
            problems.push(format!("invalid {description}: {error}"));
            None
        }
    }
}

/// Warn when a temp file from an earlier run is found next to `path`.
pub(crate) fn note_stale_temporary(path: &Path) {
    let parent = path.parent().unwrap_or_else(|| Path::new("."));
    let name = path
        .file_name()
        .map_or_else(String::new, |name| name.to_string_lossy().into_owned());
    let temporary = parent.join(format!(".{name}.tmp"));
    if temporary.exists() {
        warn!(
            path = %temporary.display(),
            "stale temporary file from an interrupted run"
        );
    }
}

/// A verified generation and the inventory it satisfies.
#[derive(Debug, Clone)]
pub struct Verified {
    /// Directory of the verified generation.
    pub directory: PathBuf,
    /// Artifacts the generation holds and that matched their checksums.
    pub artifacts: Vec<ArtifactEntry>,
    /// OCI images the generation holds and whose layouts are valid.
    pub images: Vec<ImageEntry>,
}

#[cfg(test)]
mod tests {
    use super::*;

    fn sample_lock() -> LockFile {
        let path = Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml");
        LockFile::load(&path).expect("repository lock parses")
    }

    #[test]
    fn lock_digest_matches_the_python_toolchain() {
        // The digest keys the cache on disk, so it must stay byte-identical to
        // `python3 scripts/lock.py --lock versions.lock.yaml`, which prints
        // `lock_sha256=<digest>`. The expected value is computed rather than
        // pinned: adding a locked artifact or image must not fail this test,
        // a divergence between the two implementations must.
        let lock = sample_lock();
        let repository = Path::new(env!("CARGO_MANIFEST_DIR")).join("..");
        let output = std::process::Command::new("python3")
            .arg("scripts/lock.py")
            .arg("--lock")
            .arg("versions.lock.yaml")
            .current_dir(&repository)
            .output();
        let Ok(output) = output else {
            eprintln!("python3 is unavailable; the digest parity check is skipped");
            return;
        };
        assert!(output.status.success(), "scripts/lock.py failed");
        let stdout = String::from_utf8_lossy(&output.stdout);
        let expected = stdout
            .lines()
            .find_map(|line| line.strip_prefix("lock_sha256="))
            .expect("scripts/lock.py prints lock_sha256")
            .trim()
            .to_string();
        assert_eq!(lock_digest(&lock).expect("digest"), expected);
    }

    #[test]
    fn cache_dir_is_lock_keyed_under_locks() {
        let lock = sample_lock();
        let root = Path::new("/var/cache/k8labs");
        let digest = lock_digest(&lock).expect("digest");
        assert_eq!(
            cache_dir(root, &lock).expect("directory"),
            root.join("locks").join(&digest),
            "the cache directory is keyed by the lock digest"
        );
    }

    #[test]
    fn artifact_inventory_covers_bootstrap_only() {
        let lock = sample_lock();
        let inventory = artifact_inventory(&lock).expect("inventory");
        assert_eq!(inventory.len(), 3);
        assert_eq!(inventory[0].id, "cluster-api-hypervisor-v0.3.17-source");
        assert_eq!(
            inventory[1].cache_path,
            "manifests/cert-manager-v1.21.2.yaml"
        );
        assert!(guest_upgrade_inventory(&lock)
            .expect("guest inventory")
            .iter()
            .any(|item| item.id == "crun-1.29.1"));
    }

    #[test]
    fn oci_inventory_strips_tags_and_pins_digests() {
        let lock = sample_lock();
        let inventory = oci_inventory(&lock).expect("inventory");
        assert_eq!(inventory.len(), lock.oci_images.len());
        assert_eq!(
            inventory[0].reference,
            "kindest/node@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
        );
        assert_eq!(
            inventory[0].manifest_digest,
            "sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
        );
        assert_eq!(inventory[0].os(), "linux");
        assert_eq!(inventory[0].architecture(), "amd64");
        assert_eq!(
            inventory[1].reference,
            "ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:1bed4cf9a104e71c26a74fe89aa152fd600b6804f7b3959cf100d0124f079a10"
        );
    }

    #[test]
    fn kubernetes_upgrade_inventory_deduplicates_stage_artifacts() {
        let lock = sample_lock();
        let inventory = kubernetes_upgrade_inventory(&lock).expect("inventory");
        // Six stages, three artifacts each, no repeats.
        assert_eq!(inventory.len(), 18);
        let mut ids: Vec<&str> = inventory.iter().map(|item| item.id.as_str()).collect();
        ids.sort_unstable();
        ids.dedup();
        assert_eq!(ids.len(), inventory.len());
    }

    #[test]
    fn unsafe_cache_paths_are_rejected() {
        assert!(check_safe_cache_path("manifests/a.yaml", "x").is_ok());
        assert!(check_safe_cache_path("", "x").is_err());
        assert!(check_safe_cache_path("../escape", "x").is_err());
        assert!(check_safe_cache_path("/etc/passwd", "x").is_err());
        assert!(check_safe_cache_path("a/../b", "x").is_err());
    }

    #[test]
    fn sha256_helpers_agree() {
        assert_eq!(
            sha256_hex(b""),
            "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
        );
        assert_eq!(
            sha256_hex(b"abc"),
            "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
        );
        assert!(is_sha256(
            "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
        ));
        assert!(!is_sha256(
            "BA7816BF8F01CFEA414140DE5DAE2223B00361A396177A9CB410FF61F20015AD"
        ));
        assert!(!is_sha256("abc"));
    }

    #[test]
    fn sha256_file_reads_the_whole_file() {
        let directory = tempfile::tempdir().expect("temp dir");
        let path = directory.path().join("payload");
        fs::write(&path, b"abc").expect("write payload");
        assert_eq!(
            sha256_file(&path).expect("digest"),
            "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
        );
    }

    #[test]
    fn strip_tag_handles_registry_ports_and_plain_names() {
        assert_eq!(strip_tag("kindest/node:v1.0"), "kindest/node");
        assert_eq!(strip_tag("kindest/node"), "kindest/node");
        assert_eq!(strip_tag("busybox"), "busybox");
        assert_eq!(strip_tag("busybox:1"), "busybox");
        assert_eq!(
            strip_tag("registry.example.com:5000/team/app:v1"),
            "registry.example.com:5000/team/app"
        );
        assert_eq!(strip_tag("ghcr.io/a/b"), "ghcr.io/a/b");
    }

    #[test]
    fn atomic_write_replaces_the_destination() {
        let directory = tempfile::tempdir().expect("temp dir");
        let path = directory.path().join("file.txt");
        write_atomic(&path, b"first").expect("first write");
        write_atomic(&path, b"second").expect("second write");
        assert_eq!(fs::read_to_string(&path).expect("read"), "second");
        assert!(!directory.path().join(".file.txt.tmp").exists());
    }

    #[test]
    fn json_metadata_is_indented_and_newline_terminated() {
        let directory = tempfile::tempdir().expect("temp dir");
        let path = directory.path().join("list.json");
        let entries = vec![ArtifactEntry {
            id: "a".to_string(),
            cache_path: "a/b".to_string(),
            sha256: sha256_hex(b"x"),
            url: "https://example.com/x".to_string(),
        }];
        write_json_atomic(&path, &entries).expect("write json");
        let text = fs::read_to_string(&path).expect("read json");
        assert!(text.ends_with("]\n"), "text: {text}");
        assert!(text.contains("\"id\": \"a\""), "text: {text}");
        let parsed: Vec<ArtifactEntry> = serde_json::from_str(&text).expect("parses");
        assert_eq!(parsed, entries);
    }

    /// The repository lock, with every inventory emptied.
    ///
    /// Nothing is downloaded and nothing is pulled, which is what lets the
    /// progress contract be asserted without touching the network.
    fn empty_lock() -> LockFile {
        use serde_yaml::Value;

        let lock_path = Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml");
        let text = fs::read_to_string(&lock_path).expect("repository lock readable");
        let mut document: Value = serde_yaml::from_str(&text).expect("lock is YAML");
        let mapping = document.as_mapping_mut().expect("lock is a mapping");
        for key in [
            "artifacts",
            "oci_images",
            "guest_upgrade_artifacts",
            "kubernetes_upgrade_matrix",
        ] {
            mapping.insert(Value::String(key.to_string()), Value::Sequence(Vec::new()));
        }
        let emptied = serde_yaml::to_string(&document).expect("lock renders");
        LockFile::from_yaml_str(&emptied).expect("emptied lock parses")
    }

    #[test]
    fn populate_reports_the_download_then_the_pull_bars() {
        let directory = tempfile::tempdir().expect("temp dir");
        let lock = empty_lock();
        let manager = CacheManager::new(directory.path(), &lock).expect("manager");
        let collected = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
        let sink = {
            let collected = collected.clone();
            move |event: &json::JsonEvent| collected.lock().expect("lock").push(event.clone())
        };
        let reporter = crate::progress::Reporter::json(sink);
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .expect("runtime");
        let report = runtime
            .block_on(populate_with(&manager, &lock, false, &reporter))
            .expect("populate succeeds");
        assert_eq!(report.downloaded_artifacts, 0);
        let events = collected.lock().expect("lock").clone();
        let sequence: Vec<String> = events
            .iter()
            .map(|event| format!("{}:{}", event.operation, event.event))
            .collect();
        for expected in [
            "cache download:operation_start",
            "cache download:operation_end",
            "cache pull:operation_start",
            "cache pull:operation_end",
            "cache populate:operation_end",
        ] {
            assert!(
                sequence.iter().any(|entry| entry == expected),
                "missing {expected}: {sequence:?}"
            );
        }
        assert_eq!(events.last().expect("end").outcome.as_deref(), Some("ok"));
    }

    #[test]
    fn populate_reports_one_event_per_downloaded_artifact() {
        let collected = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
        let sink = {
            let collected = collected.clone();
            move |event: &json::JsonEvent| collected.lock().expect("lock").push(event.clone())
        };
        let reporter = crate::progress::Reporter::json(sink);
        let mut bar = reporter.start("cache download", Some(2));
        bar.done_item(&"first.yaml");
        bar.done_item(&"second.yaml");
        bar.finish("2 artifact(s) downloaded");
        let events = collected.lock().expect("lock").clone();
        let items: Vec<(String, Option<u64>)> = events
            .iter()
            .filter(|event| event.event == "operation_progress")
            .filter(|event| event.item.is_some())
            .map(|event| {
                (
                    event.item.clone().unwrap_or_default(),
                    event.progress.map(|progress| progress.position),
                )
            })
            .collect();
        assert_eq!(
            items,
            vec![
                ("first.yaml".to_string(), Some(1)),
                ("second.yaml".to_string(), Some(2)),
            ]
        );
        let rendered = events.last().expect("end").render().expect("renders");
        assert!(
            rendered.contains("\"event\":\"operation_end\""),
            "{rendered}"
        );
    }

    #[test]
    fn prune_removes_every_generation_except_the_active_one() {
        let directory = tempfile::tempdir().expect("temp dir");
        let locks = directory.path().join("locks");
        fs::create_dir_all(locks.join("active")).expect("active");
        fs::create_dir_all(locks.join("stale")).expect("stale");
        fs::create_dir_all(locks.join("older")).expect("older");
        let removed = prune_for_digest(directory.path(), "active", false).expect("prune");
        assert_eq!(removed.len(), 2);
        assert!(locks.join("active").is_dir());
        assert!(!locks.join("stale").exists());
        assert!(!locks.join("older").exists());
        assert!(prune_for_digest(directory.path(), "active", false)
            .expect("second prune")
            .is_empty());
    }

    #[test]
    fn prune_dry_run_keeps_generations() {
        let directory = tempfile::tempdir().expect("temp dir");
        let locks = directory.path().join("locks");
        fs::create_dir_all(locks.join("active")).expect("active");
        fs::create_dir_all(locks.join("stale")).expect("stale");
        let removed = prune_for_digest(directory.path(), "active", true).expect("prune");
        assert_eq!(removed.len(), 1);
        assert!(locks.join("stale").is_dir());
    }

    #[test]
    fn prune_without_a_lock_directory_is_a_no_op() {
        let directory = tempfile::tempdir().expect("temp dir");
        assert!(prune_for_digest(directory.path(), "active", false)
            .expect("prune")
            .is_empty());
    }

    #[test]
    fn inventory_rejects_a_mutable_reference() {
        let lock = LockFile::from_yaml_str(
            &fs::read_to_string(
                Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml"),
            )
            .expect("lock readable")
            .replace(
                "kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6",
                "kindest/node:1.37.0",
            ),
        );
        // The lock parser rejects this before the cache sees it.
        assert!(lock.is_err());
    }

    #[test]
    fn image_entry_platform_split_is_defensive() {
        let entry = ImageEntry {
            id: "x".to_string(),
            cache_path: "oci/x".to_string(),
            reference: "x@sha256:0".to_string(),
            manifest_digest: "sha256:0".to_string(),
            platform: "linux".to_string(),
        };
        assert_eq!(entry.os(), "");
        assert_eq!(entry.architecture(), "");
    }
}
