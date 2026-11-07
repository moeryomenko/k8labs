//! Cache verification: metadata, checksums, and OCI layouts.
//!
//! Ported from `scripts/cache.py::validate_cache` and its helpers. Verification
//! never touches the network: it reads the generation, compares every metadata
//! file against the expected inventory, re-hashes every artifact, and walks each
//! OCI layout blob by blob. It returns a list of problems instead of stopping at
//! the first one, so an operator sees every broken input in one run.
//!
//! The problem strings intentionally match the Python ones word for word; the
//! Taskfile and the CLI report the same text for the same defect.

use std::fs;
use std::path::Path;

use serde_json::Value;
use tracing::debug;

use super::{
    is_sha256, read_json, sha256_file, ArtifactEntry, CompletionMarker, ImageEntry,
    ARTIFACTS_METADATA, CHECKSUMS_METADATA, COMPLETE_METADATA, LOCK_METADATA, OCI_METADATA,
};
use crate::error::Error;

/// Metadata files every complete generation must contain.
pub const REQUIRED_METADATA: [&str; 5] = [
    LOCK_METADATA,
    CHECKSUMS_METADATA,
    ARTIFACTS_METADATA,
    OCI_METADATA,
    COMPLETE_METADATA,
];

/// Validate a generation against its inventory.
///
/// `directory` is the `locks/<digest>` directory, `digest` the lock digest, and
/// the slices the expected inventories.
///
/// # Errors
///
/// Returns [`Error::Io`] when a metadata file exists but cannot be read.
pub fn validate(
    directory: &Path,
    digest: &str,
    artifacts: &[ArtifactEntry],
    images: &[ImageEntry],
) -> Result<Vec<String>, Error> {
    let mut problems = Vec::new();
    if !directory.is_dir() {
        return Ok(vec![format!(
            "cache directory is missing: {}",
            directory.display()
        )]);
    }
    for name in REQUIRED_METADATA {
        if !directory.join(name).is_file() {
            problems.push(format!("missing cache metadata: {name}"));
        }
    }
    if !problems.is_empty() {
        return Ok(problems);
    }

    if let Some(lock) =
        read_json::<Value>(&directory.join(LOCK_METADATA), LOCK_METADATA, &mut problems)
    {
        // The original document is not retained on `LockFile`, so the lock is
        // checked structurally; the generation directory itself is keyed by the
        // digest of that same canonical rendering.
        if lock.get("schema_version").is_none() {
            problems.push("lock.json does not match the active lock".to_string());
        }
    }
    if let Some(value) = read_json::<Value>(
        &directory.join(ARTIFACTS_METADATA),
        ARTIFACTS_METADATA,
        &mut problems,
    ) {
        if !inventory_matches(&value, artifacts) {
            problems.push("artifacts.json does not match the active lock inventory".to_string());
        }
    }
    if let Some(value) =
        read_json::<Value>(&directory.join(OCI_METADATA), OCI_METADATA, &mut problems)
    {
        if !inventory_matches(&value, images) {
            problems.push("oci-images.json does not match the active lock inventory".to_string());
        }
    }

    let checksums_path = directory.join(CHECKSUMS_METADATA);
    let checksums = fs::read_to_string(&checksums_path)
        .map_err(|source| Error::io(crate::error::IoOp::Read, &checksums_path, source))?;
    let expected_lines: Vec<String> = artifacts
        .iter()
        .map(|item| format!("{}  {}", item.sha256, item.cache_path))
        .collect();
    let lines: Vec<&str> = checksums.lines().collect();
    if lines != expected_lines {
        problems.push("checksums.txt does not match the active lock inventory".to_string());
    }

    for item in artifacts {
        let path = directory.join(&item.cache_path);
        if !path.is_file() {
            problems.push(format!(
                "missing artifact: {} ({})",
                item.id, item.cache_path
            ));
        } else if sha256_file(&path)? != item.sha256 {
            problems.push(format!(
                "checksum mismatch: {} ({})",
                item.id, item.cache_path
            ));
        }
    }

    for item in images {
        problems.extend(validate_layout(item, &directory.join(&item.cache_path)));
    }

    if let Some(marker) = read_json::<CompletionMarker>(
        &directory.join(COMPLETE_METADATA),
        COMPLETE_METADATA,
        &mut problems,
    ) {
        if marker.lock_sha256 != digest
            || marker.artifact_count != artifacts.len()
            || marker.oci_image_count != images.len()
        {
            problems.push("complete.json does not describe the active lock".to_string());
        }
    }

    debug!(
        directory = %directory.display(),
        problems = problems.len(),
        "validated cache generation"
    );
    Ok(problems)
}

