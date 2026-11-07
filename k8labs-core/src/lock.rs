//! Parser for the immutable dependency lock, `versions.lock.yaml`.
//!
//! The lock is authoritative for every input the management plane consumes.
//! This module mirrors the invariants enforced by `scripts/lock.py` so the Rust
//! and Python tooling agree on what a valid lock is:
//!
//! - `schema_version` must be `2`;
//! - every required version field is a non-empty string;
//! - no value may name a mutable reference (`latest`, `main`, `master`);
//! - every artifact is HTTPS, has a lowercase SHA-256, and stays inside the
//!   cache with a unique id and a unique relative path;
//! - every OCI reference is digest-pinned;
//! - the provider image and Kind node image carry `@sha256:` digests.
//!
//! The canonical JSON form produced by [`LockFile::canonical_json`] is byte
//! compatible with `scripts/lock.py`: keys are sorted, separators are `,` and
//! `:` with no spaces, and the payload ends with a newline so the lock digest is
//! identical on both sides.

use std::collections::BTreeSet;
use std::fs;
use std::path::{Path, PathBuf};

use serde::{Deserialize, Serialize};
use serde_yaml::Value;
use tracing::debug;

use crate::error::{Error, IoOp, LockFileError};

/// Schema version understood by this build.
pub const LOCK_SCHEMA_VERSION: u64 = 2;

/// Platform every OCI image must be locked for.
pub const LOCKED_PLATFORM: &str = "linux/amd64";

/// Default file name of the immutable dependency lock.
pub const DEFAULT_LOCK_FILE: &str = "versions.lock.yaml";

/// The parsed immutable dependency lock.
#[derive(Debug, Clone, Deserialize)]
pub struct LockFile {
    /// Schema version; must equal [`LOCK_SCHEMA_VERSION`].
    pub schema_version: u64,
    /// Target platform for OCI images.
    #[serde(default)]
    pub platform: Option<String>,
    /// Fedora release and kernel pins.
    pub fedora: FedoraLock,
    /// Stock and custom kernel comparison inputs.
    #[serde(default)]
    pub kernel_comparison: Option<KernelComparison>,
    /// Kubernetes component pins.
    pub kubernetes: KubernetesLock,
    /// Cilium and Gateway API pins.
    pub cilium: CiliumLock,
    /// Cluster API core pin.
    pub cluster_api: VersionLock,
    /// cert-manager pin and manifest artifact.
    pub cert_manager: CertManagerLock,
    /// cluster-api-hypervisor provider pin.
    pub cluster_api_hypervisor: ProviderLock,
    /// OCI images pulled into the cache.
    #[serde(default)]
    pub oci_images: Vec<OciImage>,
    /// Artifacts required by the management/bootstrap cache.
    #[serde(default)]
    pub artifacts: Vec<Artifact>,
    /// Version-specific guest artifacts, separate from the bootstrap cache.
    #[serde(default)]
    pub guest_upgrade_artifacts: Vec<Artifact>,
    /// Kubernetes minor-version upgrade stages.
    #[serde(default)]
    pub kubernetes_upgrade_matrix: Vec<UpgradeStage>,
    /// Kind cluster tooling pins.
    pub kind: KindLock,
    /// Packer pin.
    pub packer: VersionLock,
    /// Cloud Hypervisor pin.
    pub cloud_hypervisor: VersionLock,
    /// Packer plugin pins.
    #[serde(default)]
    pub plugins: Option<PluginsLock>,
    /// Image reference policy.
    #[serde(default)]
    pub images: Option<ImagesPolicy>,

    /// The raw document, retained for canonical digesting and unknown-field
    /// preservation across lock revisions.
    #[serde(skip)]
    document: Option<Value>,
    /// The path the lock was read from, empty for in-memory parses.
    #[serde(skip)]
    source: PathBuf,
}

/// Fedora release pins.
#[derive(Debug, Clone, Deserialize)]
pub struct FedoraLock {
    /// Fedora release number.
    pub release: String,
    /// Stock kernel version.
    pub kernel: String,
}

/// Stock versus custom kernel comparison inputs.
#[derive(Debug, Clone, Deserialize)]
pub struct KernelComparison {
    /// Stock kernel RPMs.
    pub stock: StockKernel,
    /// Custom kernel build inputs.
    pub custom: CustomKernel,
}

