//! Structural schema checks for the Kubernetes kinds the lab ships.
//!
//! There is no apiserver to ask, so the shapes are encoded here from the
//! Cluster API v1beta2 and cluster-api-hypervisor v1alpha1 APIs. A known kind
//! is checked field by field; an unknown kind only has to carry
//! `apiVersion`, `kind`, and `metadata.name`, which is the contract every
//! object applied to an apiserver satisfies.

use serde_yaml::Value;

use crate::validation::yaml::{lookup, Manifest};
use crate::validation::Issue;

/// Every kind this build knows structurally.
pub const KNOWN_KINDS: &[&str] = &[
    "ClusterClass",
    "Cluster",
    "ClusterResourceSet",
    "HypervisorClusterTemplate",
    "HypervisorControlPlaneTemplate",
    "HypervisorMachineTemplate",
    "HypervisorConfigTemplate",
];

/// Check one manifest against the shape of its kind.
///
/// An unknown kind succeeds when it carries the three identity fields, which
/// [`Manifest::identity`] already enforces, so the generic case adds nothing.
#[must_use]
pub fn check(manifest: &Manifest) -> Vec<Issue> {
    let Some(kind) = manifest.kind() else {
        return vec![Issue::new(manifest, "kind is missing or empty")];
    };
    let mut issues = Vec::new();
    match kind {
        "ClusterClass" => check_cluster_class(manifest, &mut issues),
        "Cluster" => check_cluster(manifest, &mut issues),
        "ClusterResourceSet" => check_cluster_resource_set(manifest, &mut issues),
        "HypervisorClusterTemplate" => check_cluster_template(manifest, &mut issues),
        "HypervisorControlPlaneTemplate" => {
            check_control_plane_template(manifest, &mut issues);
        }
        "HypervisorMachineTemplate" => check_machine_template(manifest, &mut issues),
        "HypervisorConfigTemplate" => check_config_template(manifest, &mut issues),
        _ => {}
    }
    issues
}

fn check_cluster_class(manifest: &Manifest, issues: &mut Vec<Issue>) {
    let Some(spec) = require_spec(manifest, issues) else {
        return;
    };
    require_template_ref(
        manifest,
        spec.get("infrastructure"),
        "spec.infrastructure",
        issues,
    );
    if let Some(control_plane) = spec.get("controlPlane") {
        require_template_ref(manifest, Some(control_plane), "spec.controlPlane", issues);
        if let Some(machine) = control_plane.get("machineInfrastructure") {
            require_template_ref(
                manifest,
                Some(machine),
                "spec.controlPlane.machineInfrastructure",
                issues,
            );
        }
    } else {
        issues.push(Issue::new(manifest, "spec.controlPlane is missing"));
    }
    let Some(workers) = spec.get("workers") else {
        issues.push(Issue::new(manifest, "spec.workers is missing"));
        return;
    };
    let Some(workers) = workers.as_mapping() else {
        issues.push(Issue::new(manifest, "spec.workers must be a mapping"));
        return;
    };
    let Some(deployments) = workers.get("machineDeployments") else {
        issues.push(Issue::new(
            manifest,
            "spec.workers.machineDeployments is missing",
        ));
        return;
    };
    let Some(deployments) = deployments.as_sequence() else {
        issues.push(Issue::new(
            manifest,
            "spec.workers.machineDeployments must be a list",
        ));
        return;
    };
    if deployments.is_empty() {
        issues.push(Issue::new(
            manifest,
            "spec.workers.machineDeployments must name at least one class",
        ));
    }
    for (index, deployment) in deployments.iter().enumerate() {
        let location = format!("spec.workers.machineDeployments[{index}]");
        if !is_non_empty_string(deployment.get("class")) {
            issues.push(Issue::new(
                manifest,
                format!("{location}.class is missing or empty"),
            ));
        }
        for (field, label) in [
            ("bootstrap", "bootstrap"),
            ("infrastructure", "infrastructure"),
        ] {
            if let Some(machine) = deployment.get(field) {
                require_template_ref(
                    manifest,
                    Some(machine),
                    &format!("{location}.{label}"),
                    issues,
                );
            } else {
                issues.push(Issue::new(
                    manifest,
                    format!("{location}.{label} is missing"),
                ));
            }
        }
    }
}