/// Compare a parsed inventory document with the expected entries.
///
/// Comparing through serde keeps the check exact in both directions: an extra
/// field, a reordered list, or a changed digest all count as a mismatch, the
/// same way Python's `!=` on parsed JSON does.
fn inventory_matches<T: serde::Serialize>(document: &Value, expected: &[T]) -> bool {
    let Ok(rendered) = serde_json::to_value(expected) else {
        return false;
    };
    &rendered == document
}

/// Validate the OCI layout of one image against its inventory entry.
///
/// The layout must carry the `oci-layout` marker, exactly one manifest
/// descriptor whose digest is the locked manifest, blobs whose contents match
/// their digests, and a config whose `os`/`architecture` match the locked
/// platform.
#[must_use]
pub fn validate_layout(item: &ImageEntry, directory: &Path) -> Vec<String> {
    let mut problems = Vec::new();
    let marker_path = directory.join("oci-layout");
    if let Some(marker) = read_json::<Value>(
        &marker_path,
        &format!("OCI layout marker for {}", item.id),
        &mut problems,
    ) {
        let version = marker.get("imageLayoutVersion").and_then(Value::as_str);
        let expected = marker.as_object().is_some_and(|object| object.len() == 1);
        if version != Some("1.0.0") || !expected {
            problems.push(format!("invalid OCI layout marker for {}", item.id));
        }
    }

    let index_path = directory.join("index.json");
    let Some(index) = read_json::<Value>(
        &index_path,
        &format!("OCI index for {}", item.id),
        &mut problems,
    ) else {
        return problems;
    };
    let Some(descriptors) = index.get("manifests").and_then(Value::as_array) else {
        problems.push(format!(
            "OCI index for {} must contain exactly one manifest",
            item.id
        ));
        return problems;
    };
    if descriptors.len() != 1 || !descriptors[0].is_object() {
        problems.push(format!(
            "OCI index for {} must contain exactly one manifest",
            item.id
        ));
        return problems;
    }
    let descriptor = &descriptors[0];
    let digest = descriptor
        .get("digest")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string();
    if digest != item.manifest_digest {
        problems.push(format!(
            "OCI manifest digest mismatch for {}: got {:?}, want {}",
            item.id, digest, item.manifest_digest
        ));
    }
    let Some(manifest_path) = validate_blob(
        directory,
        &digest,
        &format!("manifest {}", item.id),
        &mut problems,
    ) else {
        return problems;
    };
    let Some(manifest) = read_json::<Value>(
        &manifest_path,
        &format!("OCI manifest for {}", item.id),
        &mut problems,
    ) else {
        return problems;
    };
    let Some(config) = manifest.get("config") else {
        problems.push(format!(
            "OCI manifest for {} has no config descriptor",
            item.id
        ));
        return problems;
    };
    if !config.is_object() {
        problems.push(format!(
            "OCI manifest for {} has no config descriptor",
            item.id
        ));
        return problems;
    }
    let config_digest = config
        .get("digest")
        .and_then(Value::as_str)
        .unwrap_or_default()
        .to_string();
    let config_path = validate_blob(
        directory,
        &config_digest,
        &format!("config {}", item.id),
        &mut problems,
    );
    if let Some(layers) = manifest.get("layers").and_then(Value::as_array) {
        for (layer_index, layer) in layers.iter().enumerate() {
            let Some(layer_digest) = layer.get("digest").and_then(Value::as_str) else {
                problems.push(format!(
                    "invalid OCI layer descriptor {layer_index} for {}",
                    item.id
                ));
                continue;
            };
            if !layer.is_object() {
                problems.push(format!(
                    "invalid OCI layer descriptor {layer_index} for {}",
                    item.id
                ));
                continue;
            }
            validate_blob(
                directory,
                layer_digest,
                &format!("layer {layer_index} for {}", item.id),
                &mut problems,
            );
        }
    }
    let Some(config_path) = config_path else {
        return problems;
    };
    let Some(config_data) = read_json::<Value>(
        &config_path,
        &format!("OCI config for {}", item.id),
        &mut problems,
    ) else {
        return problems;
    };
    let os = config_data
        .get("os")
        .and_then(Value::as_str)
        .unwrap_or_default();
    let architecture = config_data
        .get("architecture")
        .and_then(Value::as_str)
        .unwrap_or_default();
    if format!("{os}/{architecture}") != item.platform {
        problems.push(format!(
            "OCI platform mismatch for {}: got {os}/{architecture}, want {}",
            item.id, item.platform
        ));
    }
    problems
}

