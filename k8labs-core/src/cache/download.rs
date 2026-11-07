//! Artifact download with checksum verification and atomic installation.
//!
//! Ported from `scripts/cache.py::_download`. The body is written to a sibling
//! `.tmp` file while it is hashed, so a partial transfer never appears at the
//! destination, and a checksum mismatch deletes the temporary file instead of
//! installing corrupt bytes. Only an HTTPS transfer whose digest matches the
//! lock is renamed into place.
//!
//! Transfers run through [`crate::exec`], the same supervisor the rest of the
//! CLI uses, so a download gets the timeout, the separated capture, and the
//! secret redaction every other tool invocation gets. `curl` is chosen over a
//! linked HTTP client because the bootstrap already assumes it and because the
//! streaming body never has to be buffered for hashing: `curl` writes the file
//! and [`sha256_file`] hashes it afterwards from disk.

use std::fs;
use std::path::{Path, PathBuf};
use std::time::Duration;

use tracing::{debug, info};

use super::{sha256_file, ArtifactEntry};
use crate::error::{Error, IoOp};
use crate::exec::{execute, ExecError, ExecOptions};

/// Default `curl` binary used when none is configured.
pub const CURL: &str = "curl";

/// Ceiling for one artifact transfer.
pub const DEFAULT_TIMEOUT: Duration = Duration::from_secs(1_800);

/// Proxy environment variables forwarded to the downloader so a lab host can
/// reach a mirror through a corporate proxy.
const PROXY_VARIABLES: [&str; 5] = [
    "HTTPS_PROXY",
    "https_proxy",
    "HTTP_PROXY",
    "http_proxy",
    "NO_PROXY",
];

/// What a download attempt did.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Outcome {
    /// The artifact was already present and verified; nothing was transferred.
    Present,
    /// The artifact was downloaded and installed.
    Fetched {
        /// Size of the installed file in bytes.
        bytes: u64,
    },
}

/// Ensure `item` exists under `directory` with the locked checksum.
///
/// # Errors
///
/// Returns [`Error::Cache`] when the transfer fails or the digest does not
/// match the lock, and [`Error::Io`] when the destination cannot be written.
pub async fn download(
    directory: &Path,
    item: &ArtifactEntry,
    force: bool,
) -> Result<Outcome, Error> {
    download_with(directory, item, force, CURL, DEFAULT_TIMEOUT).await
}

/// [`download`] with an explicit `curl` binary and deadline, for tests and for
/// configurations that pin a versioned `curl`.
///
/// # Errors
///
/// As [`download`].
pub async fn download_with(
    directory: &Path,
    item: &ArtifactEntry,
    force: bool,
    curl: &str,
    timeout: Duration,
) -> Result<Outcome, Error> {
    let destination = directory.join(&item.cache_path);
    if destination.is_file() && !force {
        let existing = sha256_file(&destination)?;
        if existing == item.sha256 {
            debug!(id = item.id, path = %destination.display(), "artifact already verified");
            return Ok(Outcome::Present);
        }
        info!(
            id = item.id,
            path = %destination.display(),
            "cached artifact does not match the lock; re-downloading"
        );
    }
    // A temporary left by an interrupted run must never be reused.
    let temporary = temporary_path(&destination);
    remove_if_present(&temporary);
    if let Some(parent) = destination.parent() {
        fs::create_dir_all(parent).map_err(|source| Error::io(IoOp::CreateDir, parent, source))?;
    }

    let options = curl_options(timeout);
    if let Err(error) = execute(&curl, curl_arguments(&item.url, &temporary), &options).await {
        remove_if_present(&temporary);
        return Err(Error::Cache(format!(
            "failed to download {}: {}",
            item.id,
            describe(&error, curl)
        )));
    }

    let digest = sha256_file(&temporary)?;
    if digest != item.sha256 {
        remove_if_present(&temporary);
        return Err(Error::Cache(format!(
            "checksum mismatch while downloading {}: got {digest}, want {}",
            item.id, item.sha256
        )));
    }
    let bytes = fs::metadata(&temporary)
        .map_err(|source| Error::io(IoOp::Read, &temporary, source))?
        .len();
    fs::rename(&temporary, &destination)
        .map_err(|source| Error::io(IoOp::Write, &destination, source))?;
    info!(id = item.id, bytes, path = %destination.display(), "artifact downloaded");
    Ok(Outcome::Fetched { bytes })
}

