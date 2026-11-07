//! CAPI addon resource-set Secret generation.
//!
//! This is the in-process replacement for `scripts/generate_capi_addons.py`.
//! It reads the committed addon source trees (`cilium/`, `coredns/`, `rbac/`)
//! and writes Kubernetes Secret manifests of type
//! `addons.cluster.x-k8s.io/resource-set` plus one `ClusterResourceSet` per
//! addon. Cilium payloads are split across several Secrets because a single
//! Secret is capped near 1 MiB.
//!
//! The output is byte-compatible with the Python generator: same canonical
//! data keys, same base64 payloads, same first-fit greedy packing, same
//! `cilium-manifests-<n>` naming, and the same emitted YAML shape.
//!
//! # Determinism
//!
//! Every directory listing is sorted by canonical key before packing, so two
//! runs over the same tree produce identical bytes.

use std::path::{Path, PathBuf};

use serde_json::{json, Value};

use crate::error::{Error, IoOp};

/// Kubernetes namespace the addon Secrets are created in.
pub const DEFAULT_NAMESPACE: &str = "default";
/// Secret type the ClusterResourceSet controller consumes.
pub const RESOURCE_SET_TYPE: &str = "addons.cluster.x-k8s.io/resource-set";
/// Secret name prefix for the split Cilium payloads.
pub const CILIUM_BASE_NAME: &str = "cilium-manifests";
/// Secret name for the CoreDNS payload.
pub const COREDNS_BASE_NAME: &str = "coredns-manifests";
/// Secret name for the RBAC payload.
pub const RBAC_BASE_NAME: &str = "rbac-manifests";
/// Conservative per-Secret threshold used when no previous payload exists.
pub const DEFAULT_CILIUM_LIMIT: usize = 900 * 1024;
/// Kubernetes' practical per-object limit.
pub const SECRET_LIMIT: usize = 1024 * 1024;
/// Headroom kept below [`SECRET_LIMIT`] when deriving a threshold.
pub const SECRET_LIMIT_HEADROOM: usize = 4096;

/// One source manifest carried by a Secret.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ManifestEntry {
    /// Canonical Secret data key, with every `/` replaced by `--`.
    pub key: String,
    /// Absolute path of the source file.
    pub path: PathBuf,
    /// Raw file bytes.
    pub content: Vec<u8>,
}

impl ManifestEntry {
    /// Length of the base64 payload, as packed against the threshold.
    #[must_use]
    pub fn encoded_size(&self) -> usize {
        base64_len(self.content.len())
    }
}

/// A set of manifests that fit into one Secret.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct SecretGroup {
    /// The Secret's `metadata.name`.
    pub name: String,
    /// The manifests carried by the Secret, sorted by key.
    pub entries: Vec<ManifestEntry>,
}

impl SecretGroup {
    /// Total encoded payload size of the group.
    #[must_use]
    pub fn encoded_size(&self) -> usize {
        self.entries.iter().map(ManifestEntry::encoded_size).sum()
    }
}

/// A fully assembled Secret manifest.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct GeneratedSecret {
    /// `metadata.name`.
    pub name: String,
    /// Canonical key to base64 payload, sorted by key.
    pub data: Vec<(String, String)>,
    /// Target namespace.
    pub namespace: String,
}

/// The addons the generator knows how to package.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Addon {
    /// Cilium: recursive tree, split across several Secrets.
    Cilium,
    /// CoreDNS: top-level files, one Secret.
    CoreDns,
    /// RBAC: top-level files, one Secret.
    Rbac,
}

impl Addon {
    /// Directory name under the repository root.
    #[must_use]
    pub fn directory(self) -> &'static str {
        match self {
            Self::Cilium => "cilium",
            Self::CoreDns => "coredns",
            Self::Rbac => "rbac",
        }
    }

    /// Base Secret name.
    #[must_use]
    pub fn base_name(self) -> &'static str {
        match self {
            Self::Cilium => CILIUM_BASE_NAME,
            Self::CoreDns => COREDNS_BASE_NAME,
            Self::Rbac => RBAC_BASE_NAME,
        }
    }

    /// Whether subdirectories are part of the payload.
    #[must_use]
    pub fn recursive(self) -> bool {
        matches!(self, Self::Cilium)
    }

    /// The three addons, in generation order.
    #[must_use]
    pub fn all() -> [Self; 3] {
        [Self::Rbac, Self::CoreDns, Self::Cilium]
    }
}