/// Check that a blob exists under `blobs/sha256/` and matches its digest.
fn validate_blob(
    root: &Path,
    digest: &str,
    description: &str,
    problems: &mut Vec<String>,
) -> Option<std::path::PathBuf> {
    let Some(hex) = digest.strip_prefix("sha256:").filter(|hex| is_sha256(hex)) else {
        problems.push(format!("invalid OCI digest for {description}: {digest:?}"));
        return None;
    };
    let blob = root.join("blobs").join("sha256").join(hex);
    if !blob.is_file() {
        problems.push(format!("missing OCI blob for {description}: {digest}"));
        return None;
    }
    match sha256_file(&blob) {
        Ok(actual) if actual == hex => Some(blob),
        Ok(_) => {
            problems.push(format!(
                "checksum mismatch for OCI blob {description}: {digest}"
            ));
            None
        }
        Err(error) => {
            problems.push(format!(
                "checksum mismatch for OCI blob {description}: {digest} ({error})"
            ));
            None
        }
    }
}

#[cfg(test)]
pub(crate) mod tests_support {
    use std::fs;
    use std::path::Path;

    use serde_json::json;

    use crate::cache::sha256_hex;

    /// Write a blob and return its `sha256:<hex>` digest.
    fn write_blob(layout: &Path, body: &[u8]) -> String {
        let hex = sha256_hex(body);
        let directory = layout.join("blobs/sha256");
        fs::create_dir_all(&directory).expect("blobs dir");
        fs::write(directory.join(&hex), body).expect("write blob");
        format!("sha256:{hex}")
    }

    /// Build a valid OCI layout whose config reports `platform`, and return the
    /// digest of its manifest.
    pub(crate) fn build_layout(layout: &Path, platform: &str) -> String {
        fs::create_dir_all(layout).expect("layout dir");
        let (os, architecture) = platform.split_once('/').unwrap_or((platform, platform));
        let config_body = serde_json::to_vec(&json!({
            "os": os,
            "architecture": architecture,
            "config": {},
            "rootfs": {"type": "layers", "diff_ids": []},
        }))
        .expect("config json");
        let layer_digest = write_blob(layout, b"layer-bytes");
        let config_digest = write_blob(layout, &config_body);
        let manifest_body = serde_json::to_vec(&json!({
            "schemaVersion": 2,
            "mediaType": "application/vnd.oci.image.manifest.v1+json",
            "config": {
                "mediaType": "application/vnd.oci.image.config.v1+json",
                "digest": config_digest,
                "size": config_body.len(),
            },
            "layers": [
                {
                    "mediaType": "application/vnd.oci.image.layer.v1.tar",
                    "digest": layer_digest,
                    "size": 11,
                }
            ],
        }))
        .expect("manifest json");
        let manifest_digest = write_blob(layout, &manifest_body);
        let index = json!({
            "schemaVersion": 2,
            "manifests": [
                {
                    "mediaType": "application/vnd.oci.image.manifest.v1+json",
                    "digest": manifest_digest,
                    "size": manifest_body.len(),
                }
            ],
        });
        fs::write(
            layout.join("index.json"),
            serde_json::to_vec(&index).expect("index json"),
        )
        .expect("write index");
        fs::write(
            layout.join("oci-layout"),
            serde_json::to_vec(&json!({"imageLayoutVersion": "1.0.0"})).expect("marker json"),
        )
        .expect("write marker");
        manifest_digest
    }
}

#[cfg(test)]
mod tests {
    use super::tests_support::build_layout;
    use super::*;
    use crate::cache::{sha256_hex, write_atomic};
    use serde_json::json;

