//! Multi-document YAML parsing and metadata extraction.
//!
//! A CAPI manifest is a stream of YAML documents: `---` separates them, and a
//! comment-only document is legal. Kubernetes objects are maps, so this module
//! reduces every document to a [`Manifest`] carrying the identity fields the
//! later checks need (`apiVersion`, `kind`, `metadata.name`,
//! `metadata.namespace`, labels) and keeps the raw [`Value`] for field lookups.
//!
//! Anything that is not a map — a bare scalar, a list — is reported as a
//! problem naming the document index, never silently skipped.

use std::collections::BTreeMap;
use std::path::{Path, PathBuf};

use serde::Deserialize;
use serde_yaml::{Mapping, Value};

/// One parsed Kubernetes object.
#[derive(Debug, Clone)]
pub struct Manifest {
    /// File the document came from.
    pub path: PathBuf,
    /// Zero-based document index inside that file.
    pub document: usize,
    /// Raw document, retained for field lookups.
    pub value: Value,
}

impl Manifest {
    /// Stable identifier used in every message, e.g. `Cluster k8labs`.
    #[must_use]
    pub fn display_id(&self) -> String {
        match (self.kind(), self.name()) {
            (Some(kind), Some(name)) => format!("{kind} {name}"),
            (Some(kind), None) => kind.to_string(),
            (None, Some(name)) => format!("<missing kind> {name}"),
            (None, None) => "<unnamed document>".to_string(),
        }
    }

    /// `apiVersion` when it is a string.
    #[must_use]
    pub fn api_version(&self) -> Option<&str> {
        self.value.get("apiVersion").and_then(Value::as_str)
    }

    /// `kind` when it is a string.
    #[must_use]
    pub fn kind(&self) -> Option<&str> {
        self.value.get("kind").and_then(Value::as_str)
    }

    /// `metadata.name` when it is a string.
    #[must_use]
    pub fn name(&self) -> Option<&str> {
        self.metadata_get("name").and_then(Value::as_str)
    }

    /// `metadata.namespace` when it is a string.
    #[must_use]
    pub fn namespace(&self) -> Option<&str> {
        self.metadata_get("namespace").and_then(Value::as_str)
    }

    /// `spec` when it is a mapping.
    #[must_use]
    pub fn spec(&self) -> Option<&Mapping> {
        self.value.get("spec").and_then(Value::as_mapping)
    }

    /// A top-level key.
    #[must_use]
    pub fn get(&self, key: &str) -> Option<&Value> {
        self.value.get(key)
    }

    /// A key inside `metadata`.
    #[must_use]
    pub fn metadata_get(&self, key: &str) -> Option<&Value> {
        self.value
            .get("metadata")
            .and_then(Value::as_mapping)?
            .get(key)
    }

    /// `metadata.labels` with string keys and values.
    #[must_use]
    pub fn labels(&self) -> BTreeMap<String, String> {
        let mut labels = BTreeMap::new();
        let Some(mapping) = self.metadata_get("labels").and_then(Value::as_mapping) else {
            return labels;
        };
        for (key, value) in mapping {
            if let (Some(key), Some(value)) = (key.as_str(), value.as_str()) {
                labels.insert(key.to_string(), value.to_string());
            }
        }
        labels
    }

    /// The `cluster.x-k8s.io/cluster-name` label, when present.
    #[must_use]
    pub fn cluster_name_label(&self) -> Option<String> {
        self.labels()
            .get(crate::validation::CLUSTER_NAME_LABEL)
            .cloned()
    }

    /// A dotted path lookup, for example `spec.template.spec.images`.
    #[must_use]
    pub fn lookup(&self, path: &str) -> Option<&Value> {
        lookup(&self.value, path)
    }
}

/// Walk a dotted `path` through nested mappings.
///
/// A segment may address a list element with `name[index]`, for example
/// `spec.workers.machineDeployments[0].class`.
#[must_use]
pub fn lookup<'a>(value: &'a Value, path: &str) -> Option<&'a Value> {
    path.split('.').try_fold(value, |current, segment| {
        let (key, index) = match segment.split_once('[') {
            Some((key, rest)) => (key, Some(rest.strip_suffix(']')?)),
            None => (segment, None),
        };
        let current = current.as_mapping()?.get(key)?;
        match index {
            None => Some(current),
            Some(index) => current.as_sequence()?.get(index.parse::<usize>().ok()?),
        }
    })
}

/// Read the documents of a YAML string.
///
/// Empty and comment-only documents are skipped; syntactically invalid YAML
/// fails the whole file because the document boundaries are then unknown.
///
/// # Errors
///
/// Returns the parser message when the stream is not valid YAML.
pub fn parse_documents(path: &Path, source: &str) -> Result<Vec<Manifest>, String> {
    let mut manifests = Vec::new();
    for (index, document) in serde_yaml::Deserializer::from_str(source).enumerate() {
        let value = Value::deserialize(document)
            .map_err(|error| format!("{}: document {}: {error}", path.display(), index + 1))?;
        if value.is_null() {
            continue;
        }
        manifests.push(Manifest {
            path: path.to_path_buf(),
            document: index,
            value,
        });
    }
    Ok(manifests)
}

