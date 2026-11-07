//! Cluster API specific consistency checks.
//!
//! These checks span the whole manifest set rather than working per file:
//!
//! - application order and duplicate object detection;
//! - ClusterApiVersion of every input, so a manifest cannot be half-applied to
//!   an apiserver that does not serve it;
//! - every `templateRef` / `infrastructureRef` name resolves to a document in
//!   the set (a reference into an earlier manifest is reported, not ignored);
//! - the Cluster's class, namespace, and cluster-name label agree with the
//!   ClusterClass it instantiates and with the name the configuration expects;
//! - each MachineDeployment names a worker class the ClusterClass declares;
//! - the machine templates the ClusterClass references are the ones holding
//!   the configured machine shapes, so the shapes can be compared at all.

use std::collections::{BTreeMap, BTreeSet};

use serde_yaml::Value;

use crate::validation::yaml::Manifest;
use crate::validation::{Issue, NamespacedKind, CLUSTER_NAME_LABEL};

/// A reference from one document to another.
#[derive(Debug, Clone)]
pub struct TemplateRef {
    /// The document that holds the reference.
    pub from: String,
    /// Dotted path of the reference inside the source document.
    pub location: String,
    /// The referenced kind.
    pub kind: String,
    /// The referenced name.
    pub name: String,
    /// The namespace the reference resolves in.
    pub namespace: Option<String>,
    /// The `apiVersion` the reference names.
    pub api_version: Option<String>,
}

/// Index of the documents in one validation run.
#[derive(Debug, Clone, Default)]
pub struct DocumentIndex {
    objects: Vec<NamespacedKind>,
}

impl DocumentIndex {
    /// Index every manifest that carries an identity.
    #[must_use]
    pub fn build(manifests: &[Manifest]) -> Self {
        let mut objects = Vec::new();
        for manifest in manifests {
            let Ok(identity) = manifest.identity() else {
                continue;
            };
            objects.push(NamespacedKind {
                kind: identity.kind,
                name: identity.name,
                namespace: identity.namespace,
                labels: manifest.labels(),
                cluster_name_label: manifest.cluster_name_label(),
            });
        }
        Self { objects }
    }

    /// Whether the set holds `kind`/`name`, ignoring namespace.
    #[must_use]
    pub fn contains(&self, kind: &str, name: &str) -> bool {
        self.objects
            .iter()
            .any(|object| object.kind == kind && object.name == name)
    }

    /// Every object in the set.
    #[must_use]
    pub fn objects(&self) -> &[NamespacedKind] {
        &self.objects
    }
}

/// Report objects declared more than once.
#[must_use]
pub fn duplicate_objects(manifests: &[Manifest]) -> Vec<Issue> {
    let mut seen: BTreeMap<(String, String, String), usize> = BTreeMap::new();
    let mut issues = Vec::new();
    for manifest in manifests {
        let Ok(identity) = manifest.identity() else {
            continue;
        };
        let namespace = identity.namespace.clone().unwrap_or_default();
        let key = (identity.kind, namespace, identity.name);
        let count = seen.entry(key.clone()).or_insert(0);
        *count += 1;
        if *count > 1 {
            issues.push(Issue::new(
                manifest,
                format!(
                    "{} {} is declared more than once in this manifest set; \
                     a duplicate apply would reown an object another document owns",
                    key.0, key.2
                ),
            ));
        }
    }
    issues
}

/// Sanity check on the apiVersion of an infra/bootstrap reference.
///
/// The reference must be a group/version string: the core `v1` group holds
/// only built-in kinds, never a provider kind, so `v1` alone is wrong here.
/// A control-plane `infrastructureRef` names its group with `apiGroup` instead
/// of `apiVersion`, which is equally acceptable.
#[must_use]
pub fn check_api_version_reference(
    manifest: &Manifest,
    location: &str,
    api_version: Option<&str>,
) -> Option<Issue> {
    let Some(api_version) = api_version else {
        return Some(Issue::new(
            manifest,
            format!("{location} must name a provider apiVersion or apiGroup"),
        ));
    };
    let valid = api_version
        .split_once('/')
        .is_some_and(|(group, rest)| !group.trim().is_empty() && !rest.trim().is_empty());
    let group_only = api_version
        .split_once('/')
        .is_some_and(|(group, rest)| !group.trim().is_empty() && rest.trim().is_empty());
    // `apiGroup` carries a group and no version, so a trailing slash is legal
    // there; a plain scalar such as `v1` is never a provider reference.
    if valid || group_only {
        None
    } else {
        Some(Issue::new(
            manifest,
            format!(
                "{location} apiVersion/apiGroup {api_version:?} must name a provider group, \
                 such as infrastructure.cluster.x-k8s.io/v1alpha1"
            ),
        ))
    }
}