fn check_cluster(manifest: &Manifest, issues: &mut Vec<Issue>) {
    let Some(spec) = require_spec(manifest, issues) else {
        return;
    };
    let Some(topology) = spec.get("topology") else {
        issues.push(Issue::new(manifest, "spec.topology is missing"));
        return;
    };
    let Some(topology) = topology.as_mapping() else {
        issues.push(Issue::new(manifest, "spec.topology must be a mapping"));
        return;
    };
    match topology.get("classRef") {
        Some(class_ref) => {
            if !is_non_empty_string(class_ref.get("name")) {
                issues.push(Issue::new(
                    manifest,
                    "spec.topology.classRef.name is missing or empty",
                ));
            }
        }
        None => issues.push(Issue::new(
            manifest,
            "spec.topology.classRef.name is missing",
        )),
    }
    for (field, location) in [
        ("version", "spec.topology.version"),
        ("controlPlane", "spec.topology.controlPlane"),
        ("workers", "spec.topology.workers"),
    ] {
        if topology.get(field).is_none() {
            issues.push(Issue::new(manifest, format!("{location} is missing")));
        }
    }
    if let Some(control_plane) = topology.get("controlPlane") {
        match lookup(control_plane, "replicas") {
            Some(replicas) => {
                if replicas.as_u64().is_none() {
                    issues.push(Issue::new(
                        manifest,
                        "spec.topology.controlPlane.replicas must be an integer",
                    ));
                }
            }
            None => issues.push(Issue::new(
                manifest,
                "spec.topology.controlPlane.replicas is missing",
            )),
        }
    }
    if let Some(workers) = topology.get("workers") {
        let Some(deployments) = lookup(workers, "machineDeployments") else {
            issues.push(Issue::new(
                manifest,
                "spec.topology.workers.machineDeployments is missing",
            ));
            return;
        };
        let Some(deployments) = deployments.as_sequence() else {
            issues.push(Issue::new(
                manifest,
                "spec.topology.workers.machineDeployments must be a list",
            ));
            return;
        };
        for (index, deployment) in deployments.iter().enumerate() {
            let location = format!("spec.topology.workers.machineDeployments[{index}]");
            for field in ["name", "class"] {
                if !is_non_empty_string(deployment.get(field)) {
                    issues.push(Issue::new(
                        manifest,
                        format!("{location}.{field} is missing or empty"),
                    ));
                }
            }
            if deployment.get("replicas").and_then(Value::as_u64).is_none() {
                issues.push(Issue::new(
                    manifest,
                    format!("{location}.replicas must be an integer"),
                ));
            }
        }
    }
    if manifest.cluster_name_label().is_none() {
        issues.push(Issue::new(
            manifest,
            "metadata.labels must set cluster.x-k8s.io/cluster-name so \
             ClusterResourceSets can select this cluster",
        ));
    }
}

fn check_cluster_resource_set(manifest: &Manifest, issues: &mut Vec<Issue>) {
    let Some(spec) = require_spec(manifest, issues) else {
        return;
    };
    match spec.get("clusterSelector") {
        None => issues.push(Issue::new(manifest, "spec.clusterSelector is missing")),
        Some(selector) => match selector.as_mapping() {
            None => issues.push(Issue::new(
                manifest,
                "spec.clusterSelector must be a mapping",
            )),
            Some(selector) => match selector.get("matchLabels") {
                Some(labels) if labels.as_mapping().is_some_and(|labels| !labels.is_empty()) => {}
                _ => issues.push(Issue::new(
                    manifest,
                    "spec.clusterSelector.matchLabels must name at least one label",
                )),
            },
        },
    }
    let resources = match spec.get("resources") {
        None => {
            issues.push(Issue::new(manifest, "spec.resources is missing"));
            return;
        }
        Some(resources) => match resources.as_sequence() {
            None => {
                issues.push(Issue::new(manifest, "spec.resources must be a list"));
                return;
            }
            Some(resources) => resources,
        },
    };
    if resources.is_empty() {
        issues.push(Issue::new(
            manifest,
            "spec.resources must name at least one resource Secret",
        ));
    }
    for (index, resource) in resources.iter().enumerate() {
        for field in ["kind", "name"] {
            if !is_non_empty_string(resource.get(field)) {
                issues.push(Issue::new(
                    manifest,
                    format!("spec.resources[{index}].{field} is missing or empty"),
                ));
            }
        }
    }
}

fn check_cluster_template(manifest: &Manifest, issues: &mut Vec<Issue>) {
    if require_spec(manifest, issues).is_none() {
        return;
    }
    let Some(image_spec) = lookup_spec(manifest, "spec.template.spec", issues) else {
        return;
    };
    let Some(images) = image_spec.get("images") else {
        issues.push(Issue::new(manifest, "spec.template.spec.images is missing"));
        return;
    };
    let Some(images) = images.as_sequence() else {
        issues.push(Issue::new(
            manifest,
            "spec.template.spec.images must be a list",
        ));
        return;
    };
    if images.is_empty() {
        issues.push(Issue::new(
            manifest,
            "spec.template.spec.images must name at least one image",
        ));
    }
    for (index, image) in images.iter().enumerate() {
        for field in ["version", "path"] {
            if !is_non_empty_string(image.get(field)) {
                issues.push(Issue::new(
                    manifest,
                    format!("spec.template.spec.images[{index}].{field} is missing or empty"),
                ));
            }
        }
    }
    if let Some(network) = image_spec.get("network") {
        for field in ["cidr", "gateway", "dnsIP", "bridgeName", "natTable"] {
            if !is_non_empty_string(network.get(field)) {
                issues.push(Issue::new(
                    manifest,
                    format!("spec.template.spec.network.{field} is missing or empty"),
                ));
            }
        }
    } else {
        issues.push(Issue::new(
            manifest,
            "spec.template.spec.network is missing",
        ));
    }
}