/// Sibling temporary path used while a body is streamed to disk.
fn temporary_path(destination: &Path) -> PathBuf {
    let name = destination
        .file_name()
        .map_or_else(String::new, |name| name.to_string_lossy().into_owned());
    destination.with_file_name(format!(".{name}.tmp"))
}

fn remove_if_present(path: &Path) {
    if let Err(error) = fs::remove_file(path) {
        if error.kind() != std::io::ErrorKind::NotFound {
            debug!(path = %path.display(), error = %error, "failed to remove temporary download");
        }
    }
}

/// Render one operator-facing failure from [`crate::exec`].
fn describe(error: &ExecError, curl: &str) -> String {
    match error {
        ExecError::Spawn { reason, .. } if reason.contains("No such file") => {
            format!("required command not found: {curl}")
        }
        other => other.to_string(),
    }
}

/// Options for one transfer: a deadline and the proxy environment.
///
/// `curl` must never see stdin, so the options leave it closed; the exec
/// supervisor defaults to an empty stdin for every invocation.
#[must_use]
pub fn curl_options(timeout: Duration) -> ExecOptions {
    let mut options = ExecOptions::new().with_timeout(timeout);
    for variable in PROXY_VARIABLES {
        if let Some(value) = std::env::var_os(variable) {
            options = options.with_env(variable, value);
        }
    }
    options
}

/// Arguments the downloader passes to `curl` for `url`.
///
/// `--location` follows the release-asset redirects GitHub uses and `--fail`
/// turns an HTTP error status into a non-zero exit instead of an HTML error
/// page installed as the artifact.
#[must_use]
pub fn curl_arguments(url: &str, destination: &Path) -> Vec<String> {
    vec![
        "--fail".to_string(),
        "--silent".to_string(),
        "--show-error".to_string(),
        "--location".to_string(),
        "--retry".to_string(),
        "2".to_string(),
        "--connect-timeout".to_string(),
        "60".to_string(),
        "--max-time".to_string(),
        "1800".to_string(),
        "--output".to_string(),
        destination.to_string_lossy().into_owned(),
        url.to_string(),
    ]
}