/// The identity fields every Kubernetes object must carry.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct Identity {
    /// `apiVersion`.
    pub api_version: String,
    /// `kind`.
    pub kind: String,
    /// `metadata.name`.
    pub name: String,
    /// `metadata.namespace`, when the object names one.
    pub namespace: Option<String>,
}

impl Manifest {
    /// Extract and check the identity fields.
    ///
    /// # Errors
    ///
    /// Returns one message per missing or malformed identity field.
    pub fn identity(&self) -> Result<Identity, Vec<String>> {
        let mut problems = Vec::new();
        if !self.value.is_mapping() {
            problems.push("document is not a YAML mapping".to_string());
            return Err(problems);
        }
        let api_version = self.api_version().filter(|value| !value.trim().is_empty());
        if api_version.is_none() {
            problems.push("apiVersion is missing or empty".to_string());
        }
        let kind = self.kind().filter(|value| !value.trim().is_empty());
        if kind.is_none() {
            problems.push("kind is missing or empty".to_string());
        }
        let name = self.name().filter(|value| !value.trim().is_empty());
        if name.is_none() {
            problems.push("metadata.name is missing or empty".to_string());
        }
        match (api_version, kind, name) {
            (Some(api_version), Some(kind), Some(name)) if problems.is_empty() => Ok(Identity {
                api_version: api_version.to_string(),
                kind: kind.to_string(),
                name: name.to_string(),
                namespace: self.namespace().map(str::to_string),
            }),
            _ => Err(problems),
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn multi_document_stream_skips_comment_only_documents() {
        let source = "\
---
# only a comment
---
apiVersion: v1
kind: ConfigMap
metadata:
  name: one
---
---
apiVersion: v1
kind: Secret
metadata:
  name: two
";
        let documents = parse_documents(Path::new("fixture.yaml"), source).expect("valid YAML");
        // Two objects, both retained with their original document index; the
        // comment-only document between them is skipped, not reported.
        assert_eq!(documents.len(), 2);
        assert_eq!(documents[0].name(), Some("one"));
        assert_eq!(documents[0].document, 1);
        assert_eq!(documents[1].document, 3);
        assert_eq!(documents[1].kind(), Some("Secret"));
    }

    #[test]
    fn malformed_yaml_is_reported_with_the_path() {
        let error = parse_documents(Path::new("bad.yaml"), "a: [unclosed")
            .expect_err("malformed YAML must fail");
        assert!(error.contains("bad.yaml"), "error: {error}");
    }

    #[test]
    fn non_mapping_document_is_flagged() {
        let documents = parse_documents(Path::new("list.yaml"), "- one\n- two\n").expect("parses");
        assert_eq!(documents.len(), 1);
        let problems = documents[0].identity().expect_err("list is not an object");
        assert!(problems.iter().any(|problem| problem.contains("mapping")));
    }

    #[test]
    fn identity_reports_each_missing_field() {
        let documents =
            parse_documents(Path::new("missing.yaml"), "spec:\n  value: 1\n").expect("parses");
        let problems = documents[0].identity().expect_err("identity is incomplete");
        assert_eq!(problems.len(), 3);
    }

    #[test]
    fn lookup_addresses_list_elements() {
        let source = "\
spec:
  workers:
    machineDeployments:
      - name: md-0
        class: default-worker
      - name: md-custom
";
        let documents = parse_documents(Path::new("cluster.yaml"), source).expect("parses");
        assert_eq!(
            documents[0]
                .lookup("spec.workers.machineDeployments[0].name")
                .and_then(Value::as_str),
            Some("md-0")
        );
        assert!(documents[0]
            .lookup("spec.workers.machineDeployments[5].name")
            .is_none());
        assert!(documents[0]
            .lookup("spec.workers.machineDeployments[1].class")
            .is_none());
        assert!(documents[0].lookup("spec.missing.deployments[0]").is_none());
    }

    #[test]
    fn labels_and_namespace_are_extracted() {
        let source = "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: k8labs
  namespace: default
  labels:
    cluster.x-k8s.io/cluster-name: k8labs
";
        let documents = parse_documents(Path::new("cluster.yaml"), source).expect("parses");
        let manifest = &documents[0];
        assert_eq!(manifest.namespace(), Some("default"));
        assert_eq!(manifest.cluster_name_label().as_deref(), Some("k8labs"));
        assert_eq!(
            manifest.lookup("metadata.name").and_then(Value::as_str),
            Some("k8labs")
        );
        assert!(manifest.spec().is_none());
    }
}