fn check_control_plane_template(manifest: &Manifest, issues: &mut Vec<Issue>) {
    if require_spec(manifest, issues).is_none() {
        return;
    }
    let Some(control_plane) = lookup_spec(manifest, "spec.template.spec", issues) else {
        return;
    };
    let Some(machine) = control_plane.get("machineTemplate") else {
        issues.push(Issue::new(
            manifest,
            "spec.template.spec.machineTemplate is missing",
        ));
        return;
    };
    let Some(reference) = lookup(machine, "spec.infrastructureRef") else {
        issues.push(Issue::new(
            manifest,
            "spec.template.spec.machineTemplate.spec.infrastructureRef is missing",
        ));
        return;
    };
    for field in ["kind", "name"] {
        if !is_non_empty_string(reference.get(field)) {
            issues.push(Issue::new(
                manifest,
                format!(
                    "spec.template.spec.machineTemplate.spec.infrastructureRef.{field} \
                     is missing or empty"
                ),
            ));
        }
    }
}

fn check_machine_template(manifest: &Manifest, issues: &mut Vec<Issue>) {
    if require_spec(manifest, issues).is_none() {
        return;
    }
    let Some(machine) = lookup_spec(manifest, "spec.template.spec", issues) else {
        return;
    };
    for field in ["cpu", "ram", "disk"] {
        match machine.get(field) {
            Some(value) if value.as_u64().is_some_and(|value| value > 0) => {}
            _ => issues.push(Issue::new(
                manifest,
                format!("spec.template.spec.{field} must be a positive integer"),
            )),
        }
    }
}

fn check_config_template(manifest: &Manifest, issues: &mut Vec<Issue>) {
    if require_spec(manifest, issues).is_none() {
        return;
    }
    let Some(config) = lookup_spec(manifest, "spec.template.spec", issues) else {
        return;
    };
    for field in ["clusterName", "role"] {
        if !is_non_empty_string(config.get(field)) {
            issues.push(Issue::new(
                manifest,
                format!("spec.template.spec.{field} is missing or empty"),
            ));
        }
    }
}

/// Return `spec`, recording it when absent or of the wrong shape.
fn require_spec<'a>(
    manifest: &'a Manifest,
    issues: &mut Vec<Issue>,
) -> Option<&'a serde_yaml::Mapping> {
    match manifest.get("spec") {
        None => {
            issues.push(Issue::new(manifest, "spec is missing"));
            None
        }
        Some(value) => match value.as_mapping() {
            None => {
                issues.push(Issue::new(manifest, "spec must be a mapping"));
                None
            }
            Some(mapping) => Some(mapping),
        },
    }
}

/// Resolve a dotted `path` inside a document and require that it is a mapping.
///
/// The path is resolved from the document root, so callers pass the full
/// location they want to name in the problem text.
fn lookup_spec<'a>(
    manifest: &'a Manifest,
    path: &str,
    issues: &mut Vec<Issue>,
) -> Option<&'a serde_yaml::Mapping> {
    let Some(target) = manifest.lookup(path) else {
        issues.push(Issue::new(manifest, format!("{path} is missing")));
        return None;
    };
    match target.as_mapping() {
        Some(mapping) => Some(mapping),
        None => {
            issues.push(Issue::new(manifest, format!("{path} must be a mapping")));
            None
        }
    }
}

/// Require `<location>.templateRef` with `kind` and `name`.
fn require_template_ref(
    manifest: &Manifest,
    section: Option<&Value>,
    location: &str,
    issues: &mut Vec<Issue>,
) {
    let Some(section) = section else {
        issues.push(Issue::new(manifest, format!("{location} is missing")));
        return;
    };
    match lookup(section, "templateRef") {
        None => issues.push(Issue::new(
            manifest,
            format!("{location}.templateRef is missing"),
        )),
        Some(reference) => {
            let mut fields = ["kind", "name"];
            if let Some(Value::String(api_version)) = reference.get("apiVersion") {
                if api_version.trim().is_empty() {
                    issues.push(Issue::new(
                        manifest,
                        format!("{location}.templateRef.apiVersion is empty"),
                    ));
                }
            }
            for field in fields.iter_mut() {
                if !is_non_empty_string(reference.get(*field)) {
                    issues.push(Issue::new(
                        manifest,
                        format!("{location}.templateRef.{field} is missing or empty"),
                    ));
                }
            }
        }
    }
}

