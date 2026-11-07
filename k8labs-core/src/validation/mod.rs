//! Validation of Cluster API manifests against the configuration and lock.
//!
//! The validator answers one question: *would this manifest set apply cleanly
//! and produce the cluster `k8labs.yaml` describes?* It runs in layers, so an
//! operator sees the cheapest failure first:
//!
//! 1. [`yaml`] parses every document and extracts its identity;
//! 2. [`schema`] checks the structure of each known kind;
//! 3. [`capi`] checks the relations inside the set — duplicates, template
//!    references, the ClusterClass/topology pair, and the Cluster name the
//!    configuration expects;
//! 4. [`cross_ref`] compares every restated value with `k8labs.yaml` and
//!    `versions.lock.yaml`.
//!
//! A document whose identity is unreadable stops the later layers for that
//! document only: it cannot be cross-referenced, and its failure is already
//! reported.

pub mod capi;
pub mod cross_ref;
pub mod schema;
pub mod yaml;

use std::collections::{BTreeMap, BTreeSet};
use std::fs;
use std::path::{Path, PathBuf};

use serde::Serialize;

use crate::config::Config;
use crate::error::{Error, IoOp};
use crate::lock::LockFile;
use crate::validation::capi::DocumentIndex;
use crate::validation::cross_ref::{ConfigFacts, Objects};
use crate::validation::yaml::Manifest;

/// The label Cluster API copies onto topology-managed objects and that
/// `ClusterResourceSet` selectors normally key off.
pub const CLUSTER_NAME_LABEL: &str = "cluster.x-k8s.io/cluster-name";

/// Minimal identity of an object, used by the checks that only need to know
/// what a manifest set declares.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct NamespacedKind {
    /// The object kind.
    pub kind: String,
    /// The object name.
    pub name: String,
    /// The object namespace, when it declares one.
    pub namespace: Option<String>,
    /// `metadata.labels` with string values.
    pub labels: BTreeMap<String, String>,
    /// The `cluster.x-k8s.io/cluster-name` label, when present.
    pub cluster_name_label: Option<String>,
}

/// One validation failure.
#[derive(Debug, Clone, PartialEq, Eq, Serialize)]
pub struct Issue {
    /// The file the failure belongs to.
    pub path: String,
    /// The object the failure belongs to, for example `Cluster k8labs`.
    pub object: String,
    /// What is wrong, in operator terms.
    pub message: String,
}

impl Issue {
    /// Build an issue for one manifest.
    #[must_use]
    pub fn new(manifest: &Manifest, message: impl Into<String>) -> Self {
        Self {
            path: manifest.path.display().to_string(),
            object: manifest.display_id(),
            message: message.into(),
        }
    }

    /// Build an issue that names a file and object directly.
    #[must_use]
    pub fn at(
        path: impl Into<String>,
        object: impl Into<String>,
        message: impl Into<String>,
    ) -> Self {
        Self {
            path: path.into(),
            object: object.into(),
            message: message.into(),
        }
    }

    /// Render the issue as one operator-facing line.
    #[must_use]
    pub fn render(&self) -> String {
        match (self.object.is_empty(), self.path.is_empty()) {
            (true, _) => self.message.clone(),
            (false, true) => format!("{}: {}", self.object, self.message),
            (false, false) => format!("{}: {}: {}", self.path, self.object, self.message),
        }
    }
}

/// The result of one validation run.
#[derive(Debug, Clone, Default, Serialize)]
pub struct ValidationReport {
    /// Files that were read, in the order they were given.
    pub files: Vec<String>,
    /// Every document that carried a readable identity.
    pub objects: Vec<NamespacedKind>,
    /// Whether the run is free of failures.
    pub ok: bool,
    /// Failures found; empty when `ok` is true.
    pub problems: Vec<Issue>,
}

impl ValidationReport {
    /// Render one line per problem.
    #[must_use]
    pub fn render_problems(&self) -> Vec<String> {
        self.problems.iter().map(Issue::render).collect()
    }

