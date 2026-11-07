//! OCI image population through `skopeo`, with layout validation.
//!
//! Ported from `scripts/cache.py::populate_oci_image`. An image is copied into
//! a staging directory under the generation, validated as an OCI layout, and
//! only then moved into its final `oci/<id>` path. A failed pull therefore
//! never replaces a good layout, and the staging directory is removed whether
//! the pull succeeds or fails.
//!
//! The copy is always pinned by digest, so `--override-os`/`--override-arch`
//! can select the locked platform without ever resolving a mutable tag.
//! `skopeo` runs through [`crate::exec`], so a hung registry request is killed
//! at the configured deadline and the captured stderr is reported verbatim.

use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;

use tracing::{debug, info};

use super::{verify, ImageEntry, STAGING_DIR};
use crate::error::{Error, IoOp};
use crate::exec::{execute, ExecError, ExecOptions};

/// Default `skopeo` binary used when none is configured.
pub const SKOPEO: &str = "skopeo";

/// Ceiling for one registry pull, including layer downloads.
pub const DEFAULT_TIMEOUT: Duration = Duration::from_secs(3_600);

/// What an image population attempt did.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Outcome {
    /// A valid layout was already installed; nothing was pulled.
    Present,
    /// The image was pulled and installed.
    Pulled,
}

/// Ensure `item` is installed as a valid OCI layout under `directory`.
///
/// # Errors
///
/// Returns [`Error::Cache`] when `skopeo` is missing, exits non-zero, or
/// produces a layout that does not match the lock, and [`Error::Io`] when the
/// final move fails.
pub async fn populate(
    directory: &Path,
    item: &ImageEntry,
    force: bool,
    binary: Option<&Path>,
    timeout: Duration,
) -> Result<Outcome, Error> {
    let destination = directory.join(&item.cache_path);
    if !force && destination.is_dir() {
        let problems = verify::validate_layout(item, &destination);
        if problems.is_empty() {
            debug!(id = item.id, path = %destination.display(), "OCI layout already valid");
            return Ok(Outcome::Present);
        }
        info!(
            id = item.id,
            path = %destination.display(),
            problems = problems.len(),
            "cached OCI layout is not valid; pulling again"
        );
    }

    let staging_root = directory.join(STAGING_DIR);
    fs::create_dir_all(&staging_root)
        .map_err(|source| Error::io(IoOp::CreateDir, &staging_root, source))?;
    let stage = unique_stage(&staging_root, &item.id);
    let layout = stage.join("layout");
    // `skopeo oci:<path>:<tag>` requires `<path>` to exist: it opens the
    // directory rather than creating it, so the layout directory is made here.
    fs::create_dir_all(&layout).map_err(|source| Error::io(IoOp::CreateDir, &layout, source))?;
    let binary = binary.map_or_else(|| PathBuf::from(SKOPEO), Path::to_path_buf);
    let result = copy(&binary, item, &layout, timeout)
        .await
        .and_then(|()| {
            let problems = verify::validate_layout(item, &layout);
            if problems.is_empty() {
                Ok(())
            } else {
                Err(Error::Cache(problems.join("; ")))
            }
        })
        .and_then(|()| install(&layout, &destination));
    if let Err(error) = fs::remove_dir_all(&stage) {
        debug!(path = %stage.display(), error = %error, "failed to clean OCI staging directory");
    }
    result?;
    info!(id = item.id, reference = item.reference, path = %destination.display(), "OCI image pulled");
    Ok(Outcome::Pulled)
}

/// A staging directory name unique to this process and image.
fn unique_stage(staging_root: &Path, id: &str) -> PathBuf {
    let safe_id: String = id
        .chars()
        .map(|character| {
            if character.is_ascii_alphanumeric() || character == '-' || character == '_' {
                character
            } else {
                '-'
            }
        })
        .collect();
    staging_root.join(format!("{safe_id}-{}", std::process::id()))
}