/// Stock kernel RPM set.
#[derive(Debug, Clone, Deserialize)]
pub struct StockKernel {
    /// Kernel version.
    pub version: String,
    /// Base URL the RPMs are published under.
    pub source: String,
    /// RPMs required for the stock kernel swap.
    #[serde(default)]
    pub rpms: Vec<KernelRpm>,
}

/// A single stock kernel RPM.
#[derive(Debug, Clone, Deserialize)]
pub struct KernelRpm {
    /// RPM identifier, for example `kernel-core`.
    pub id: String,
    /// HTTPS URL of the RPM.
    pub url: String,
    /// Lowercase SHA-256 of the RPM.
    pub sha256: String,
}

/// Custom kernel build inputs.
#[derive(Debug, Clone, Deserialize)]
pub struct CustomKernel {
    /// Kernel version string.
    pub version: String,
    /// Linux commit the kernel is built from.
    pub source_commit: String,
    /// `git describe` of that commit.
    pub source_describe: String,
    /// Stock config extracted from the base kernel package.
    pub base_config: String,
    /// SHA-256 of that config.
    pub base_config_sha256: String,
    /// Configuration fragment applied on top.
    pub config_fragment: String,
}

/// Kubernetes component pins.
#[derive(Debug, Clone, Deserialize)]
pub struct KubernetesLock {
    /// Kubernetes control-plane and kubelet version.
    pub version: String,
    /// CRI-O version.
    pub cri_o: String,
    /// crun version.
    pub crun: String,
    /// CNI plugins version.
    pub cni_plugins: String,
}

/// Cilium pins.
#[derive(Debug, Clone, Deserialize)]
pub struct CiliumLock {
    /// Cilium version.
    pub version: String,
    /// Gateway API version.
    pub gateway_api: String,
}

/// A component pinned only by version.
#[derive(Debug, Clone, Deserialize)]
pub struct VersionLock {
    /// Pinned version.
    pub version: String,
}

/// cert-manager pin.
#[derive(Debug, Clone, Deserialize)]
pub struct CertManagerLock {
    /// Pinned version.
    pub version: String,
    /// Release manifest.
    pub manifest: ManifestLock,
}

/// A pinned release manifest.
#[derive(Debug, Clone, Deserialize)]
pub struct ManifestLock {
    /// HTTPS URL of the manifest.
    pub url: String,
    /// Lowercase SHA-256 of the manifest.
    pub sha256: String,
}

/// cluster-api-hypervisor provider pin.
#[derive(Debug, Clone, Deserialize)]
pub struct ProviderLock {
    /// Pinned version.
    pub version: String,
    /// Full immutable Git commit.
    pub commit: String,
    /// Source archive.
    pub source: SourceArchive,
    /// Provider manager image.
    pub image: ImageReference,
}

/// A pinned source archive.
#[derive(Debug, Clone, Deserialize)]
pub struct SourceArchive {
    /// HTTPS URL of the archive.
    pub url: String,
    /// Lowercase SHA-256 of the archive.
    pub sha256: String,
}

/// A digest-pinned image reference.
#[derive(Debug, Clone, Deserialize)]
pub struct ImageReference {
    /// Fully qualified reference carrying `@sha256:`.
    pub reference: String,
    /// Platform of the image.
    pub platform: String,
}

/// An OCI image the cache must hold.
#[derive(Debug, Clone, Deserialize)]
pub struct OciImage {
    /// Stable identifier used by the CLI.
    pub id: String,
    /// Cache-relative path of the OCI layout.
    pub cache_path: String,
    /// Digest-pinned reference.
    pub reference: String,
    /// Platform of the image.
    pub platform: String,
}

/// A downloadable artifact the cache must hold.
#[derive(Debug, Clone, Deserialize)]
pub struct Artifact {
    /// Stable identifier used by the CLI.
    pub id: String,
    /// Cache-relative destination path.
    pub cache_path: String,
    /// Lowercase SHA-256 of the artifact.
    pub sha256: String,
    /// HTTPS source URL.
    pub url: String,
    /// Component name, present on guest artifacts.
    #[serde(default)]
    pub component: Option<String>,
    /// Component version, present on guest artifacts.
    #[serde(default)]
    pub version: Option<String>,
}