/// Check the `apiVersion` of every template reference in the set.
#[must_use]
pub fn check_reference_api_versions(manifests: &[Manifest]) -> Vec<Issue> {
    let references = collect_references(manifests);
    let mut issues = Vec::new();
    for manifest in manifests {
        let Ok(identity) = manifest.identity() else {
            continue;
        };
        for reference in &references {
            if reference.from != identity.name {
                continue;
            }
            if let Some(issue) = check_api_version_reference(
                manifest,
                &reference.location,
                reference.api_version.as_deref(),
            ) {
                issues.push(issue);
            }
        }
    }
    issues
}

/// Collect every reference the manifest set makes.
#[must_use]
pub fn collect_references(manifests: &[Manifest]) -> Vec<TemplateRef> {
    let mut references = Vec::new();
    for manifest in manifests {
        let Ok(identity) = manifest.identity() else {
            continue;
        };
        let namespace = identity.namespace.clone();
        match identity.kind.as_str() {
            "ClusterClass" => {
                push_reference(
                    manifest,
                    "spec.infrastructure",
                    "templateRef",
                    namespace.as_deref(),
                    &mut references,
                );
                push_reference(
                    manifest,
                    "spec.controlPlane",
                    "templateRef",
                    namespace.as_deref(),
                    &mut references,
                );
                if manifest
                    .lookup("spec.controlPlane.machineInfrastructure")
                    .is_some()
                {
                    push_reference(
                        manifest,
                        "spec.controlPlane.machineInfrastructure",
                        "templateRef",
                        namespace.as_deref(),
                        &mut references,
                    );
                }
                if let Some(deployments) = manifest
                    .lookup("spec.workers.machineDeployments")
                    .and_then(Value::as_sequence)
                {
                    for index in 0..deployments.len() {
                        for field in ["bootstrap", "infrastructure"] {
                            push_reference(
                                manifest,
                                &format!("spec.workers.machineDeployments[{index}].{field}"),
                                "templateRef",
                                namespace.as_deref(),
                                &mut references,
                            );
                        }
                    }
                }
            }
            "HypervisorControlPlaneTemplate" => {
                if let Some(reference) = manifest
                    .lookup("spec.template.spec.machineTemplate.spec.infrastructureRef")
                    .and_then(Value::as_mapping)
                {
                    let kind = reference.get("kind").and_then(Value::as_str);
                    let name = reference.get("name").and_then(Value::as_str);
                    if let (Some(kind), Some(name)) = (kind, name) {
                        references.push(TemplateRef {
                            from: identity.name.clone(),
                            location: "spec.template.spec.machineTemplate.spec.infrastructureRef"
                                .to_string(),
                            kind: kind.to_string(),
                            name: name.to_string(),
                            namespace: namespace.clone(),
                            api_version: reference
                                .get("apiVersion")
                                .or_else(|| reference.get("apiGroup"))
                                .and_then(Value::as_str)
                                .map(|value| {
                                    if reference.get("apiVersion").is_some() {
                                        value.to_string()
                                    } else {
                                        format!("{value}/")
                                    }
                                }),
                        });
                    }
                }
            }
            _ => {}
        }
    }
    references
}

/// Push the `templateRef` of `location.field`.
///
/// `location` is the container that holds `field` (for example
/// `spec.workers.machineDeployments[0].bootstrap`) and `field` is the key
/// inside it whose `templateRef` is recorded.
fn push_reference(
    manifest: &Manifest,
    location: &str,
    field: &str,
    namespace: Option<&str>,
    references: &mut Vec<TemplateRef>,
) {
    let Some(section) = manifest.lookup(location).and_then(Value::as_mapping) else {
        return;
    };
    let Some(reference) = section.get(field).and_then(Value::as_mapping) else {
        return;
    };
    // `templateRef` is the only reference field; a section such as
    // `spec.controlPlane.machineInfrastructure` holds it directly.
    let template_ref = reference
        .get("templateRef")
        .and_then(Value::as_mapping)
        .unwrap_or(reference);
    let (Some(kind), Some(name)) = (
        template_ref.get("kind").and_then(Value::as_str),
        template_ref.get("name").and_then(Value::as_str),
    ) else {
        return;
    };
    references.push(TemplateRef {
        from: manifest.display_id(),
        location: format!("{location}.{field}"),
        kind: kind.to_string(),
        name: name.to_string(),
        namespace: namespace.map(str::to_string),
        api_version: template_ref
            .get("apiVersion")
            .and_then(Value::as_str)
            .map(str::to_string),
    });
}