/// The length of the base64 encoding of `bytes`, without materialising it.
#[must_use]
pub fn base64_len(bytes: usize) -> usize {
    bytes.div_ceil(3) * 4
}

/// Convert an addon-relative path into its canonical Secret data key.
///
/// Top-level file names stay as they are; every `/` in a nested path becomes
/// `--`, so `install/00-crds/foo.yaml` becomes `install--00-crds--foo.yaml`.
#[must_use]
pub fn canonical_key(relative: &Path) -> String {
    relative
        .components()
        .map(|component| component.as_os_str().to_string_lossy())
        .collect::<Vec<_>>()
        .join("--")
}

/// Discover the `*.yaml` manifests under `directory`, sorted by canonical key.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when the directory is missing or holds no YAML,
/// and [`Error::Io`] when a file cannot be read.
pub fn discover_manifests(directory: &Path, recursive: bool) -> Result<Vec<ManifestEntry>, Error> {
    if !directory.is_dir() {
        return Err(Error::Cluster(format!(
            "addon directory not found: {}",
            directory.display()
        )));
    }

    let mut files = Vec::new();
    collect_yaml_files(directory, recursive, &mut files)?;
    files.sort();

    if files.is_empty() {
        return Err(Error::Cluster(format!(
            "no YAML files found under {}",
            directory.display()
        )));
    }

    let mut entries = Vec::with_capacity(files.len());
    for path in files {
        let relative = path.strip_prefix(directory).unwrap_or(&path);
        let content =
            std::fs::read(&path).map_err(|source| Error::io(IoOp::Read, &path, source))?;
        entries.push(ManifestEntry {
            key: canonical_key(relative),
            path,
            content,
        });
    }
    entries.sort_by(|left, right| left.key.cmp(&right.key));

    if let Some(duplicate) = first_duplicate_key(&entries) {
        return Err(Error::Cluster(format!(
            "duplicate canonical keys under {}: [\"{duplicate}\"]",
            directory.display()
        )));
    }

    Ok(entries)
}

/// Collect `*.yaml` files, recursing into subdirectories when asked.
fn collect_yaml_files(
    directory: &Path,
    recursive: bool,
    into: &mut Vec<PathBuf>,
) -> Result<(), Error> {
    let entries =
        std::fs::read_dir(directory).map_err(|source| Error::io(IoOp::Read, directory, source))?;
    for entry in entries {
        let entry = entry.map_err(|source| Error::io(IoOp::Read, directory, source))?;
        let path = entry.path();
        if path.is_dir() {
            if recursive {
                collect_yaml_files(&path, recursive, into)?;
            }
            continue;
        }
        if !path.is_file() {
            continue;
        }
        if path
            .extension()
            .is_some_and(|extension| extension == "yaml")
        {
            into.push(path);
        }
    }
    Ok(())
}

/// The first key that appears more than once, if any.
fn first_duplicate_key(entries: &[ManifestEntry]) -> Option<String> {
    entries
        .windows(2)
        .find(|pair| pair[0].key == pair[1].key)
        .map(|pair| pair[0].key.clone())
}

/// Split `entries` into Secret groups with first-fit greedy packing.
///
/// Groups are named `<base_name>-1`, `<base_name>-2`, … A single manifest
/// larger than the threshold cannot be split and is reported as an error.
///
/// # Errors
///
/// Returns [`Error::Cluster`] when one manifest exceeds the threshold.
pub fn split_by_size(
    entries: &[ManifestEntry],
    base_name: &str,
    threshold: usize,
) -> Result<Vec<SecretGroup>, Error> {
    let mut sorted: Vec<&ManifestEntry> = entries.iter().collect();
    sorted.sort_by(|left, right| left.key.cmp(&right.key));

    let mut groups: Vec<SecretGroup> = Vec::new();
    for entry in sorted {
        let size = entry.encoded_size();
        if size > threshold {
            return Err(Error::Cluster(format!(
                "manifest {} has encoded size {size} which exceeds the per-Secret limit of \
                 {threshold} bytes; cannot split a single file",
                entry.path.display()
            )));
        }
        let fits = groups
            .last()
            .is_some_and(|group| group.encoded_size() + size <= threshold);
        if !fits {
            groups.push(SecretGroup {
                name: format!("{base_name}-{}", groups.len() + 1),
                entries: Vec::new(),
            });
        }
        if let Some(group) = groups.last_mut() {
            group.entries.push(entry.clone());
        }
    }
    Ok(groups)
}