/// One Kubernetes upgrade stage.
#[derive(Debug, Clone, Deserialize)]
pub struct UpgradeStage {
    /// Kubernetes version of the stage.
    pub kubernetes: String,
    /// Artifact id of the kubelet binary.
    pub kubelet_artifact: String,
    /// Artifact id of the control-plane archive.
    pub control_plane_artifact: String,
    /// CRI-O version of the stage.
    pub cri_o: String,
    /// Artifact id of the CRI-O archive.
    pub cri_o_artifact: String,
}

/// Kind pins.
#[derive(Debug, Clone, Deserialize)]
pub struct KindLock {
    /// Kind version.
    pub version: String,
    /// Digest-pinned node image.
    pub node_image: String,
}

/// Packer plugin pins.
#[derive(Debug, Clone, Deserialize)]
pub struct PluginsLock {
    /// cloud-hypervisor builder plugin.
    #[serde(default)]
    pub cloud_hypervisor: Option<PluginLock>,
    /// systemd extension plugin.
    #[serde(default)]
    pub systemd_ext: Option<PluginLock>,
}

/// A single plugin pin.
#[derive(Debug, Clone, Deserialize)]
pub struct PluginLock {
    /// Source repository.
    pub repository: String,
    /// Pinned commit, when published.
    #[serde(default)]
    pub commit: Option<String>,
    /// Release status note.
    #[serde(default)]
    pub status: Option<String>,
}

/// Image reference policy.
#[derive(Debug, Clone, Deserialize)]
pub struct ImagesPolicy {
    /// Reference policy, for example `digest-only`.
    pub policy: String,
    /// Offline-mode environment assignment.
    #[serde(default)]
    pub offline_mode: Option<String>,
}

impl LockFile {
    /// Parse and validate a lock document, remembering its origin.
    ///
    /// # Errors
    ///
    /// Returns [`LockFileError::Io`] when the file cannot be read,
    /// [`LockFileError::Yaml`] when it is not valid YAML, and
    /// [`LockFileError::Invalid`] when it violates a lock invariant.
    pub fn load(path: &Path) -> Result<Self, Error> {
        let contents = fs::read_to_string(path)
            .map_err(|source| Error::from(invalid_io(IoOp::Read, path, source)))?;
        let mut lock = Self::from_yaml_str(&contents).map_err(|error| relocate(error, path))?;
        lock.source = path.to_path_buf();
        debug!(
            lock = %path.display(),
            artifacts = lock.artifacts.len(),
            oci_images = lock.oci_images.len(),
            "loaded dependency lock"
        );
        Ok(lock)
    }

    /// Parse and validate a lock document from a YAML string.
    ///
    /// # Errors
    ///
    /// Returns [`LockFileError::Yaml`] for malformed YAML and
    /// [`LockFileError::Invalid`] for violated invariants.
    pub fn from_yaml_str(source: &str) -> Result<Self, LockFileError> {
        let document: Value =
            serde_yaml::from_str(source).map_err(|error| LockFileError::Yaml {
                path: PathBuf::from("<inline>"),
                source: error,
            })?;
        let mut lock: Self =
            serde_yaml::from_value(document.clone()).map_err(|error| LockFileError::Schema {
                path: PathBuf::from("<inline>"),
                source: error,
            })?;
        let problems = lock.validate();
        if !problems.is_empty() {
            return Err(LockFileError::invalid(Path::new("<inline>"), problems));
        }
        lock.document = Some(document);
        Ok(lock)
    }