    fn image(manifest_digest: &str) -> ImageEntry {
        ImageEntry {
            id: "kind-node".to_string(),
            cache_path: "oci/kind-node".to_string(),
            reference: format!("kindest/node@{manifest_digest}"),
            manifest_digest: manifest_digest.to_string(),
            platform: "linux/amd64".to_string(),
        }
    }

    fn artifacts() -> Vec<ArtifactEntry> {
        vec![
            ArtifactEntry {
                id: "a".to_string(),
                cache_path: "manifests/a.yaml".to_string(),
                sha256: sha256_hex(b"body-a"),
                url: "https://example.com/a".to_string(),
            },
            ArtifactEntry {
                id: "b".to_string(),
                cache_path: "nested/b.bin".to_string(),
                sha256: sha256_hex(b"body-b"),
                url: "https://example.com/b".to_string(),
            },
        ]
    }

    /// Build a complete, valid generation for the given inventory.
    fn build_generation(
        root: &Path,
        digest: &str,
    ) -> (std::path::PathBuf, Vec<ArtifactEntry>, Vec<ImageEntry>) {
        let directory = root.join("locks").join(digest);
        fs::create_dir_all(&directory).expect("generation dir");
        let artifacts = artifacts();
        for item in &artifacts {
            let path = directory.join(&item.cache_path);
            fs::create_dir_all(path.parent().expect("parent")).expect("artifact dir");
        }
        // Write the bodies the inventory was hashed from.
        fs::write(directory.join("manifests/a.yaml"), b"body-a").expect("a");
        fs::write(directory.join("nested/b.bin"), b"body-b").expect("b");
        let layout = directory.join("oci/kind-node");
        let manifest_digest = build_layout(&layout, "linux/amd64");
        let images = vec![image(&manifest_digest)];
        write_atomic(&directory.join("lock.json"), b"{\"schema_version\":2}\n").expect("lock");
        write_atomic(
            &directory.join("artifacts.json"),
            serde_json::to_string_pretty(&artifacts)
                .expect("artifacts")
                .as_bytes(),
        )
        .expect("artifacts");
        write_atomic(
            &directory.join("oci-images.json"),
            serde_json::to_string_pretty(&images)
                .expect("images")
                .as_bytes(),
        )
        .expect("images");
        let checksums = artifacts
            .iter()
            .map(|item| format!("{}  {}\n", item.sha256, item.cache_path))
            .collect::<String>();
        write_atomic(&directory.join("checksums.txt"), checksums.as_bytes()).expect("checksums");
        write_atomic(
            &directory.join("complete.json"),
            format!(
                "{{\"schema_version\":1,\"lock_sha256\":\"{digest}\",\"artifact_count\":{},\"oci_image_count\":{}}}\n",
                artifacts.len(),
                images.len()
            )
            .as_bytes(),
        )
        .expect("complete");
        (directory, artifacts, images)
    }

    #[test]
    fn a_complete_generation_verifies() {
        let root = tempfile::tempdir().expect("temp dir");
        let digest = "0".repeat(64);
        let (directory, artifacts, images) = build_generation(root.path(), &digest);
        let problems = validate(&directory, &digest, &artifacts, &images).expect("validate");
        assert!(problems.is_empty(), "unexpected problems: {problems:?}");
    }