/// Derive the Cilium threshold from the largest payload already generated.
///
/// The threshold is 110% of the largest existing base64 payload, capped below
/// [`SECRET_LIMIT`]. Without a previous payload the conservative
/// [`DEFAULT_CILIUM_LIMIT`] is used.
#[must_use]
pub fn default_threshold(existing: &[&GeneratedSecret]) -> usize {
    let mut largest = 0;
    for secret in existing {
        for (_, payload) in &secret.data {
            largest = largest.max(payload.len());
        }
    }
    if largest == 0 {
        return DEFAULT_CILIUM_LIMIT;
    }
    let scaled = largest.saturating_mul(110) / 100;
    scaled.min(SECRET_LIMIT - SECRET_LIMIT_HEADROOM)
}

/// Assemble a Secret manifest from a group.
#[must_use]
pub fn assemble_secret(group: &SecretGroup, namespace: &str) -> GeneratedSecret {
    let mut data: Vec<(String, String)> = group
        .entries
        .iter()
        .map(|entry| (entry.key.clone(), base64_encode(&entry.content)))
        .collect();
    data.sort_by(|left, right| left.0.cmp(&right.0));
    GeneratedSecret {
        name: group.name.clone(),
        data,
        namespace: namespace.to_string(),
    }
}

/// The `ClusterResourceSet` manifest that points at `secret_names`.
#[must_use]
pub fn crs_manifest(
    crs_name: &str,
    secret_names: &[String],
    cluster_name: &str,
    namespace: &str,
) -> Value {
    let resources: Vec<Value> = secret_names
        .iter()
        .map(|name| json!({"kind": "Secret", "name": name}))
        .collect();
    json!({
        "apiVersion": "addons.cluster.x-k8s.io/v1beta2",
        "kind": "ClusterResourceSet",
        "metadata": {"name": crs_name, "namespace": namespace},
        "spec": {
            "clusterSelector": {"matchLabels": {"cluster.x-k8s.io/cluster-name": cluster_name}},
            "resources": resources,
        }
    })
}

/// Render a Secret manifest as YAML, matching the Python emitter.
///
/// `serde_yaml` quotes and folds long scalars, which would change the bytes
/// `kubectl apply` receives, so the document is written directly: a fixed
/// header followed by one `  <key>: <payload>` line per data entry.
#[must_use]
pub fn serialize_secret(secret: &GeneratedSecret) -> String {
    let mut out = String::with_capacity(
        secret
            .data
            .iter()
            .map(|(key, value)| key.len() + value.len() + 4)
            .sum::<usize>()
            + 128,
    );
    out.push_str("apiVersion: v1\n");
    out.push_str("kind: Secret\n");
    out.push_str("metadata:\n");
    out.push_str(&format!("  name: {}\n", secret.name));
    out.push_str(&format!("  namespace: {}\n", secret.namespace));
    out.push_str(&format!("type: {RESOURCE_SET_TYPE}\n"));
    out.push_str("data:\n");
    for (key, payload) in &secret.data {
        out.push_str("  ");
        out.push_str(key);
        out.push_str(": ");
        out.push_str(payload);
        out.push('\n');
    }
    out
}