    /// Collect every invariant violation.
    ///
    /// An empty result means the lock is usable.
    #[must_use]
    pub fn validate(&self) -> Vec<String> {
        let mut problems = Vec::new();

        if self.schema_version != LOCK_SCHEMA_VERSION {
            problems.push(format!(
                "schema_version {} is not supported; this build requires {LOCK_SCHEMA_VERSION}",
                self.schema_version
            ));
        }

        for (location, value) in [
            ("fedora.release", &self.fedora.release),
            ("fedora.kernel", &self.fedora.kernel),
            ("kubernetes.version", &self.kubernetes.version),
            ("kubernetes.cri_o", &self.kubernetes.cri_o),
            ("kubernetes.crun", &self.kubernetes.crun),
            ("kubernetes.cni_plugins", &self.kubernetes.cni_plugins),
            ("cilium.version", &self.cilium.version),
            ("cluster_api.version", &self.cluster_api.version),
            ("cert_manager.version", &self.cert_manager.version),
            ("kind.version", &self.kind.version),
            ("kind.node_image", &self.kind.node_image),
            ("packer.version", &self.packer.version),
            ("cloud_hypervisor.version", &self.cloud_hypervisor.version),
        ] {
            if value.trim().is_empty() {
                problems.push(format!("{location} must be a non-empty string"));
            }
        }

        check_digest_reference("kind.node_image", &self.kind.node_image, &mut problems);
        check_digest_reference(
            "cluster_api_hypervisor.image.reference",
            &self.cluster_api_hypervisor.image.reference,
            &mut problems,
        );

        if !is_git_commit(&self.cluster_api_hypervisor.commit) {
            problems.push(
                "cluster_api_hypervisor.commit must be a full lowercase 40-character Git commit"
                    .to_string(),
            );
        }
        check_url(
            "cluster_api_hypervisor.source.url",
            &self.cluster_api_hypervisor.source.url,
            &mut problems,
        );
        check_sha256(
            "cluster_api_hypervisor.source.sha256",
            &self.cluster_api_hypervisor.source.sha256,
            &mut problems,
        );
        if self.cluster_api_hypervisor.image.platform != LOCKED_PLATFORM {
            problems.push(format!(
                "cluster_api_hypervisor.image.platform must be {LOCKED_PLATFORM}"
            ));
        }

        check_url(
            "cert_manager.manifest.url",
            &self.cert_manager.manifest.url,
            &mut problems,
        );
        check_sha256(
            "cert_manager.manifest.sha256",
            &self.cert_manager.manifest.sha256,
            &mut problems,
        );

        let mut seen_images = BTreeSet::new();
        for (index, image) in self.oci_images.iter().enumerate() {
            let location = format!("oci_images[{index}]");
            if !seen_images.insert(image.id.as_str()) {
                problems.push(format!("duplicate OCI image id: {}", image.id));
            }
            check_digest_reference(
                &format!("{location}.reference"),
                &image.reference,
                &mut problems,
            );
            if image.platform != LOCKED_PLATFORM {
                problems.push(format!("{location}.platform must be {LOCKED_PLATFORM}"));
            }
            check_relative_path(
                &format!("{location}.cache_path"),
                &image.cache_path,
                &mut problems,
            );
        }

        let mut seen_ids: BTreeSet<&str> = BTreeSet::new();
        let mut seen_paths: BTreeSet<&str> = BTreeSet::new();
        for (group, artifacts) in [
            ("artifacts", &self.artifacts),
            ("guest_upgrade_artifacts", &self.guest_upgrade_artifacts),
        ] {
            for (index, artifact) in artifacts.iter().enumerate() {
                let location = format!("{group}[{index}]");
                if artifact.id.trim().is_empty() {
                    problems.push(format!("{location}.id must be a non-empty string"));
                } else if !seen_ids.insert(artifact.id.as_str()) {
                    problems.push(format!("duplicate artifact id: {}", artifact.id));
                }
                if !seen_paths.insert(artifact.cache_path.as_str()) {
                    problems.push(format!(
                        "duplicate artifact cache path: {}",
                        artifact.cache_path
                    ));
                }
                check_relative_path(
                    &format!("{location}.cache_path"),
                    &artifact.cache_path,
                    &mut problems,
                );
                check_sha256(
                    &format!("{location}.sha256"),
                    &artifact.sha256,
                    &mut problems,
                );
                check_url(&format!("{location}.url"), &artifact.url, &mut problems);
            }
        }

        for (index, stage) in self.kubernetes_upgrade_matrix.iter().enumerate() {
            for (field, value) in [
                ("kubelet_artifact", &stage.kubelet_artifact),
                ("control_plane_artifact", &stage.control_plane_artifact),
                ("cri_o_artifact", &stage.cri_o_artifact),
            ] {
                if !seen_ids.contains(value.as_str()) {
                    problems.push(format!(
                        "kubernetes_upgrade_matrix[{index}].{field} must reference a locked artifact"
                    ));
                }
            }
            if stage.kubernetes.trim().is_empty() || stage.cri_o.trim().is_empty() {
                problems.push(format!(
                    "kubernetes_upgrade_matrix[{index}] must name kubernetes and cri_o versions"
                ));
            }
        }

        if let Some(comparison) = &self.kernel_comparison {
            for (index, rpm) in comparison.stock.rpms.iter().enumerate() {
                let location = format!("kernel_comparison.stock.rpms[{index}]");
                check_url(&format!("{location}.url"), &rpm.url, &mut problems);
                check_sha256(&format!("{location}.sha256"), &rpm.sha256, &mut problems);
            }
        }

        problems
    }

