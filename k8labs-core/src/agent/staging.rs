//! Staging of the baked images and firmware beneath the HostAgent state root.
//!
//! This is a faithful port of `stage_artifacts()` in `scripts/host_agent.py`.
//! The HostAgent runs in a read-only container, so every input it reads is a
//! host path mounted into it. Staging copies the build outputs to stable,
//! agent-owned paths and records their digest so the manager can detect a
//! half-written or replaced image.
//!
//! ```text
//! <root>/state/
//! ├── images/<artifact>.qcow2   0600, one per baked image
//! ├── firmware/CLOUDHV.fd       0600
//! ├── vms/                      agent-owned VM state
//! └── manifest.json            0600, {"images": {...}, "firmware": {...}}
//! ```
//!
//! Each copy goes through `<target>.tmp` and is renamed into place, so a reader
//! never observes a partial file. The manifest key is the manager-facing
//! artifact reference (`/host-state/images/<file name>`), while `path` is the
//! real host path the agent mounts.

use std::collections::BTreeMap;
use std::fs;
use std::io::Read as _;
use std::os::unix::fs::PermissionsExt as _;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use sha2::{Digest, Sha256};
use tracing::{debug, info};

use super::tls::make_private;
use crate::error::{Error, IoOp};

/// Directory, relative to the build root, holding baked images.
pub const BUILD_DIR: &str = "build";
/// Firmware file name produced by the image build.
pub const FIRMWARE_FILE: &str = "CLOUDHV.fd";
/// Base image that is never staged: the agent rolls back to a baked image.
pub const EXCLUDED_IMAGE: &str = "fedora-cloud-base.qcow2";
/// Suffix of the extension the manager-facing image key uses.
pub const IMAGE_EXTENSION: &str = "qcow2";
/// Manager-facing prefix of every staged image key.
pub const HOST_STATE_IMAGES: &str = "/host-state/images";
/// File name of the staged artifact manifest.
pub const MANIFEST_FILE: &str = "manifest.json";

/// One staged artefact: where it is and what it hashes to.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct StagedEntry {
    /// Absolute host path of the staged copy.
    pub path: String,
    /// Lowercase hexadecimal SHA-256 of the staged copy.
    pub sha256: String,
}

/// The staged artifact manifest the agent reads.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct ArtifactManifest {
    /// Staged images, keyed by their manager-facing reference.
    pub images: BTreeMap<String, StagedEntry>,
    /// The staged firmware.
    pub firmware: StagedEntry,
}

/// Absolute paths of the staged tree, as `stage_artifacts` reports them.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct StagedPaths {
    /// `<root>/state`.
    pub state: PathBuf,
    /// `<root>/state/images`.
    pub images: PathBuf,
    /// `<root>/state/firmware`.
    pub firmware: PathBuf,
    /// `<root>/state/vms`.
    pub vms: PathBuf,
    /// `<root>/state/manifest.json`.
    pub manifest: PathBuf,
}

impl StagedPaths {
    /// Lay out the staged tree beneath `<root>/state`.
    #[must_use]
    pub fn under(root: &Path) -> Self {
        let state = root.join("state");
        Self {
            images: state.join("images"),
            firmware: state.join("firmware"),
            vms: state.join("vms"),
            manifest: state.join(MANIFEST_FILE),
            state,
        }
    }

    /// The four directories the installer creates with mode `0700`.
    #[must_use]
    pub fn directories(&self) -> [&Path; 3] {
        [&self.images, &self.firmware, &self.vms]
    }
}

/// The manager-facing artifact key of a staged image.
#[must_use]
pub fn image_reference(name: &str) -> String {
    format!("{HOST_STATE_IMAGES}/{name}")
}

/// Baked QCOW2 images under `<build_root>/build`, in sorted file-name order.
///
/// `fedora-cloud-base.qcow2` is the upstream image, not a rollback target, so
/// it is never staged. When `<build_root>/build` does not exist, `<build_root>`
/// itself is read, which lets a caller staged an already-collected directory.
#[must_use]
pub fn discover_source_images(build_root: &Path) -> Vec<PathBuf> {
    let nested = build_root.join(BUILD_DIR);
    let directory = if nested.is_dir() {
        nested
    } else {
        build_root.to_path_buf()
    };
    let Ok(entries) = fs::read_dir(&directory) else {
        return Vec::new();
    };
    let mut names: Vec<String> = entries
        .filter_map(Result::ok)
        .filter(|entry| entry.path().is_file())
        .map(|entry| entry.file_name().to_string_lossy().into_owned())
        .filter(|name| name.ends_with(&format!(".{IMAGE_EXTENSION}")) && name != EXCLUDED_IMAGE)
        .collect();
    names.sort();
    names.into_iter().map(|name| directory.join(name)).collect()
}