/// Render a `ClusterResourceSet` manifest as YAML, matching the Python emitter.
///
/// The document shape is fixed and small, so the order of keys is written out
/// explicitly instead of relying on a serializer's ordering.
#[must_use]
pub fn serialize_crs(crs: &Value) -> String {
    let name = crs["metadata"]["name"].as_str().unwrap_or_default();
    let namespace = crs["metadata"]["namespace"]
        .as_str()
        .unwrap_or(DEFAULT_NAMESPACE);
    let cluster_name = crs["spec"]["clusterSelector"]["matchLabels"]
        ["cluster.x-k8s.io/cluster-name"]
        .as_str()
        .unwrap_or_default();
    let empty = Vec::new();
    let resources = crs["spec"]["resources"].as_array().unwrap_or(&empty);

    let mut out = String::new();
    out.push_str("apiVersion: addons.cluster.x-k8s.io/v1beta2\n");
    out.push_str("kind: ClusterResourceSet\n");
    out.push_str("metadata:\n");
    out.push_str(&format!("  name: {name}\n"));
    out.push_str(&format!("  namespace: {namespace}\n"));
    out.push_str("spec:\n");
    out.push_str("  clusterSelector:\n");
    out.push_str("    matchLabels:\n");
    out.push_str(&format!(
        "      cluster.x-k8s.io/cluster-name: {cluster_name}\n"
    ));
    out.push_str("  resources:\n");
    for resource in resources {
        out.push_str("  - kind: ");
        out.push_str(resource["kind"].as_str().unwrap_or("Secret"));
        out.push('\n');
        out.push_str("    name: ");
        out.push_str(resource["name"].as_str().unwrap_or_default());
        out.push('\n');
    }
    out
}

/// One addon's generated output.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct AddonOutput {
    /// The addon this output belongs to.
    pub addon: Addon,
    /// The generated Secret files, in Secret-name order.
    pub secrets: Vec<PathBuf>,
    /// The generated `ClusterResourceSet` file.
    pub crs: PathBuf,
}

/// What a generation run produced.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct GeneratedAddons {
    /// One entry per addon, in [`Addon::all`] order.
    pub addons: Vec<AddonOutput>,
}

impl GeneratedAddons {
    /// Every generated file, Secrets and ClusterResourceSets alike.
    #[must_use]
    pub fn files(&self) -> Vec<PathBuf> {
        let mut files = Vec::new();
        for addon in &self.addons {
            files.extend(addon.secrets.iter().cloned());
            files.push(addon.crs.clone());
        }
        files
    }
}

/// Everything the generator needs to know to run.
#[derive(Debug, Clone)]
pub struct AddonGenerator {
    /// Repository root holding the addon source trees.
    pub repo_root: PathBuf,
    /// Directory the generated YAML is written to.
    pub output_dir: PathBuf,
    /// Namespace the Secrets and ClusterResourceSets land in.
    pub namespace: String,
    /// CAPI cluster name the ClusterResourceSets select.
    pub cluster_name: String,
    /// Explicit Cilium threshold, or `None` to derive one.
    pub cilium_limit: Option<usize>,
}

impl AddonGenerator {
    /// A generator with the shipped defaults.
    #[must_use]
    pub fn new(repo_root: impl Into<PathBuf>, output_dir: impl Into<PathBuf>) -> Self {
        Self {
            repo_root: repo_root.into(),
            output_dir: output_dir.into(),
            namespace: DEFAULT_NAMESPACE.to_string(),
            cluster_name: "k8labs".to_string(),
            cilium_limit: None,
        }
    }

    /// Override the CAPI cluster name the ClusterResourceSets select.
    #[must_use]
    pub fn with_cluster_name(mut self, cluster_name: impl Into<String>) -> Self {
        self.cluster_name = cluster_name.into();
        self
    }

    /// Override the Cilium per-Secret threshold.
    #[must_use]
    pub fn with_cilium_limit(mut self, limit: usize) -> Self {
        self.cilium_limit = Some(limit);
        self
    }