    /// The canonical JSON payload the lock digest is computed over.
    ///
    /// Keys are sorted recursively, separators are `,` and `:`, and the payload
    /// ends with a newline so the digest matches `scripts/lock.py`.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] when the lock was not produced by
    /// [`Self::load`] or [`Self::from_yaml_str`] and therefore has no document.
    pub fn canonical_json(&self) -> Result<Vec<u8>, Error> {
        let document = self.document.as_ref().ok_or_else(|| {
            Error::Validation("lock has no parsed document to canonicalise".to_string())
        })?;
        let mut rendered = serde_json::to_string(&canonicalize(document))
            .map_err(|error| Error::Validation(format!("failed to canonicalise lock: {error}")))?;
        rendered.push('\n');
        Ok(rendered.into_bytes())
    }

    /// The artifact group consumed by the normal management/bootstrap cache.
    #[must_use]
    pub fn bootstrap_artifacts(&self) -> &[Artifact] {
        &self.artifacts
    }

    /// The version-specific guest artifacts.
    #[must_use]
    pub fn guest_artifacts(&self) -> &[Artifact] {
        &self.guest_upgrade_artifacts
    }

    /// Path the lock was read from, empty when parsed in memory.
    #[must_use]
    pub fn source(&self) -> &Path {
        &self.source
    }

    /// Provider manager image reference.
    #[must_use]
    pub fn provider_image(&self) -> &str {
        &self.cluster_api_hypervisor.image.reference
    }

    /// Kind node image reference.
    #[must_use]
    pub fn kind_node_image(&self) -> &str {
        &self.kind.node_image
    }

    /// Look up an artifact by id across both artifact groups.
    #[must_use]
    pub fn artifact(&self, id: &str) -> Option<&Artifact> {
        self.artifacts
            .iter()
            .chain(self.guest_upgrade_artifacts.iter())
            .find(|artifact| artifact.id == id)
    }
}

/// Re-point an inline error at the file it really came from.
fn relocate(error: LockFileError, path: &Path) -> LockFileError {
    match error {
        LockFileError::Invalid { problems, .. } => LockFileError::invalid(path, problems),
        LockFileError::Yaml { source, .. } => LockFileError::Yaml {
            path: path.to_path_buf(),
            source,
        },
        LockFileError::Schema { source, .. } => LockFileError::Schema {
            path: path.to_path_buf(),
            source,
        },
        LockFileError::Io { op, source, .. } => LockFileError::Io {
            op,
            path: path.to_path_buf(),
            source,
        },
    }
}

fn invalid_io(op: IoOp, path: &Path, source: std::io::Error) -> LockFileError {
    LockFileError::Io {
        op,
        path: path.to_path_buf(),
        source,
    }
}

/// Convert a YAML value into an order-preserving JSON value with sorted keys.
fn canonicalize(value: &Value) -> serde_json::Value {
    match value {
        Value::Null => serde_json::Value::Null,
        Value::Bool(inner) => serde_json::Value::Bool(*inner),
        Value::Number(inner) => match (inner.as_i64(), inner.as_u64(), inner.as_f64()) {
            (_, Some(unsigned), _) => serde_json::Value::from(unsigned),
            (Some(signed), _, _) => serde_json::Value::from(signed),
            (_, _, Some(float)) => serde_json::Number::from_f64(float)
                .map_or(serde_json::Value::Null, serde_json::Value::Number),
            _ => serde_json::Value::Null,
        },
        Value::String(inner) => serde_json::Value::String(inner.clone()),
        Value::Sequence(inner) => {
            serde_json::Value::Array(inner.iter().map(canonicalize).collect())
        }
        Value::Mapping(inner) => {
            let mut map = serde_json::Map::new();
            for (key, item) in inner {
                map.insert(scalar_key(key), canonicalize(item));
            }
            serde_json::Value::Object(map)
        }
        Value::Tagged(tagged) => canonicalize(&tagged.value),
    }
}

/// Render a mapping key as a JSON object key.
fn scalar_key(key: &Value) -> String {
    match key {
        Value::String(inner) => inner.clone(),
        other => serde_yaml::to_string(other)
            .map(|rendered| rendered.trim().to_string())
            .unwrap_or_default(),
    }
}