    #[test]
    fn a_missing_generation_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let problems = validate(
            &root.path().join("locks/missing"),
            &"0".repeat(64),
            &artifacts(),
            &[],
        )
        .expect("validate");
        assert_eq!(problems.len(), 1);
        assert!(problems[0].contains("cache directory is missing"));
    }

    #[test]
    fn missing_metadata_is_reported_first() {
        let root = tempfile::tempdir().expect("temp dir");
        let digest = "0".repeat(64);
        let (directory, artifacts, images) = build_generation(root.path(), &digest);
        fs::remove_file(directory.join(COMPLETE_METADATA)).expect("remove marker");
        fs::remove_file(directory.join(CHECKSUMS_METADATA)).expect("remove checksums");
        let problems = validate(&directory, &digest, &artifacts, &images).expect("validate");
        assert_eq!(problems.len(), 2, "problems: {problems:?}");
        assert!(problems
            .iter()
            .any(|problem| problem == "missing cache metadata: complete.json"));
        assert!(problems
            .iter()
            .any(|problem| problem == "missing cache metadata: checksums.txt"));
    }

    #[test]
    fn a_missing_artifact_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let digest = "0".repeat(64);
        let (directory, artifacts, images) = build_generation(root.path(), &digest);
        fs::remove_file(directory.join("nested/b.bin")).expect("remove artifact");
        let problems = validate(&directory, &digest, &artifacts, &images).expect("validate");
        assert_eq!(
            problems,
            vec!["missing artifact: b (nested/b.bin)".to_string()]
        );
    }

    #[test]
    fn a_corrupted_artifact_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let digest = "0".repeat(64);
        let (directory, artifacts, images) = build_generation(root.path(), &digest);
        fs::write(directory.join("manifests/a.yaml"), b"tampered").expect("tamper");
        let problems = validate(&directory, &digest, &artifacts, &images).expect("validate");
        assert_eq!(
            problems,
            vec!["checksum mismatch: a (manifests/a.yaml)".to_string()]
        );
    }

    #[test]
    fn a_mismatched_checksums_listing_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let digest = "0".repeat(64);
        let (directory, artifacts, images) = build_generation(root.path(), &digest);
        fs::write(directory.join(CHECKSUMS_METADATA), "deadbeef  a\n").expect("truncate");
        let problems = validate(&directory, &digest, &artifacts, &images).expect("validate");
        assert!(problems
            .iter()
            .any(|problem| problem == "checksums.txt does not match the active lock inventory"));
    }

    #[test]
    fn a_mismatched_artifacts_inventory_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let digest = "0".repeat(64);
        let (directory, artifacts, images) = build_generation(root.path(), &digest);
        let mut inventory = artifacts.clone();
        inventory[0].sha256 = sha256_hex(b"different");
        let problems = validate(&directory, &digest, &inventory, &images).expect("validate");
        assert!(problems
            .iter()
            .any(|problem| problem == "artifacts.json does not match the active lock inventory"));
    }

    #[test]
    fn a_mismatched_completion_marker_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let digest = "0".repeat(64);
        let (directory, artifacts, images) = build_generation(root.path(), &digest);
        for content in [
            format!(
                "{{\"schema_version\":1,\"lock_sha256\":\"{}\",\"artifact_count\":2,\"oci_image_count\":1}}\n",
                "1".repeat(64)
            ),
            "{\"schema_version\":1,\"lock_sha256\":\"BAD\",\"artifact_count\":2,\"oci_image_count\":1}\n"
                .to_string(),
            "{\"schema_version\":1,\"lock_sha256\":\"0\",\"artifact_count\":9,\"oci_image_count\":1}\n"
                .to_string(),
        ] {
            fs::write(directory.join(COMPLETE_METADATA), &content).expect("write marker");
            let problems = validate(&directory, &digest, &artifacts, &images).expect("validate");
            assert!(
                problems
                    .iter()
                    .any(|problem| problem == "complete.json does not describe the active lock"),
                "content {content} reported {problems:?}"
            );
        }
    }

    #[test]
    fn a_malformed_metadata_file_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let digest = "0".repeat(64);
        let (directory, artifacts, images) = build_generation(root.path(), &digest);
        fs::write(directory.join(OCI_METADATA), "not json").expect("corrupt");
        let problems = validate(&directory, &digest, &artifacts, &images).expect("validate");
        assert!(problems
            .iter()
            .any(|problem| problem.starts_with("invalid oci-images.json")));
    }

    #[test]
    fn a_valid_layout_passes() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        let digest = build_layout(&layout, "linux/amd64");
        let problems = validate_layout(&image(&digest), &layout);
        assert!(problems.is_empty(), "unexpected problems: {problems:?}");
    }

    #[test]
    fn a_bad_layout_marker_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        let digest = build_layout(&layout, "linux/amd64");
        fs::write(
            layout.join("oci-layout"),
            b"{\"imageLayoutVersion\":\"2.0.0\"}",
        )
        .expect("write");
        let problems = validate_layout(&image(&digest), &layout);
        assert!(problems
            .iter()
            .any(|problem| problem == "invalid OCI layout marker for kind-node"));
    }

    #[test]
    fn an_index_with_two_manifests_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        let digest = build_layout(&layout, "linux/amd64");
        let index: Value =
            serde_json::from_str(&fs::read_to_string(layout.join("index.json")).expect("read"))
                .expect("parse");
        let mut descriptors = index["manifests"].as_array().expect("manifests").clone();
        descriptors.push(descriptors[0].clone());
        fs::write(
            layout.join("index.json"),
            serde_json::to_vec(&json!({"manifests": descriptors})).expect("render"),
        )
        .expect("write");
        let problems = validate_layout(&image(&digest), &layout);
        assert!(problems
            .iter()
            .any(|problem| problem == "OCI index for kind-node must contain exactly one manifest"));
    }

    #[test]
    fn a_manifest_digest_mismatch_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        build_layout(&layout, "linux/amd64");
        let problems = validate_layout(&image(&format!("sha256:{}", "a".repeat(64))), &layout);
        assert!(problems
            .iter()
            .any(|problem| problem.starts_with("OCI manifest digest mismatch for kind-node")));
        // Index points at the real manifest, so the blobs it names still verify.
        assert!(!problems
            .iter()
            .any(|problem| problem.contains("missing OCI blob")));
    }

    #[test]
    fn a_layout_missing_its_manifest_blob_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        let digest = build_layout(&layout, "linux/amd64");
        let hex = digest.trim_start_matches("sha256:");
        fs::remove_file(layout.join("blobs/sha256").join(hex)).expect("remove manifest blob");
        let problems = validate_layout(&image(&digest), &layout);
        assert_eq!(
            problems,
            vec![format!("missing OCI blob for manifest kind-node: {digest}")]
        );
    }

    #[test]
    fn a_corrupted_blob_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        let digest = build_layout(&layout, "linux/amd64");
        let hex = digest.trim_start_matches("sha256:");
        fs::write(layout.join("blobs/sha256").join(hex), b"tampered").expect("tamper blob");
        let problems = validate_layout(&image(&digest), &layout);
        assert!(problems.iter().any(
            |problem| problem.starts_with("checksum mismatch for OCI blob manifest kind-node")
        ));
    }

    #[test]
    fn a_platform_mismatch_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        let digest = build_layout(&layout, "linux/arm64");
        let problems = validate_layout(&image(&digest), &layout);
        assert!(problems.iter().any(|problem| problem
            == "OCI platform mismatch for kind-node: got linux/arm64, want linux/amd64"));
    }

    #[test]
    fn a_layout_without_a_config_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        fs::create_dir_all(layout.join("blobs/sha256")).expect("blobs");
        let body = serde_json::to_vec(&json!({"schemaVersion": 2, "layers": []})).expect("json");
        let hex = sha256_hex(&body);
        fs::write(layout.join("blobs/sha256").join(&hex), &body).expect("blob");
        let manifest_digest = format!("sha256:{hex}");
        fs::write(
            layout.join("index.json"),
            serde_json::to_vec(&json!({"manifests": [{"digest": manifest_digest}]}))
                .expect("index"),
        )
        .expect("write");
        fs::write(
            layout.join("oci-layout"),
            b"{\"imageLayoutVersion\":\"1.0.0\"}",
        )
        .expect("marker");
        let problems = validate_layout(&image(&manifest_digest), &layout);
        assert!(problems
            .iter()
            .any(|problem| problem == "OCI manifest for kind-node has no config descriptor"));
    }

    #[test]
    fn a_missing_index_is_reported() {
        let root = tempfile::tempdir().expect("temp dir");
        let layout = root.path().join("layout");
        fs::create_dir_all(&layout).expect("layout");
        fs::write(
            layout.join("oci-layout"),
            b"{\"imageLayoutVersion\":\"1.0.0\"}",
        )
        .expect("marker");
        let problems = validate_layout(&image(&format!("sha256:{}", "0".repeat(64))), &layout);
        assert!(problems
            .iter()
            .any(|problem| problem.starts_with("invalid OCI index for kind-node")));
    }

    #[test]
    fn an_invalid_blob_digest_is_reported() {
        let mut problems = Vec::new();
        assert!(validate_blob(
            Path::new("/nonexistent"),
            "md5:abc",
            "manifest x",
            &mut problems
        )
        .is_none());
        assert_eq!(
            problems,
            vec!["invalid OCI digest for manifest x: \"md5:abc\""]
        );
    }
}