    /// Generate every addon Secret and ClusterResourceSet.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Cluster`] for a missing source tree, an empty tree, a
    /// duplicate key, or a manifest too large for one Secret, and [`Error::Io`]
    /// when a file cannot be read or written.
    pub fn generate(&self) -> Result<GeneratedAddons, Error> {
        std::fs::create_dir_all(&self.output_dir)
            .map_err(|source| Error::io(IoOp::CreateDir, &self.output_dir, source))?;

        let mut generated = GeneratedAddons::default();
        for addon in Addon::all() {
            let entries =
                discover_manifests(&self.repo_root.join(addon.directory()), addon.recursive())?;

            let groups = match addon {
                Addon::Cilium => {
                    let threshold = self.cilium_limit.unwrap_or(DEFAULT_CILIUM_LIMIT);
                    split_by_size(&entries, addon.base_name(), threshold)?
                }
                Addon::CoreDns | Addon::Rbac => vec![SecretGroup {
                    name: addon.base_name().to_string(),
                    entries,
                }],
            };

            let mut secrets = Vec::with_capacity(groups.len());
            let mut secret_names = Vec::with_capacity(groups.len());
            for group in &groups {
                let secret = assemble_secret(group, &self.namespace);
                let path = self.output_dir.join(format!("{}.yaml", secret.name));
                write_file(&path, serialize_secret(&secret).as_bytes())?;
                secret_names.push(secret.name.clone());
                secrets.push(path);
            }

            let crs_name = format!("{}-crs", addon.directory());
            let crs = crs_manifest(
                &crs_name,
                &secret_names,
                &self.cluster_name,
                &self.namespace,
            );
            let crs_path = self.output_dir.join(format!("{crs_name}.yaml"));
            write_file(&crs_path, serialize_crs(&crs).as_bytes())?;

            generated.addons.push(AddonOutput {
                addon,
                secrets,
                crs: crs_path,
            });
        }
        Ok(generated)
    }

    /// The tracked `capi/addons/<addon>-crs.yaml` file an addon belongs to.
    #[must_use]
    pub fn tracked_crs_path(&self, addon: Addon) -> PathBuf {
        self.repo_root
            .join("capi")
            .join("addons")
            .join(format!("{}-crs.yaml", addon.directory()))
    }

    /// Re-render the committed `capi/addons/<addon>-crs.yaml` files when their
    /// content drifted from what the source trees produce.
    ///
    /// Only files that already exist are touched, matching the Python
    /// generator: a missing tracked file is not created.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when a tracked file cannot be read or written.
    pub fn sync_tracked_crs(&self, generated: &GeneratedAddons) -> Result<Vec<PathBuf>, Error> {
        let mut updated = Vec::new();
        for output in &generated.addons {
            let tracked = self.tracked_crs_path(output.addon);
            if !tracked.is_file() {
                continue;
            }
            let rendered = std::fs::read_to_string(&output.crs)
                .map_err(|source| Error::io(IoOp::Read, &output.crs, source))?;
            let current = std::fs::read_to_string(&tracked)
                .map_err(|source| Error::io(IoOp::Read, &tracked, source))?;
            if current == rendered {
                continue;
            }
            write_file(&tracked, rendered.as_bytes())?;
            updated.push(tracked);
        }
        Ok(updated)
    }
}

/// Write `content` to `path` through a temporary file, so a reader never sees a
/// half-written manifest.
fn write_file(path: &Path, content: &[u8]) -> Result<(), Error> {
    if let Some(parent) = path.parent() {
        std::fs::create_dir_all(parent)
            .map_err(|source| Error::io(IoOp::CreateDir, parent, source))?;
    }
    let mut temporary = path.as_os_str().to_owned();
    temporary.push(".tmp");
    let temporary = PathBuf::from(temporary);
    std::fs::write(&temporary, content)
        .map_err(|source| Error::io(IoOp::Write, &temporary, source))?;
    std::fs::rename(&temporary, path).map_err(|source| Error::io(IoOp::Write, path, source))
}

/// Standard base64 (RFC 4648 §4) with padding, as Kubernetes expects.
#[must_use]
pub fn base64_encode(input: &[u8]) -> String {
    const TABLE: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut out = String::with_capacity(base64_len(input.len()));
    for chunk in input.chunks(3) {
        let bytes = [
            chunk[0],
            *chunk.get(1).unwrap_or(&0),
            *chunk.get(2).unwrap_or(&0),
        ];
        let value = (u32::from(bytes[0]) << 16) | (u32::from(bytes[1]) << 8) | u32::from(bytes[2]);
        out.push(char::from(TABLE[((value >> 18) & 0x3F) as usize]));
        out.push(char::from(TABLE[((value >> 12) & 0x3F) as usize]));
        out.push(if chunk.len() > 1 {
            char::from(TABLE[((value >> 6) & 0x3F) as usize])
        } else {
            '='
        });
        out.push(if chunk.len() > 2 {
            char::from(TABLE[(value & 0x3F) as usize])
        } else {
            '='
        });
    }
    out
}

#[cfg(test)]
#[path = "tests/addons.rs"]
mod tests;