/// Convert a structure back into its canonical JSON bytes.
///
/// Used by tests and by callers that hold a typed lock without the original
/// document.
///
/// # Errors
///
/// Returns [`Error::Validation`] when the structure cannot be serialised.
pub fn to_canonical_json<T>(value: &T) -> Result<Vec<u8>, Error>
where
    T: Serialize,
{
    let yaml = serde_yaml::to_value(value)
        .map_err(|error| Error::Validation(format!("failed to canonicalise lock: {error}")))?;
    let mut rendered = serde_json::to_string(&canonicalize(&yaml))
        .map_err(|error| Error::Validation(format!("failed to canonicalise lock: {error}")))?;
    rendered.push('\n');
    Ok(rendered.into_bytes())
}

fn check_url(location: &str, url: &str, problems: &mut Vec<String>) {
    if !url.starts_with("https://") || url.len() <= "https://".len() {
        problems.push(format!("{location} must use HTTPS"));
    }
}

fn check_sha256(location: &str, digest: &str, problems: &mut Vec<String>) {
    if digest.len() != 64
        || !digest
            .bytes()
            .all(|byte| byte.is_ascii_hexdigit() && !byte.is_ascii_uppercase())
    {
        problems.push(format!(
            "{location} must be a lowercase hexadecimal SHA-256 digest"
        ));
    }
}

fn check_digest_reference(location: &str, reference: &str, problems: &mut Vec<String>) {
    let Some((_, digest)) = reference.rsplit_once("@sha256:") else {
        problems.push(format!("{location} must be pinned by a sha256 digest"));
        return;
    };
    check_sha256(&format!("{location} digest"), digest, problems);
}

fn check_relative_path(location: &str, path: &str, problems: &mut Vec<String>) {
    let candidate = Path::new(path);
    if path.trim().is_empty()
        || candidate.is_absolute()
        || candidate
            .components()
            .any(|component| matches!(component, std::path::Component::ParentDir))
    {
        problems.push(format!(
            "{location} must be a non-empty relative path that stays inside the cache"
        ));
    }
}

fn is_git_commit(value: &str) -> bool {
    value.len() == 40
        && value
            .bytes()
            .all(|byte| byte.is_ascii_digit() || (b'a'..=b'f').contains(&byte))
}

#[cfg(test)]
mod tests {
    use super::*;

    fn repository_lock() -> LockFile {
        let path = Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml");
        LockFile::load(&path).expect("the repository lock must parse")
    }

    /// Trimmed copy of `versions.lock.yaml` covering every structure the parser
    /// must understand.
    const MINIMAL_LOCK: &str = "\
schema_version: 2
platform: linux/amd64
fedora:
  release: \"44\"
  kernel: \"7.3.0-65.fc46\"
kubernetes:
  version: v1.37.0
  cri_o: v1.37.0
  crun: 1.29.1
  cni_plugins: v1.9.1
cilium:
  version: v1.20.2
  gateway_api: v1.6.2
cluster_api:
  version: v1.14.2
cert_manager:
  version: v1.21.2
  manifest:
    url: \"https://github.com/cert-manager/cert-manager/releases/download/v1.21.2/cert-manager.yaml\"
    sha256: \"e03b668ec8675214af6b0a671699d088f2601fa3878e0dbe1b41d3feafd1879f\"
cluster_api_hypervisor:
  version: v0.3.17
  commit: \"9633fede2b0f6c5cec40a93f935e9ae823768a99\"
  source:
    url: \"https://codeload.github.com/moeryomenko/cluster-api-hypervisor/tar.gz/refs/tags/v0.3.17\"
    sha256: \"160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4\"
  image:
    reference: \"ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:1bed4cf9a104e71c26a74fe89aa152fd600b6804f7b3959cf100d0124f079a10\"
    platform: linux/amd64
oci_images:
  - id: kind-node
    cache_path: oci/kind-node
    reference: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"
    platform: linux/amd64
artifacts:
  - id: cluster-api-v1.14.2-core-components
    cache_path: manifests/cluster-api-v1.14.2-core-components.yaml
    sha256: \"b2fff42cb5e35440ed963a463c5ab128004481b5a4336ea0005812be2ff7e2a8\"
    url: \"https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.14.2/core-components.yaml\"
guest_upgrade_artifacts:
  - id: kubelet-v1.37.0
    component: kubelet
    version: v1.37.0
    cache_path: guest/kubernetes/v1.37.0/kubelet-linux-amd64
    sha256: \"ee554f77da57ad40a5d5f8625ac9c4af8b75d9d5a259367a885e5e816954b044\"
    url: \"https://dl.k8s.io/v1.37.0/bin/linux/amd64/kubelet\"
kubernetes_upgrade_matrix:
  - kubernetes: v1.37.0
    kubelet_artifact: kubelet-v1.37.0
    control_plane_artifact: kubelet-v1.37.0
    cri_o: v1.37.0
    cri_o_artifact: kubelet-v1.37.0
kind:
  version: v0.33.0
  node_image: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"
packer:
  version: v1.16.1
cloud_hypervisor:
  version: v53.0
";