    /// Convert the report into the error the CLI returns.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Validation`] carrying every rendered problem.
    pub fn into_result(self) -> Result<Self, Error> {
        if self.ok {
            Ok(self)
        } else {
            Err(Error::Validation(self.render_problems().join("\n  - ")))
        }
    }
}

/// How much the validator may touch the host.
#[derive(Debug, Clone, Default)]
pub struct ValidationOptions {
    /// Check that files the manifest refers to exist on the host.
    pub deep: bool,
    /// Directory holding the addon ClusterResourceSets, searched for the
    /// Secrets they reference.
    pub addon_dir: Option<PathBuf>,
    /// Host directory image `path` values are resolved against when the path
    /// itself does not exist.
    pub image_search_root: Option<PathBuf>,
}

/// Runs every validation layer over one manifest set.
#[derive(Debug, Default)]
pub struct ManifestValidator {
    options: ValidationOptions,
}

impl ManifestValidator {
    /// A validator that reads only the manifests it is given.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Enable or disable the deep host checks.
    #[must_use]
    pub fn deep(mut self, deep: bool) -> Self {
        self.options.deep = deep;
        self
    }

    /// Search this directory for the Secrets addon sets reference.
    #[must_use]
    pub fn addon_dir(mut self, directory: Option<PathBuf>) -> Self {
        self.options.addon_dir = directory;
        self
    }

    /// Resolve image paths under this host directory.
    #[must_use]
    pub fn image_search_root(mut self, root: Option<PathBuf>) -> Self {
        self.options.image_search_root = root;
        self
    }

    /// Validate manifests on their own, without a configuration.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when a manifest cannot be read.
    pub fn validate_files(&self, paths: &[PathBuf]) -> Result<ValidationReport, Error> {
        let mut manifests = Vec::new();
        let mut files = Vec::new();
        let mut problems = Vec::new();
        for path in deduplicated(paths) {
            let source =
                fs::read_to_string(&path).map_err(|source| Error::io(IoOp::Read, &path, source))?;
            files.push(path.display().to_string());
            if let Some(parsed) = parse_manifests(&path, &source, &mut problems) {
                manifests.extend(parsed);
            }
        }
        Ok(self.finish(files, manifests, problems, None))
    }

    /// Validate the manifests one configured cluster names, comparing every
    /// cross-reference against the configuration and the lock.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when a manifest cannot be read and
    /// [`Error::Validation`] when `key` names no configured cluster.
    pub fn validate_cluster(
        &self,
        config: &Config,
        key: &str,
        lock: &LockFile,
        extra: &[PathBuf],
    ) -> Result<ValidationReport, Error> {
        let Some(cluster) = config.clusters.get(key) else {
            return Err(Error::Validation(format!(
                "unknown cluster {key:?}; defined clusters: {}",
                config.cluster_names().join(", ")
            )));
        };
        let mut paths = vec![cluster.manifest.clone()];
        paths.extend(extra.iter().cloned());

        let mut manifests = Vec::new();
        let mut files = Vec::new();
        let mut problems = Vec::new();
        for path in deduplicated(&paths) {
            let source =
                fs::read_to_string(&path).map_err(|source| Error::io(IoOp::Read, &path, source))?;
            files.push(path.display().to_string());
            if let Some(parsed) = parse_manifests(&path, &source, &mut problems) {
                manifests.extend(parsed);
            }
        }
        let facts = ConfigFacts::new(config, key, lock);
        Ok(self.finish(files, manifests, problems, facts))
    }