/// Run `skopeo copy --override-os <os> --override-arch <arch> docker://<ref> oci:<dest>:<id>`.
async fn copy(
    binary: &Path,
    item: &ImageEntry,
    layout: &Path,
    timeout: Duration,
) -> Result<(), Error> {
    let arguments = copy_arguments(item, layout);
    let options = ExecOptions::new().with_timeout(timeout);
    execute(binary.as_os_str(), arguments, &options)
        .await
        .map(|_| ())
        .map_err(|error| match error {
            ExecError::Spawn { reason, .. } if reason.contains("No such file") => {
                Error::Cache(format!("required command not found: {}", binary.display()))
            }
            other => Error::Cache(format!(
                "command failed ({}): {}",
                render(binary, item),
                other
            )),
        })
}

/// The command line shown in an error, without the staging path noise.
fn render(binary: &Path, item: &ImageEntry) -> String {
    format!(
        "{} copy --override-os {} --override-arch {} docker://{} oci:<stage>:{}",
        binary.display(),
        item.os(),
        item.architecture(),
        item.reference,
        item.id
    )
}

/// Move the staged layout into place, replacing any previous copy.
fn install(layout: &Path, destination: &Path) -> Result<(), Error> {
    if destination.exists() {
        fs::remove_dir_all(destination)
            .map_err(|source| Error::io(IoOp::Remove, destination, source))?;
    }
    if let Some(parent) = destination.parent() {
        fs::create_dir_all(parent).map_err(|source| Error::io(IoOp::CreateDir, parent, source))?;
    }
    match fs::rename(layout, destination) {
        Ok(()) => Ok(()),
        // The staged layout can sit on a different filesystem from the final
        // path when the cache root is a mount point, where a rename is `EXDEV`.
        Err(error) if error.raw_os_error() == Some(EXDEV) => {
            copy_tree(layout, destination)?;
            fs::remove_dir_all(layout.parent().unwrap_or_else(|| Path::new(".")))
                .map_err(|source| Error::io(IoOp::Remove, layout, source))
        }
        Err(error) => Err(Error::io(IoOp::Write, destination, error)),
    }
}

/// `EXDEV`: a rename across mounts.
const EXDEV: i32 = 18;

/// Copy a directory tree recursively, used only when a rename crosses mounts.
fn copy_tree(source: &Path, destination: &Path) -> Result<(), Error> {
    fs::create_dir_all(destination)
        .map_err(|error| Error::io(IoOp::CreateDir, destination, error))?;
    let entries = fs::read_dir(source).map_err(|error| Error::io(IoOp::Read, source, error))?;
    for entry in entries {
        let entry = entry.map_err(|error| Error::io(IoOp::Read, source, error))?;
        let path = entry.path();
        let target = destination.join(entry.file_name());
        if path.is_dir() {
            copy_tree(&path, &target)?;
        } else {
            fs::copy(&path, &target).map_err(|error| Error::io(IoOp::Read, &path, error))?;
        }
    }
    Ok(())
}

/// Arguments `skopeo` receives for one copy, exposed for tests.
#[must_use]
pub fn copy_arguments(item: &ImageEntry, layout: &Path) -> Vec<String> {
    vec![
        "copy".to_string(),
        "--override-os".to_string(),
        item.os().to_string(),
        "--override-arch".to_string(),
        item.architecture().to_string(),
        format!("docker://{}", item.reference),
        format!("oci:{}:{}", layout.display(), item.id),
    ]
}

#[cfg(test)]
mod tests {
    use super::*;

    fn image() -> ImageEntry {
        ImageEntry {
            id: "kind-node".to_string(),
            cache_path: "oci/kind-node".to_string(),
            reference: "kindest/node@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
                .to_string(),
            manifest_digest:
                "sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
                    .to_string(),
            platform: "linux/amd64".to_string(),
        }
    }

    #[test]
    fn copy_arguments_pin_the_platform_and_digest() {
        assert_eq!(
            copy_arguments(&image(), Path::new("/cache/.staging/x/layout")),
            vec![
                "copy".to_string(),
                "--override-os".to_string(),
                "linux".to_string(),
                "--override-arch".to_string(),
                "amd64".to_string(),
                "docker://kindest/node@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6"
                    .to_string(),
                "oci:/cache/.staging/x/layout:kind-node".to_string(),
            ]
        );
    }