    #[test]
    fn repository_lock_parses() {
        let lock = repository_lock();
        assert_eq!(lock.schema_version, LOCK_SCHEMA_VERSION);
        assert_eq!(lock.kubernetes.version, "v1.37.0");
        assert_eq!(lock.kubernetes.cri_o, "v1.37.0");
        assert_eq!(lock.cluster_api.version, "v1.14.2");
        assert_eq!(lock.cluster_api_hypervisor.version, "v0.3.17");
        assert_eq!(
            lock.cluster_api_hypervisor.commit,
            "9633fede2b0f6c5cec40a93f935e9ae823768a99"
        );
        // The pinned images the lifecycle needs: the Kind node, the provider,
        // and the release proxy that drives the provider's own `DeleteVM`.
        assert_eq!(lock.oci_images.len(), 3);
        assert!(lock
            .oci_images
            .iter()
            .any(|image| image.id == "grpcurl-proxy"));
        assert_eq!(lock.artifacts.len(), 3);
        assert_eq!(lock.guest_upgrade_artifacts.len(), 22);
        assert_eq!(lock.kubernetes_upgrade_matrix.len(), 6);
        assert_eq!(lock.kind.version, "v0.33.0");
        assert!(lock
            .provider_image()
            .starts_with("ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:"));
        assert!(lock
            .kind_node_image()
            .starts_with("kindest/node:v1.37.0@sha256:"));
    }

    #[test]
    fn repository_lock_artifact_lookup_covers_both_groups() {
        let lock = repository_lock();
        let cert_manager = lock
            .artifact("cert-manager-v1.21.2-manifest")
            .expect("bootstrap artifact is found");
        assert_eq!(
            cert_manager.cache_path,
            "manifests/cert-manager-v1.21.2.yaml"
        );
        let crun = lock
            .artifact("crun-1.29.1")
            .expect("guest artifact is found");
        assert_eq!(crun.component.as_deref(), Some("crun"));
        assert!(lock.artifact("does-not-exist").is_none());
    }

    #[test]
    fn minimal_lock_parses() {
        let lock = LockFile::from_yaml_str(MINIMAL_LOCK).expect("minimal lock must parse");
        assert!(lock.kernel_comparison.is_none());
        assert_eq!(lock.bootstrap_artifacts().len(), 1);
        assert_eq!(lock.guest_artifacts().len(), 1);
        assert_eq!(lock.oci_images[0].id, "kind-node");
    }

    #[test]
    fn canonical_json_matches_python_shape() {
        let lock = LockFile::from_yaml_str(MINIMAL_LOCK).expect("minimal lock must parse");
        let rendered =
            String::from_utf8(lock.canonical_json().expect("canonical json")).expect("utf-8");
        assert!(rendered.ends_with("}\n"), "payload ends with a newline");
        assert!(!rendered.contains(": "), "compact separators only");
        assert!(!rendered.contains(", "), "compact separators only");
        let first_key = rendered.find("\"artifacts\"");
        let last_key = rendered.rfind("\"schema_version\"");
        assert!(
            matches!((first_key, last_key), (Some(first), Some(last)) if first < last),
            "keys are sorted"
        );
        assert!(rendered.contains("\"schema_version\":2"));
    }

    #[test]
    fn invalid_schema_version_is_rejected() {
        let source = MINIMAL_LOCK.replace("schema_version: 2", "schema_version: 1");
        let error = LockFile::from_yaml_str(&source).expect_err("schema 1 must be rejected");
        match error {
            LockFileError::Invalid { problems, .. } => assert!(
                problems
                    .iter()
                    .any(|problem| problem.contains("schema_version 1")),
                "unexpected problems: {problems:?}"
            ),
            other => panic!("unexpected error: {other}"),
        }
    }