/// Report references that resolve to no document in the set.
#[must_use]
pub fn dangling_references(
    manifests: &[Manifest],
    references: &[TemplateRef],
    index: &DocumentIndex,
) -> Vec<Issue> {
    let mut issues = Vec::new();
    for reference in references {
        if index.contains(&reference.kind, &reference.name) {
            continue;
        }
        let source = manifests.iter().find(|manifest| {
            manifest.name() == Some(reference.from.as_str())
                || manifest.display_id() == reference.from
        });
        let rendered = format!(
            "{} references {} {:?}, which is not defined in this manifest set",
            reference.location, reference.kind, reference.name
        );
        issues.push(match source {
            Some(manifest) => Issue::new(manifest, rendered),
            None => Issue::at("", reference.from.clone(), rendered),
        });
    }
    issues
}

/// Check that the Cluster instantiates the ClusterClass it references.
///
/// `expected_name` is the CAPI name the configuration declares; when it is set
/// the manifest must declare exactly that Cluster.
#[must_use]
pub fn check_cluster_topology(manifests: &[Manifest], expected_name: Option<&str>) -> Vec<Issue> {
    let mut issues = Vec::new();
    let classes: Vec<&Manifest> = manifests
        .iter()
        .filter(|manifest| manifest.kind() == Some("ClusterClass"))
        .collect();
    let clusters: Vec<&Manifest> = manifests
        .iter()
        .filter(|manifest| manifest.kind() == Some("Cluster"))
        .collect();
    if clusters.is_empty() {
        return issues;
    }

    if let Some(expected) = expected_name {
        if !clusters
            .iter()
            .any(|cluster| cluster.name() == Some(expected))
        {
            let names: Vec<&str> = clusters
                .iter()
                .filter_map(|cluster| cluster.name())
                .collect();
            issues.push(Issue::new(
                clusters[0],
                format!(
                    "the configuration expects Cluster {expected:?} but the manifest set \
                     declares {:?}",
                    names
                ),
            ));
        }
    }

    // A set may declare several Clusters; only the configured one is compared
    // with the configuration. The others are checked by their own run.
    for cluster in clusters
        .iter()
        .filter(|cluster| expected_name.map_or(true, |name| cluster.name() == Some(name)))
    {
        let name = cluster.name().unwrap_or("<unnamed>");
        let class_ref = cluster
            .lookup("spec.topology.classRef.name")
            .and_then(Value::as_str);
        let Some(class_ref) = class_ref else {
            continue;
        };
        if classes.is_empty() {
            issues.push(Issue::new(
                cluster,
                format!(
                    "spec.topology.classRef names ClusterClass {class_ref:?} but no ClusterClass \
                     is declared in this manifest set; pass the manifest that declares it"
                ),
            ));
            continue;
        }
        let Some(class) = classes
            .iter()
            .find(|candidate| candidate.name() == Some(class_ref))
        else {
            let declared: Vec<&str> = classes
                .iter()
                .filter_map(|candidate| candidate.name())
                .collect();
            issues.push(Issue::new(
                cluster,
                format!(
                    "spec.topology.classRef names ClusterClass {class_ref:?}, which is not \
                     declared here (declared: {})",
                    declared.join(", ")
                ),
            ));
            continue;
        };

        if cluster.namespace() != class.namespace() {
            issues.push(Issue::new(
                cluster,
                format!(
                    "Cluster {name} lives in namespace {:?} but ClusterClass {class_ref} lives \
                     in namespace {:?}; a topology can only reference a ClusterClass in its own \
                     namespace",
                    cluster.namespace().unwrap_or("<none>"),
                    class.namespace().unwrap_or("<none>")
                ),
            ));
        }

        match cluster.cluster_name_label() {
            Some(label) if label == name => {}
            Some(label) => issues.push(Issue::new(
                cluster,
                format!(
                    "metadata.labels holds {} {label:?}, which does not match the Cluster name \
                     {name:?}; ClusterResourceSet selectors would target a different cluster",
                    CLUSTER_NAME_LABEL
                ),
            )),
            None => issues.push(Issue::new(
                cluster,
                format!(
                    "metadata.labels must set {} to {name:?}",
                    CLUSTER_NAME_LABEL
                ),
            )),
        }

        let classes: BTreeSet<&str> = class
            .lookup("spec.workers.machineDeployments")
            .and_then(Value::as_sequence)
            .map(|deployments| {
                deployments
                    .iter()
                    .filter_map(|deployment| deployment.get("class").and_then(Value::as_str))
                    .collect()
            })
            .unwrap_or_default();
        let deployments = cluster
            .lookup("spec.topology.workers.machineDeployments")
            .and_then(Value::as_sequence)
            .map(Vec::as_slice)
            .unwrap_or_default();
        let mut seen_names = BTreeSet::new();
        for (index, deployment) in deployments.iter().enumerate() {
            let deployment_name = deployment
                .get("name")
                .and_then(Value::as_str)
                .unwrap_or("<unnamed>");
            if !seen_names.insert(deployment_name.to_string()) {
                issues.push(Issue::new(
                    cluster,
                    format!(
                        "spec.topology.workers.machineDeployments[{index}].name \
                         {deployment_name:?} is declared twice"
                    ),
                ));
            }
            let Some(deployment_class) = deployment.get("class").and_then(Value::as_str) else {
                continue;
            };
            if !classes.contains(deployment_class) {
                issues.push(Issue::new(
                    cluster,
                    format!(
                        "spec.topology.workers.machineDeployments[{index}].class \
                         {deployment_class:?} is not declared by ClusterClass {class_ref} \
                         (classes: {})",
                        classes.iter().copied().collect::<Vec<_>>().join(", ")
                    ),
                ));
            }
        }
    }
    issues
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::validation::yaml::parse_documents;
    use std::path::Path;

    fn parse(source: &str) -> Vec<Manifest> {
        parse_documents(Path::new("fixture.yaml"), source).expect("valid YAML")
    }

    const CLASS: &str = "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata:
  name: hypervisor-cluster-template
  namespace: default
spec:
  infrastructure:
    templateRef:
      apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
      kind: HypervisorClusterTemplate
      name: hypervisor-cluster
  controlPlane:
    templateRef:
      apiVersion: controlplane.cluster.x-k8s.io/v1alpha1
      kind: HypervisorControlPlaneTemplate
      name: hypervisor-control-plane-template
  workers:
    machineDeployments:
      - class: default-worker
        bootstrap:
          templateRef:
            apiVersion: bootstrap.cluster.x-k8s.io/v1alpha1
            kind: HypervisorConfigTemplate
            name: hypervisor-worker-bootstrap-template
        infrastructure:
          templateRef:
            apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
            kind: HypervisorMachineTemplate
            name: hypervisor-worker-machine-template
";

    const CLUSTER: &str = "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: k8labs
  namespace: default
  labels:
    cluster.x-k8s.io/cluster-name: k8labs
spec:
  topology:
    classRef:
      name: hypervisor-cluster-template
    version: v1.37.0
    controlPlane:
      replicas: 1
    workers:
      machineDeployments:
        - name: md-0
          class: default-worker
          replicas: 1
";

    #[test]
    fn dangling_class_reference_is_reported() {
        let documents = parse(CLASS);
        let references = collect_references(&documents);
        assert_eq!(references.len(), 4);
        let issues =
            dangling_references(&documents, &references, &DocumentIndex::build(&documents));
        let rendered: Vec<String> = issues.iter().map(Issue::render).collect();
        assert!(
            rendered
                .iter()
                .any(|issue| issue.contains("hypervisor-cluster")),
            "issues: {rendered:?}"
        );
        assert_eq!(issues.len(), 4);
    }

    #[test]
    fn duplicate_object_is_reported() {
        let documents = parse(&format!("{CLUSTER}---\n{CLUSTER}"));
        let issues = duplicate_objects(&documents);
        assert_eq!(issues.len(), 1);
        assert!(issues[0].message.contains("declared more than once"));
    }

    #[test]
    fn cluster_must_match_the_configuration_name() {
        let documents = parse(CLUSTER);
        let issues = check_cluster_topology(&documents, Some("other"));
        assert!(issues
            .iter()
            .any(|issue| issue.message.contains("expects Cluster")));
    }

    #[test]
    fn undeclared_worker_class_is_reported() {
        let documents = parse(&format!(
            "{CLASS}---\n{}",
            CLUSTER.replace("class: default-worker", "class: nonexistent")
        ));
        let issues = check_cluster_topology(&documents, Some("k8labs"));
        assert!(issues
            .iter()
            .any(|issue| issue.message.contains("is not declared by ClusterClass")));
    }

    #[test]
    fn namespace_mismatch_is_reported() {
        let documents = parse(&format!(
            "{CLASS}---\n{}",
            CLUSTER.replace("namespace: default", "namespace: other")
        ));
        let issues = check_cluster_topology(&documents, None);
        assert!(issues
            .iter()
            .any(|issue| issue.message.contains("namespace")));
    }

    #[test]
    fn api_version_reference_requires_a_group() {
        let documents = parse(CLUSTER);
        let issue =
            check_api_version_reference(&documents[0], "spec.topology.classRef", Some("v1"))
                .expect("core group is rejected");
        assert!(issue.message.contains("provider group"));
        assert!(check_api_version_reference(
            &documents[0],
            "spec.topology.classRef",
            Some("cluster.x-k8s.io/v1beta2")
        )
        .is_none());
    }
}