/// The directory `stage_artifacts` reads its inputs from.
fn discover_build_dir(build_root: &Path) -> PathBuf {
    let nested = build_root.join(BUILD_DIR);
    if nested.is_dir() {
        nested
    } else {
        build_root.to_path_buf()
    }
}

/// Hexadecimal SHA-256 of a file's bytes.
///
/// # Errors
///
/// Returns [`Error::Io`] when the file cannot be read.
pub fn sha256_file(path: &Path) -> Result<String, Error> {
    let mut file = fs::File::open(path).map_err(|source| Error::io(IoOp::Read, path, source))?;
    let mut digest = Sha256::new();
    let mut buffer = vec![0_u8; 1024 * 1024];
    loop {
        let read = file
            .read(&mut buffer)
            .map_err(|source| Error::io(IoOp::Read, path, source))?;
        if read == 0 {
            break;
        }
        digest.update(&buffer[..read]);
    }
    Ok(format!("{:x}", digest.finalize()))
}

/// Copy `source` to `target` through `<target>.tmp`, mode `0600`.
fn stage_file(source: &Path, target: &Path) -> Result<(), Error> {
    let temporary = target.with_extension(format!(
        "{}.tmp",
        target
            .extension()
            .map(|extension| extension.to_string_lossy().into_owned())
            .unwrap_or_default()
    ));
    fs::copy(source, &temporary).map_err(|error| Error::io(IoOp::Write, &temporary, error))?;
    make_private(&temporary)?;
    fs::rename(&temporary, target).map_err(|source| Error::io(IoOp::Write, target, source))
}

/// Write `manifest` to `target` through `<target>.tmp`, mode `0600`.
fn write_manifest(target: &Path, manifest: &ArtifactManifest) -> Result<(), Error> {
    let rendered = serde_json::to_string(manifest).map_err(|error| {
        Error::Agent(format!("failed to render the artifact manifest: {error}"))
    })?;
    let temporary = target.with_extension("tmp");
    fs::write(&temporary, format!("{rendered}\n"))
        .map_err(|source| Error::io(IoOp::Write, &temporary, source))?;
    make_private(&temporary)?;
    fs::rename(&temporary, target).map_err(|source| Error::io(IoOp::Write, target, source))
}

/// Stage every baked image and the firmware beneath `<root>/state`.
///
/// # Errors
///
/// Returns [`Error::Agent`] when no baked image or firmware exists, and
/// [`Error::Io`] when a directory or file cannot be created or copied.
pub fn stage_artifacts(root: &Path, build_root: &Path) -> Result<StagedPaths, Error> {
    let source_images = discover_source_images(build_root);
    if source_images.is_empty() {
        return Err(Error::Agent(
            "no baked QCOW2 images found under build/".to_string(),
        ));
    }
    let source_firmware = discover_build_dir(build_root).join(FIRMWARE_FILE);
    require_regular(&source_firmware, "firmware")?;
    for image in &source_images {
        require_regular(image, "baked base image")?;
    }

    let staged = StagedPaths::under(root);
    for directory in staged.directories() {
        fs::create_dir_all(directory)
            .map_err(|source| Error::io(IoOp::CreateDir, directory, source))?;
        fs::set_permissions(directory, fs::Permissions::from_mode(0o700))
            .map_err(|source| Error::io(IoOp::Write, directory, source))?;
    }

    let firmware_target = staged.firmware.join(FIRMWARE_FILE);
    for (source, target) in source_images
        .iter()
        .map(|source| (source, staged.images.join(file_name(source))))
        .chain(std::iter::once((&source_firmware, firmware_target.clone())))
    {
        stage_file(source, &target)?;
    }

    let mut images = BTreeMap::new();
    for source in &source_images {
        let name = file_name(source);
        let target = staged.images.join(&name);
        images.insert(
            image_reference(&name),
            StagedEntry {
                path: target.display().to_string(),
                sha256: sha256_file(&target)?,
            },
        );
    }
    let manifest = ArtifactManifest {
        images,
        firmware: StagedEntry {
            path: firmware_target.display().to_string(),
            sha256: sha256_file(&firmware_target)?,
        },
    };
    write_manifest(&staged.manifest, &manifest)?;
    debug!(
        manifest = %staged.manifest.display(),
        "staged HostAgent artifacts"
    );
    Ok(staged)
}

fn file_name(path: &Path) -> String {
    path.file_name()
        .map(|name| name.to_string_lossy().into_owned())
        .unwrap_or_default()
}

fn require_regular(path: &Path, description: &str) -> Result<(), Error> {
    if path.is_file() {
        return Ok(());
    }
    Err(Error::Agent(format!(
        "{description} is not a regular file: {}",
        path.display()
    )))
}