    #[test]
    fn mutable_reference_is_rejected() {
        let source = MINIMAL_LOCK.replace(
            "reference: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"",
            "reference: \"kindest/node:latest\"",
        );
        let error = LockFile::from_yaml_str(&source).expect_err("mutable tag must fail");
        assert!(
            error.report().contains("sha256 digest"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn duplicate_artifact_id_is_rejected() {
        // A second artifact reusing an id from the first group.
        let duplicated = MINIMAL_LOCK.replace(
            "  - id: kubelet-v1.37.0\n    component: kubelet\n",
            "  - id: cluster-api-v1.14.2-core-components\n    component: kubelet\n",
        );
        let error = LockFile::from_yaml_str(&duplicated).expect_err("duplicate id must fail");
        assert!(
            error.report().contains("duplicate artifact id"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn absolute_cache_path_is_rejected() {
        let source = MINIMAL_LOCK.replace(
            "    cache_path: oci/kind-node",
            "    cache_path: /etc/passwd",
        );
        let error = LockFile::from_yaml_str(&source).expect_err("absolute path must fail");
        assert!(
            error.report().contains("stays inside the cache"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn parent_relative_cache_path_is_rejected() {
        let source = MINIMAL_LOCK.replace(
            "cache_path: manifests/cluster-api-v1.14.2-core-components.yaml",
            "cache_path: ../escape.yaml",
        );
        let error = LockFile::from_yaml_str(&source).expect_err("escaping path must fail");
        assert!(
            error.report().contains("stays inside the cache"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn http_url_is_rejected() {
        let source = MINIMAL_LOCK.replace("https://dl.k8s.io/v1.37.0", "http://dl.k8s.io/v1.37.0");
        let error = LockFile::from_yaml_str(&source).expect_err("plain HTTP must fail");
        assert!(
            error.report().contains("must use HTTPS"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn bad_commit_is_rejected() {
        let source = MINIMAL_LOCK.replace(
            "commit: \"9633fede2b0f6c5cec40a93f935e9ae823768a99\"",
            "commit: \"main\"",
        );
        let error = LockFile::from_yaml_str(&source).expect_err("branch name must fail");
        assert!(
            error.report().contains("Git commit"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn dangling_matrix_reference_is_rejected() {
        let source = MINIMAL_LOCK.replace(
            "kubelet_artifact: kubelet-v1.37.0",
            "kubelet_artifact: kubelet-v0.0.0",
        );
        let error = LockFile::from_yaml_str(&source).expect_err("dangling reference must fail");
        assert!(
            error.report().contains("must reference a locked artifact"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn missing_required_field_is_rejected() {
        let source = MINIMAL_LOCK.replace(
            "kind:\n  version: v0.33.0\n  node_image: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"\n",
            "",
        );
        let error = LockFile::from_yaml_str(&source).expect_err("kind section is required");
        assert!(
            matches!(error, LockFileError::Schema { .. }),
            "a missing section is a schema error, got: {error}"
        );
        assert!(
            error.report().contains("missing field `kind`"),
            "report: {}",
            error.report()
        );
    }

    #[test]
    fn load_reports_missing_file() {
        let error = LockFile::load(Path::new("/nonexistent/versions.lock.yaml"))
            .expect_err("missing file must fail");
        assert!(error.report().contains("/nonexistent/versions.lock.yaml"));
    }

    #[test]
    fn load_reports_path_of_invalid_file() {
        let directory = tempfile::tempdir().expect("temp dir");
        let path = directory.path().join("versions.lock.yaml");
        fs::write(
            &path,
            MINIMAL_LOCK.replace("schema_version: 2", "schema_version: 3"),
        )
        .expect("write lock");
        let error = LockFile::load(&path).expect_err("bad schema must fail");
        assert!(error.report().contains("versions.lock.yaml"));
        assert!(error.report().contains("schema_version 3"));
    }

    #[test]
    fn to_canonical_json_round_trips_typed_structure() {
        let lock = LockFile::from_yaml_str(MINIMAL_LOCK).expect("minimal lock must parse");
        let document = lock.document.clone().expect("document retained");
        let typed = to_canonical_json(&document).expect("canonical json");
        assert_eq!(typed, lock.canonical_json().expect("canonical json"));
    }
}