/// Copy a local file into place without any network access.
///
/// This is the installation half of [`download`] separated out so tests and
/// mirror-driven workflows can populate the cache from a file they already
/// hold, with the same atomic rename and the same checksum contract.
///
/// # Errors
///
/// Returns [`Error::Io`] when either file cannot be read or written and
/// [`Error::Cache`] when the copied body does not match the locked digest.
pub fn install_local(source: &Path, directory: &Path, item: &ArtifactEntry) -> Result<(), Error> {
    let destination = directory.join(&item.cache_path);
    if let Some(parent) = destination.parent() {
        fs::create_dir_all(parent).map_err(|error| Error::io(IoOp::CreateDir, parent, error))?;
    }
    let temporary = temporary_path(&destination);
    fs::copy(source, &temporary).map_err(|error| Error::io(IoOp::Read, source, error))?;
    let digest = sha256_file(&temporary)?;
    if digest != item.sha256 {
        remove_if_present(&temporary);
        return Err(Error::Cache(format!(
            "checksum mismatch while installing {}: got {digest}, want {}",
            item.id, item.sha256
        )));
    }
    fs::rename(&temporary, &destination)
        .map_err(|error| Error::io(IoOp::Write, &destination, error))
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::cache::sha256_hex;

    fn entry(payload: &[u8], url: &str) -> ArtifactEntry {
        ArtifactEntry {
            id: "sample".to_string(),
            cache_path: "nested/sample.bin".to_string(),
            sha256: sha256_hex(payload),
            url: url.to_string(),
        }
    }

    #[test]
    fn temporary_path_is_hidden_and_sibling() {
        let path = temporary_path(Path::new("/cache/manifests/a.yaml"));
        assert_eq!(path, Path::new("/cache/manifests/.a.yaml.tmp"));
    }

    #[test]
    fn curl_arguments_are_stable() {
        assert_eq!(
            curl_arguments("https://example.com/a", Path::new("/tmp/.a.tmp")),
            vec![
                "--fail",
                "--silent",
                "--show-error",
                "--location",
                "--retry",
                "2",
                "--connect-timeout",
                "60",
                "--max-time",
                "1800",
                "--output",
                "/tmp/.a.tmp",
                "https://example.com/a",
            ]
        );
    }

    #[test]
    fn install_local_moves_the_body_into_the_cache() {
        let source_dir = tempfile::tempdir().expect("temp dir");
        let source = source_dir.path().join("payload");
        fs::write(&source, b"hello cache").expect("write payload");
        let cache = tempfile::tempdir().expect("temp dir");
        let item = entry(b"hello cache", "https://example.com/payload");
        install_local(&source, cache.path(), &item).expect("install");
        let installed = cache.path().join(&item.cache_path);
        assert_eq!(
            fs::read(&installed).expect("read installed"),
            b"hello cache"
        );
        assert!(!cache.path().join("nested/.sample.bin.tmp").exists());
        assert_eq!(sha256_file(&installed).expect("digest"), item.sha256);
    }

    #[test]
    fn install_local_rejects_a_body_that_does_not_match_the_lock() {
        let source_dir = tempfile::tempdir().expect("temp dir");
        let source = source_dir.path().join("payload");
        fs::write(&source, b"tampered").expect("write payload");
        let cache = tempfile::tempdir().expect("temp dir");
        let item = entry(b"hello cache", "https://example.com/payload");
        let error = install_local(&source, cache.path(), &item).expect_err("digest differs");
        assert!(error.to_string().contains("checksum mismatch"));
        assert!(!cache.path().join(&item.cache_path).exists());
    }

    #[tokio::test]
    async fn download_skips_an_already_verified_artifact() {
        let cache = tempfile::tempdir().expect("temp dir");
        let item = entry(b"verified", "https://invalid.example/payload");
        fs::create_dir_all(cache.path().join("nested")).expect("create dirs");
        fs::write(cache.path().join(&item.cache_path), b"verified").expect("seed artifact");
        assert_eq!(
            download(cache.path(), &item, false).await.expect("skip"),
            Outcome::Present
        );
    }

    #[tokio::test]
    async fn download_fails_cleanly_without_the_downloader() {
        let cache = tempfile::tempdir().expect("temp dir");
        let item = entry(b"never", "https://invalid.invalid/never");
        let error = download_with(
            cache.path(),
            &item,
            true,
            "/nonexistent/curl",
            Duration::from_secs(5),
        )
        .await
        .expect_err("missing curl must fail");
        let message = error.to_string();
        assert!(
            message.contains("required command not found: /nonexistent/curl"),
            "{message}"
        );
        assert!(!cache.path().join("nested/.sample.bin.tmp").exists());
        assert!(!cache.path().join(&item.cache_path).exists());
    }

    #[tokio::test]
    async fn download_removes_a_temporary_left_by_an_interrupted_run() {
        let cache = tempfile::tempdir().expect("temp dir");
        let item = entry(b"body", "https://invalid.invalid/body");
        fs::create_dir_all(cache.path().join("nested")).expect("create dirs");
        fs::write(cache.path().join("nested/.sample.bin.tmp"), b"stale").expect("seed temp");
        let _ = download_with(
            cache.path(),
            &item,
            false,
            "/nonexistent/curl",
            Duration::from_secs(5),
        )
        .await;
        assert!(!cache.path().join("nested/.sample.bin.tmp").exists());
    }

    #[test]
    fn install_local_fails_for_a_missing_source() {
        let cache = tempfile::tempdir().expect("temp dir");
        let item = entry(b"absent", "https://example.com/absent");
        let error = install_local(Path::new("/nonexistent/source"), cache.path(), &item)
            .expect_err("missing source must fail");
        assert!(matches!(error, Error::Io { .. }));
    }
}