/// Read `<root>/state/manifest.json`.
///
/// # Errors
///
/// Returns [`Error::Agent`] when the manifest is missing or malformed.
pub fn read_manifest(root: &Path) -> Result<ArtifactManifest, Error> {
    let path = StagedPaths::under(root).manifest;
    let source = fs::read_to_string(&path).map_err(|source| {
        if source.kind() == std::io::ErrorKind::NotFound {
            Error::Agent(format!(
                "missing staged artifact manifest: {}; run `k8labs agent install` first",
                path.display()
            ))
        } else {
            Error::io(IoOp::Read, &path, source)
        }
    })?;
    serde_json::from_str(&source)
        .map_err(|error| Error::Agent(format!("invalid staged artifact manifest: {error}")))
}

/// Verify that every staged image in the manifest matches its bytes.
///
/// # Errors
///
/// Returns [`Error::Io`] when a listed file cannot be read.
pub fn verify_staged_artifacts(root: &Path) -> Result<Vec<String>, Error> {
    let manifest = match read_manifest(root) {
        Ok(manifest) => manifest,
        Err(error) => return Ok(vec![error.to_string()]),
    };
    let mut problems = Vec::new();
    for (key, entry) in &manifest.images {
        verify_entry(key, entry, &mut problems)?;
    }
    verify_entry("firmware", &manifest.firmware, &mut problems)?;
    info!(problems = problems.len(), "verified staged artifacts");
    Ok(problems)
}