fn is_non_empty_string(value: Option<&Value>) -> bool {
    value
        .and_then(Value::as_str)
        .is_some_and(|value| !value.trim().is_empty())
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::validation::yaml::parse_documents;
    use std::path::Path;

    fn check_source(source: &str) -> Vec<String> {
        parse_documents(Path::new("fixture.yaml"), source)
            .expect("valid YAML")
            .iter()
            .flat_map(check)
            .map(|issue| issue.message)
            .collect()
    }

    #[test]
    fn cluster_with_topology_is_accepted() {
        let issues = check_source(
            "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: k8labs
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
",
        );
        assert!(issues.is_empty(), "unexpected issues: {issues:?}");
    }

    #[test]
    fn cluster_without_spec_is_rejected() {
        let issues = check_source(
            "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: test
",
        );
        assert!(issues.iter().any(|issue| issue == "spec is missing"));
    }

    #[test]
    fn cluster_without_topology_version_is_rejected() {
        let issues = check_source(
            "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: k8labs
  labels:
    cluster.x-k8s.io/cluster-name: k8labs
spec:
  topology:
    classRef:
      name: hypervisor-cluster-template
    controlPlane:
      replicas: 1
    workers:
      machineDeployments: []
",
        );
        assert!(issues
            .iter()
            .any(|issue| issue.contains("spec.topology.version is missing")));
    }

    #[test]
    fn cluster_without_cluster_name_label_is_rejected() {
        let issues = check_source(
            "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: k8labs
spec:
  topology:
    classRef:
      name: c
    version: v1.37.0
    controlPlane:
      replicas: 1
    workers:
      machineDeployments: []
",
        );
        assert!(issues
            .iter()
            .any(|issue| issue.contains("cluster.x-k8s.io/cluster-name")));
    }

    #[test]
    fn unknown_kind_only_needs_identity() {
        let issues = check_source(
            "\
apiVersion: batch/v1
kind: Job
metadata:
  name: smoke
spec:
  anything: goes
",
        );
        assert!(issues.is_empty(), "unexpected issues: {issues:?}");
    }

    #[test]
    fn machine_template_requires_positive_sizes() {
        let issues = check_source(
            "\
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: HypervisorMachineTemplate
metadata:
  name: hypervisor-worker-machine-template
spec:
  template:
    spec:
      cpu: 0
      ram: 4096
",
        );
        assert!(issues
            .iter()
            .any(|issue| issue.contains("cpu must be a positive integer")));
        assert!(issues
            .iter()
            .any(|issue| issue.contains("disk must be a positive integer")));
    }

    #[test]
    fn cluster_resource_set_requires_selector_and_resources() {
        let issues = check_source(
            "\
apiVersion: addons.cluster.x-k8s.io/v1beta2
kind: ClusterResourceSet
metadata:
  name: rbac-crs
spec:
  resources: []
",
        );
        assert!(issues
            .iter()
            .any(|issue| issue.contains("spec.clusterSelector is missing")));
        // `resources` is present but empty here: both facts are reported.
        assert_eq!(issues.len(), 2, "{issues:?}");
        assert!(issues
            .iter()
            .any(|issue| issue.contains("spec.resources must name at least one")));
    }

    #[test]
    fn cluster_template_requires_images_and_network() {
        let issues = check_source(
            "\
apiVersion: infrastructure.cluster.x-k8s.io/v1alpha1
kind: HypervisorClusterTemplate
metadata:
  name: hypervisor-cluster
spec:
  template:
    spec:
      images: []
",
        );
        assert!(issues
            .iter()
            .any(|issue| issue.contains("must name at least one image")));
        assert!(issues
            .iter()
            .any(|issue| issue.contains("spec.template.spec.network is missing")));
    }

    #[test]
    fn cluster_class_requires_template_refs() {
        let issues = check_source(
            "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata:
  name: hypervisor-cluster-template
spec:
  infrastructure: {}
  controlPlane: {}
  workers:
    machineDeployments:
      - class: default-worker
",
        );
        assert!(issues
            .iter()
            .any(|issue| issue.contains("spec.infrastructure.templateRef is missing")));
        assert!(
            issues
                .iter()
                .any(|issue| issue
                    .contains("spec.workers.machineDeployments[0].bootstrap is missing"))
        );
    }
}