    #[test]
    fn unique_stage_sanitises_the_id() {
        let stage = unique_stage(Path::new("/cache/.staging"), "ghcr.io/a/b:tag");
        let name = stage
            .file_name()
            .expect("stage name")
            .to_string_lossy()
            .into_owned();
        assert!(name.starts_with("ghcr-io-a-b-tag-"), "name: {name}");
        assert_eq!(stage.parent(), Some(Path::new("/cache/.staging")));
    }

    #[test]
    fn install_replaces_an_existing_layout() {
        let work = tempfile::tempdir().expect("temp dir");
        let layout = work.path().join("stage/layout");
        fs::create_dir_all(&layout).expect("stage");
        fs::write(layout.join("oci-layout"), b"{}").expect("write marker");
        let destination = work.path().join("oci/kind-node");
        fs::create_dir_all(&destination).expect("existing");
        fs::write(destination.join("stale"), b"old").expect("write stale");
        install(&layout, &destination).expect("install");
        assert!(destination.join("oci-layout").is_file());
        assert!(!destination.join("stale").exists());
    }

    #[tokio::test]
    async fn populate_reports_a_missing_skopeo() {
        let cache = tempfile::tempdir().expect("temp dir");
        let error = populate(
            cache.path(),
            &image(),
            false,
            Some(Path::new("/nonexistent/skopeo")),
            Duration::from_secs(5),
        )
        .await
        .expect_err("missing skopeo must fail");
        assert!(
            error.to_string().contains("required command not found"),
            "{error}"
        );
        assert!(!cache.path().join("oci/kind-node").exists());
        // The staging directory is cleaned up even when the copy fails.
        let staging = cache.path().join(STAGING_DIR);
        let leftovers = fs::read_dir(&staging).map_or(0, |entries| entries.count());
        assert_eq!(leftovers, 0);
    }

    #[tokio::test]
    async fn populate_creates_the_layout_directory_before_the_copy() {
        let cache = tempfile::tempdir().expect("temp dir");
        // `skopeo oci:<path>:<tag>` opens `<path>`, so it must already exist.
        let fake = cache.path().join("record-skopeo");
        fs::write(
            &fake,
            "#!/bin/sh\n\
             for last; do :; done\n\
             layout=${last#oci:}\n\
             layout=${layout%:*}\n\
             [ -d \"$layout\" ] || { echo \"missing layout dir $layout\" >&2; exit 7; }\n\
             exit 1\n",
        )
        .expect("write fake");
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt as _;
            fs::set_permissions(&fake, fs::Permissions::from_mode(0o755)).expect("chmod");
        }
        let error = populate(
            cache.path(),
            &image(),
            false,
            Some(&fake),
            Duration::from_secs(10),
        )
        .await
        .expect_err("the fake always fails");
        assert!(
            !error.to_string().contains("missing layout dir"),
            "the layout directory was not created: {error}"
        );
    }

    #[tokio::test]
    async fn populate_reports_a_failing_skopeo() {
        let cache = tempfile::tempdir().expect("temp dir");
        let fake = cache.path().join("fake-skopeo");
        fs::write(&fake, "#!/bin/sh\necho 'manifest unknown' >&2\nexit 1\n").expect("write fake");
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt as _;
            fs::set_permissions(&fake, fs::Permissions::from_mode(0o755)).expect("chmod");
        }
        let error = populate(
            cache.path(),
            &image(),
            false,
            Some(&fake),
            Duration::from_secs(10),
        )
        .await
        .expect_err("failing skopeo must fail");
        let message = error.to_string();
        assert!(message.contains("command failed"), "{message}");
        assert!(message.contains("manifest unknown"), "{message}");
        assert!(!cache.path().join("oci/kind-node").exists());
    }

    #[tokio::test]
    async fn populate_skips_a_valid_existing_layout() {
        let cache = tempfile::tempdir().expect("temp dir");
        let layout = cache.path().join(&image().cache_path);
        let digest = super::super::verify::tests_support::build_layout(&layout, "linux/amd64");
        let mut item = image();
        item.manifest_digest = digest;
        let outcome = populate(
            cache.path(),
            &item,
            false,
            Some(Path::new("/nonexistent/skopeo")),
            Duration::from_secs(5),
        )
        .await
        .expect("an existing valid layout is not pulled again");
        assert_eq!(outcome, Outcome::Present);
    }
}