fn verify_entry(key: &str, entry: &StagedEntry, problems: &mut Vec<String>) -> Result<(), Error> {
    let path = Path::new(&entry.path);
    if !path.is_file() {
        problems.push(format!("missing staged image for {key}: {}", entry.path));
        return Ok(());
    }
    if sha256_file(path)? != entry.sha256 {
        problems.push(format!(
            "staged image hash mismatch for {key}: {}",
            entry.path
        ));
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn baked_tree(root: &Path) -> PathBuf {
        let build = root.join(BUILD_DIR);
        fs::create_dir_all(&build).expect("build directory");
        fs::write(build.join("k8labs-base.qcow2"), b"base image bytes").expect("base image");
        fs::write(build.join("k8labs-custom-kernel.qcow2"), b"kernel image").expect("kernel");
        fs::write(build.join("fedora-cloud-base.qcow2"), b"upstream").expect("upstream");
        fs::write(build.join(FIRMWARE_FILE), b"firmware bytes").expect("firmware");
        fs::write(build.join("notes.txt"), b"ignored").expect("notes");
        root.to_path_buf()
    }

    fn mode(path: &Path) -> u32 {
        fs::metadata(path).expect("metadata").permissions().mode() & 0o777
    }

    #[test]
    fn discover_skips_the_upstream_image_and_non_qcow2_files() {
        let directory = tempfile::tempdir().expect("temp dir");
        baked_tree(directory.path());
        let images: Vec<String> = discover_source_images(directory.path())
            .iter()
            .map(|path| file_name(path))
            .collect();
        assert_eq!(
            images,
            vec![
                "k8labs-base.qcow2".to_string(),
                "k8labs-custom-kernel.qcow2".to_string()
            ]
        );
        assert!(discover_source_images(Path::new("/nonexistent")).is_empty());
    }

    #[test]
    fn staging_copies_and_records_a_manifest() {
        let directory = tempfile::tempdir().expect("temp dir");
        baked_tree(directory.path());
        let root = directory.path().join("agent");
        let staged = stage_artifacts(&root, directory.path()).expect("staging succeeds");

        assert_eq!(staged.state, root.join("state"));
        for directory in staged.directories() {
            assert!(directory.is_dir(), "{} must exist", directory.display());
            assert_eq!(mode(directory), 0o700);
        }
        let base = staged.images.join("k8labs-base.qcow2");
        assert_eq!(fs::read(&base).expect("staged base"), b"base image bytes");
        assert_eq!(mode(&base), 0o600);
        let firmware = staged.firmware.join(FIRMWARE_FILE);
        assert_eq!(
            fs::read(&firmware).expect("staged firmware"),
            b"firmware bytes"
        );
        assert_eq!(mode(&firmware), 0o600);
        assert_eq!(mode(&staged.manifest), 0o600);
        assert!(
            !staged.images.join(EXCLUDED_IMAGE).exists(),
            "the upstream image is never staged"
        );
        assert!(
            !staged.images.join("notes.txt").exists(),
            "only QCOW2 images are staged"
        );
        let leftovers: Vec<_> = fs::read_dir(&staged.images)
            .expect("images")
            .filter_map(Result::ok)
            .map(|entry| entry.file_name().to_string_lossy().into_owned())
            .filter(|name| name.ends_with(".tmp"))
            .collect();
        assert!(leftovers.is_empty(), "leftovers: {leftovers:?}");

        let manifest = read_manifest(&root).expect("manifest");
        assert_eq!(manifest.images.len(), 2);
        let entry = manifest
            .images
            .get("/host-state/images/k8labs-base.qcow2")
            .expect("base image key");
        assert_eq!(entry.path, base.display().to_string());
        assert_eq!(
            entry.sha256,
            sha256_file(&base).expect("base digest"),
            "the manifest records the staged bytes"
        );
        assert_eq!(manifest.firmware.path, firmware.display().to_string());
        let rendered = fs::read_to_string(&staged.manifest).expect("manifest text");
        let base_sha = sha256_file(&base).expect("base digest");
        let kernel_sha =
            sha256_file(&staged.images.join("k8labs-custom-kernel.qcow2")).expect("kernel digest");
        let firmware_sha = sha256_file(&firmware).expect("firmware digest");
        let expected = format!(
            concat!(
                "{{\"images\":{{",
                "\"/host-state/images/k8labs-base.qcow2\":{{\"path\":\"{}\",\"sha256\":\"{}\"}},",
                "\"/host-state/images/k8labs-custom-kernel.qcow2\":{{\"path\":\"{}\",\"sha256\":\"{}\"}}",
                "}},",
                "\"firmware\":{{\"path\":\"{}\",\"sha256\":\"{}\"}}}}",
                "\n"
            ),
            base.display(),
            base_sha,
            staged.images.join("k8labs-custom-kernel.qcow2").display(),
            kernel_sha,
            firmware.display(),
            firmware_sha,
        );
        assert_eq!(rendered, expected);
        assert_eq!(
            sha256_file(&base).expect("hash"),
            manifest.images["/host-state/images/k8labs-base.qcow2"].sha256
        );
        assert!(verify_staged_artifacts(&root).expect("verify").is_empty());
    }

    #[test]
    fn staging_overwrites_a_existing_copy() {
        let directory = tempfile::tempdir().expect("temp dir");
        baked_tree(directory.path());
        let root = directory.path().join("agent");
        stage_artifacts(&root, directory.path()).expect("first staging");
        fs::write(
            directory.path().join(BUILD_DIR).join("k8labs-base.qcow2"),
            b"rebuilt base image",
        )
        .expect("rewrite image");
        let staged = stage_artifacts(&root, directory.path()).expect("second staging");
        assert_eq!(
            fs::read(staged.images.join("k8labs-base.qcow2")).expect("base"),
            b"rebuilt base image"
        );
        let manifest = read_manifest(&root).expect("manifest");
        assert_eq!(
            manifest.images["/host-state/images/k8labs-base.qcow2"].sha256,
            sha256_file(&staged.images.join("k8labs-base.qcow2")).expect("hash")
        );
    }

    #[test]
    fn missing_build_outputs_are_reported() {
        let directory = tempfile::tempdir().expect("temp dir");
        let error = stage_artifacts(&directory.path().join("agent"), directory.path())
            .expect_err("no images");
        assert!(
            error.to_string().contains("no baked QCOW2 images found"),
            "{error}"
        );

        let build = directory.path().join(BUILD_DIR);
        fs::create_dir_all(&build).expect("build");
        fs::write(build.join("k8labs-base.qcow2"), b"base").expect("image");
        let error = stage_artifacts(&directory.path().join("agent"), directory.path())
            .expect_err("no firmware");
        assert!(
            error.to_string().contains("firmware is not a regular file"),
            "{error}"
        );
    }

    #[test]
    fn tampered_staged_image_is_detected() {
        let directory = tempfile::tempdir().expect("temp dir");
        baked_tree(directory.path());
        let root = directory.path().join("agent");
        let staged = stage_artifacts(&root, directory.path()).expect("staging succeeds");
        fs::write(staged.images.join("k8labs-base.qcow2"), b"tampered").expect("tamper");
        let problems = verify_staged_artifacts(&root).expect("verify");
        assert_eq!(problems.len(), 1, "{problems:?}");
        assert!(problems[0].contains("hash mismatch"), "{problems:?}");
        fs::remove_file(staged.firmware.join(FIRMWARE_FILE)).expect("remove firmware");
        let problems = verify_staged_artifacts(&root).expect("verify");
        assert!(
            problems.iter().any(|problem| problem.contains("firmware")),
            "{problems:?}"
        );

        let error = verify_staged_artifacts(&directory.path().join("empty")).expect("verify");
        assert!(
            error[0].contains("missing staged artifact manifest"),
            "{error:?}"
        );
    }
}