    /// Run the layers that need parsed manifests.
    fn finish(
        &self,
        files: Vec<String>,
        manifests: Vec<Manifest>,
        mut problems: Vec<Issue>,
        facts: Option<ConfigFacts<'_>>,
    ) -> ValidationReport {
        let index = DocumentIndex::build(&manifests);

        for manifest in &manifests {
            problems.extend(schema::check(manifest));
        }

        let references = capi::collect_references(&manifests);
        problems.extend(capi::dangling_references(&manifests, &references, &index));
        problems.extend(capi::check_reference_api_versions(&manifests));
        problems.extend(capi::duplicate_objects(&manifests));
        let expected = facts
            .as_ref()
            .map(|facts| facts.cluster.capi_name(facts.key).to_string());
        problems.extend(capi::check_cluster_topology(
            &manifests,
            expected.as_deref(),
        ));

        let clusters: Vec<NamespacedKind> = index
            .objects()
            .iter()
            .filter(|object| object.kind == "Cluster")
            .cloned()
            .collect();
        problems.extend(cross_ref::check_addons(
            &manifests,
            &clusters,
            self.options.addon_dir.as_deref(),
        ));

        if let Some(facts) = facts.as_ref() {
            let objects = Objects::build(&manifests);
            problems.extend(cross_ref::check_cluster(facts, &objects));
            problems.extend(cross_ref::check_templates(facts, &objects));
        }

        if self.options.deep {
            let root = self.options.image_search_root.clone();
            let resolve = move |path: &str| -> Option<PathBuf> {
                let candidate = PathBuf::from(path);
                if candidate.is_absolute() && candidate.is_file() {
                    return Some(candidate);
                }
                let file = candidate.file_name()?;
                let joined = root.as_ref()?.join(file);
                joined.is_file().then_some(joined)
            };
            problems.extend(cross_ref::check_image_files(&manifests, &resolve));
        }

        let objects = manifests
            .iter()
            .filter_map(|manifest| {
                let identity = manifest.identity().ok()?;
                Some(NamespacedKind {
                    kind: identity.kind,
                    name: identity.name,
                    namespace: identity.namespace,
                    labels: manifest.labels(),
                    cluster_name_label: manifest.cluster_name_label(),
                })
            })
            .collect::<Vec<_>>();

        ValidationReport {
            ok: problems.is_empty(),
            files,
            objects,
            problems,
        }
    }
}

fn deduplicated(paths: &[PathBuf]) -> Vec<PathBuf> {
    let mut seen = BTreeSet::new();
    paths
        .iter()
        .filter(|path| seen.insert((*path).clone()))
        .cloned()
        .collect()
}

/// Parse one file, folding YAML failures into the problem list.
fn parse_manifests(path: &Path, source: &str, problems: &mut Vec<Issue>) -> Option<Vec<Manifest>> {
    match yaml::parse_documents(path, source) {
        Ok(manifests) => {
            let mut valid = Vec::new();
            for manifest in manifests {
                match manifest.identity() {
                    Ok(_) => valid.push(manifest),
                    Err(messages) => {
                        for message in messages {
                            problems.push(Issue::at(
                                path.display().to_string(),
                                format!("document {}", manifest.document + 1),
                                message,
                            ));
                        }
                    }
                }
            }
            Some(valid)
        }
        Err(message) => {
            problems.push(Issue::at(path.display().to_string(), "", message));
            None
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn issue_rendering_names_path_object_and_message() {
        let issue = Issue::at("capi/cluster.yaml", "Cluster k8labs", "bad");
        assert_eq!(issue.render(), "capi/cluster.yaml: Cluster k8labs: bad");
        assert_eq!(
            Issue::at("", "Cluster k8labs", "bad").render(),
            "Cluster k8labs: bad"
        );
    }

    #[test]
    fn report_into_result_lists_every_problem() {
        let report = ValidationReport {
            problems: vec![
                Issue::at("a.yaml", "Cluster a", "first"),
                Issue::at("b.yaml", "Cluster b", "second"),
            ],
            ok: false,
            ..ValidationReport::default()
        };
        let error = report.into_result().expect_err("problems must fail");
        let rendered = error.report();
        assert!(rendered.contains("first"));
        assert!(rendered.contains("second"));
    }

    #[test]
    fn missing_file_is_an_io_error() {
        let error = ManifestValidator::new()
            .validate_files(&[PathBuf::from("/nonexistent/cluster.yaml")])
            .expect_err("missing file must fail");
        assert!(error.report().contains("/nonexistent/cluster.yaml"));
    }
}
