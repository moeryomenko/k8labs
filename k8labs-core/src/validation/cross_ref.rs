//! Cross-reference checks between the manifests, `k8labs.yaml`, and the lock.
//!
//! Every value the manifest restates is compared against its single source of
//! truth instead of being trusted:
//!
//! | manifest value                      | source of truth                           |
//! |-------------------------------------|-------------------------------------------|
//! | `topology.version`                   | `versions.lock.yaml` `kubernetes.version` |
//! | `topology.controlPlane.replicas`     | `clusters.*.control_plane` count          |
//! | `machineDeployments[].replicas`      | `clusters.*.workers[].replicas`           |
//! | MachineTemplate `cpu`/`ram`/`disk`   | `clusters.*.{control_plane,workers}`      |
//! | `network.cidr`/`gateway`/`dnsIP`     | `clusters.*.network`                      |
//! | image `path`/`version`               | `global.base_image`, `topology.version`   |
//!
//! Manifest-only relations (gateway and DNS inside the CIDR, the DNS server on
//! the gateway address, replica sums inside the configured total) are checked
//! locally so a manifest set is rejected even without a configuration.

use std::collections::{BTreeMap, BTreeSet};
use std::net::Ipv4Addr;
use std::path::{Path, PathBuf};

use serde_yaml::Value;

use crate::config::{ClusterConfig, Config, MachineConfig};
use crate::lock::LockFile;
use crate::validation::yaml::{parse_documents, Manifest};
use crate::validation::{Issue, NamespacedKind};

/// A CIDR parsed into its network mask and prefix length.
#[derive(Debug, Clone, Copy)]
pub struct Network {
    /// Network address, already masked.
    pub network: Ipv4Addr,
    /// Prefix length in bits.
    pub prefix_len: u8,
}

impl Network {
    /// Parse `a.b.c.d/len`.
    ///
    /// A host address that is not on its own network boundary (for example
    /// `192.168.124.5/24`) is rejected: the kernel would still route it, but
    /// the operator almost certainly meant the network address.
    #[must_use]
    pub fn parse(cidr: &str) -> Option<Self> {
        let (address, prefix) = cidr.split_once('/')?;
        let address: Ipv4Addr = address.trim().parse().ok()?;
        let prefix_len: u8 = prefix.trim().parse().ok()?;
        if prefix_len > 32 {
            return None;
        }
        let masked = Ipv4Addr::from(u32::from(address) & mask(prefix_len));
        if masked != address {
            return None;
        }
        Some(Self {
            network: masked,
            prefix_len,
        })
    }

    /// Whether `address` belongs to this network.
    #[must_use]
    pub fn contains(&self, address: Ipv4Addr) -> bool {
        u32::from(self.network) & mask(self.prefix_len)
            == u32::from(address) & mask(self.prefix_len)
    }

    /// Whether the two networks share an address.
    #[must_use]
    pub fn overlaps(&self, other: &Self) -> bool {
        self.contains(other.network) || other.contains(self.network)
    }
}

fn mask(prefix_len: u8) -> u32 {
    if prefix_len == 0 {
        0
    } else {
        u32::MAX << (32 - u32::from(prefix_len))
    }
}

/// The configuration facts a manifest set must agree with.
///
/// The [`Config`] and lock checks are skipped entirely when no configuration
/// accompanies the manifest set, which is what `k8labs validate manifests`
/// does.
#[derive(Debug)]
pub struct ConfigFacts<'a> {
    /// The cluster entry the manifests belong to.
    pub cluster: &'a ClusterConfig,
    /// The key that cluster is declared under in `k8labs.yaml`.
    pub key: &'a str,
    /// `kubernetes.version` from the lock.
    pub locked_kubernetes_version: &'a str,
    /// `global.base_image`.
    pub base_image: &'a Path,
}

impl<'a> ConfigFacts<'a> {
    /// Collect the facts for one configured cluster.
    #[must_use]
    pub fn new(config: &'a Config, key: &'a str, lock: &'a LockFile) -> Option<Self> {
        let cluster = config.clusters.get(key)?;
        Some(Self {
            cluster,
            key,
            locked_kubernetes_version: &lock.kubernetes.version,
            base_image: &config.global.base_image,
        })
    }
}

/// The manifests of one run, indexed by the role the checks give them.
#[derive(Debug, Clone, Default)]
pub struct Objects<'a> {
    /// The first ClusterClass document.
    pub class: Option<&'a Manifest>,
    /// The first Cluster document.
    pub cluster: Option<&'a Manifest>,
    /// The first HypervisorClusterTemplate document.
    pub cluster_template: Option<&'a Manifest>,
    /// HypervisorMachineTemplate documents by name.
    pub machine_templates: BTreeMap<String, &'a Manifest>,
}

impl<'a> Objects<'a> {
    /// Index the manifests of one run by role.
    #[must_use]
    pub fn build(manifests: &'a [Manifest]) -> Self {
        let mut objects = Self::default();
        for manifest in manifests {
            match manifest.kind() {
                Some("ClusterClass") if objects.class.is_none() => objects.class = Some(manifest),
                Some("Cluster") if objects.cluster.is_none() => objects.cluster = Some(manifest),
                Some("HypervisorClusterTemplate") if objects.cluster_template.is_none() => {
                    objects.cluster_template = Some(manifest);
                }
                Some("HypervisorMachineTemplate") => {
                    if let Some(name) = manifest.name() {
                        objects.machine_templates.insert(name.to_string(), manifest);
                    }
                }
                _ => {}
            }
        }
        objects
    }

    /// Every `ClusterResourceSet` in the set.
    #[must_use]
    pub fn resource_sets(manifests: &'a [Manifest]) -> Vec<&'a Manifest> {
        manifests
            .iter()
            .filter(|manifest| manifest.kind() == Some("ClusterResourceSet"))
            .collect()
    }
}

/// Compare the Cluster object with the configuration and the lock.
#[must_use]
pub fn check_cluster(facts: &ConfigFacts<'_>, objects: &Objects<'_>) -> Vec<Issue> {
    let Some(cluster) = objects.cluster else {
        return Vec::new();
    };
    let mut issues = Vec::new();

    if let Some(namespace) = cluster.namespace() {
        if namespace != facts.cluster.namespace {
            issues.push(Issue::new(
                cluster,
                format!(
                    "metadata.namespace {namespace:?} does not match clusters.{}.namespace {:?}",
                    facts.key, facts.cluster.namespace
                ),
            ));
        }
    }

    let expected_name = facts.cluster.capi_name(facts.key);
    match cluster.name() {
        Some(name) if name != expected_name => issues.push(Issue::new(
            cluster,
            format!(
                "Cluster name {name:?} does not match clusters.{} (capi_name) {expected_name:?}",
                facts.key
            ),
        )),
        _ => {}
    }

    let topology_version = cluster
        .lookup("spec.topology.version")
        .and_then(Value::as_str);
    if let Some(version) = topology_version {
        if version != facts.locked_kubernetes_version {
            issues.push(Issue::new(
                cluster,
                format!(
                    "spec.topology.version is {version:?} but versions.lock.yaml pins \
                     kubernetes.version {}",
                    facts.locked_kubernetes_version
                ),
            ));
        }
        if version != facts.cluster.kubernetes_version {
            issues.push(Issue::new(
                cluster,
                format!(
                    "spec.topology.version is {version:?} but clusters.{}.kubernetes_version \
                     is {:?}",
                    facts.key, facts.cluster.kubernetes_version
                ),
            ));
        }
    }

    let control_plane_count = facts.cluster.control_plane_count();
    if let Some(replicas) = cluster
        .lookup("spec.topology.controlPlane.replicas")
        .and_then(Value::as_u64)
    {
        if replicas != u64::from(control_plane_count) {
            issues.push(Issue::new(
                cluster,
                format!(
                    "spec.topology.controlPlane.replicas is {replicas} but \
                     clusters.{}.control_plane.count is {control_plane_count}",
                    facts.key
                ),
            ));
        }
    }

    check_replicas(cluster, facts, &mut issues);
    issues
}

fn check_replicas(cluster: &Manifest, facts: &ConfigFacts<'_>, issues: &mut Vec<Issue>) {
    let declared = machine_deployments(cluster);
    if declared.is_empty() && facts.cluster.workers.is_empty() {
        return;
    }
    for (name, replicas) in &declared {
        match facts
            .cluster
            .workers
            .iter()
            .find(|worker| &worker.name == name)
        {
            None => issues.push(Issue::new(
                cluster,
                format!(
                    "spec.topology.workers.machineDeployments declares {name:?}, which \
                     clusters.{}.workers does not define",
                    facts.key
                ),
            )),
            Some(worker) if u64::from(worker.replicas) != *replicas => issues.push(Issue::new(
                cluster,
                format!(
                    "MachineDeployment {name} declares {replicas} replica(s) but \
                     clusters.{}.workers[{name}].replicas is {}",
                    facts.key, worker.replicas
                ),
            )),
            Some(_) => {}
        }
    }
    let configured: BTreeSet<&str> = facts
        .cluster
        .workers
        .iter()
        .map(|worker| worker.name.as_str())
        .collect();
    for worker in &facts.cluster.workers {
        if !declared.contains_key(&worker.name) {
            issues.push(Issue::new(
                cluster,
                format!(
                    "clusters.{}.workers[{}] has no MachineDeployment named {:?} in \
                     spec.topology.workers.machineDeployments",
                    facts.key, worker.name, worker.name
                ),
            ));
        }
    }
    // Only compare the totals when both sides describe the same deployments;
    // otherwise the per-name messages above already name the cause.
    if declared
        .keys()
        .all(|name| configured.contains(name.as_str()))
    {
        let total: u64 = declared.values().sum();
        let expected: u64 = facts
            .cluster
            .workers
            .iter()
            .map(|worker| u64::from(worker.replicas))
            .sum();
        if total != expected {
            issues.push(Issue::new(
                cluster,
                format!(
                    "spec.topology.workers.machineDeployments sums to {total} replica(s) but \
                     clusters.{}.workers sums to {expected}",
                    facts.key
                ),
            ));
        }
    }
}

/// MachineDeployment name to replica count, as declared by the Cluster.
#[must_use]
pub fn machine_deployments(cluster: &Manifest) -> BTreeMap<String, u64> {
    let mut deployments = BTreeMap::new();
    let Some(sequence) = cluster
        .lookup("spec.topology.workers.machineDeployments")
        .and_then(Value::as_sequence)
    else {
        return deployments;
    };
    for deployment in sequence {
        let name = deployment.get("name").and_then(Value::as_str);
        let replicas = deployment.get("replicas").and_then(Value::as_u64);
        if let (Some(name), Some(replicas)) = (name, replicas) {
            deployments.insert(name.to_string(), replicas);
        }
    }
    deployments
}

/// Compare the image, network, and machine shapes held by the templates.
#[must_use]
pub fn check_templates(facts: &ConfigFacts<'_>, objects: &Objects<'_>) -> Vec<Issue> {
    let mut issues = Vec::new();
    let configured = Network::parse(&facts.cluster.network.cidr);

    if let Some(template) = objects.cluster_template {
        check_cluster_template(template, facts, configured.as_ref(), &mut issues);
    }

    let class = objects.class;
    let control_plane_machine = class
        .and_then(|class| class.lookup("spec.controlPlane.machineInfrastructure.templateRef.name"))
        .and_then(Value::as_str);
    if let Some(name) = control_plane_machine {
        if let Some(template) = objects.machine_templates.get(name) {
            check_machine_shape(
                template,
                &format!("clusters.{}.control_plane", facts.key),
                facts.cluster.control_plane,
                &mut issues,
            );
        }
    }

    let worker_template = class.and_then(|class| {
        class
            .lookup("spec.workers.machineDeployments")
            .and_then(Value::as_sequence)
            .and_then(|deployments| deployments.first())
            .and_then(|deployment| deployment.get("infrastructure"))
            .and_then(|infrastructure| infrastructure.get("templateRef"))
            .and_then(|reference| reference.get("name"))
            .and_then(Value::as_str)
    });
    if let Some(name) = worker_template {
        if let Some(template) = objects.machine_templates.get(name) {
            for worker in &facts.cluster.workers {
                check_machine_shape(
                    template,
                    &format!("clusters.{}.workers[{}]", facts.key, worker.name),
                    worker.machine,
                    &mut issues,
                );
            }
        }
    }
    issues
}

fn check_cluster_template(
    template: &Manifest,
    facts: &ConfigFacts<'_>,
    configured: Option<&Network>,
    issues: &mut Vec<Issue>,
) {
    let network = &facts.cluster.network;
    let base = facts.base_image.file_name().and_then(|name| name.to_str());
    let images = template
        .lookup("spec.template.spec.images")
        .and_then(Value::as_sequence)
        .cloned()
        .unwrap_or_default();
    for (index, image) in images.iter().enumerate() {
        if let (Some(path), Some(base)) = (image.get("path").and_then(Value::as_str), base) {
            let image_name = Path::new(path)
                .file_name()
                .and_then(|name| name.to_str())
                .unwrap_or_default();
            if image_name != base {
                issues.push(Issue::new(
                    template,
                    format!(
                        "spec.template.spec.images[{index}].path is {path:?}, whose base name \
                         {image_name:?} does not match global.base_image {:?}",
                        facts.base_image.display().to_string()
                    ),
                ));
            }
        }
        if let Some(version) = image.get("version").and_then(Value::as_str) {
            if version != facts.locked_kubernetes_version {
                issues.push(Issue::new(
                    template,
                    format!(
                        "spec.template.spec.images[{index}].version is {version:?} but \
                         versions.lock.yaml pins kubernetes.version {}",
                        facts.locked_kubernetes_version
                    ),
                ));
            }
        }
    }

    let Some(cidr) = template
        .lookup("spec.template.spec.network.cidr")
        .and_then(Value::as_str)
    else {
        return;
    };
    let Some(manifest_network) = Network::parse(cidr) else {
        issues.push(Issue::new(
            template,
            format!(
                "spec.template.spec.network.cidr is {cidr:?}, which is not a network address \
                 with a prefix such as 192.168.124.0/24"
            ),
        ));
        return;
    };
    if cidr != network.cidr {
        if let Some(configured) = configured {
            if manifest_network.overlaps(configured) {
                issues.push(Issue::new(
                    template,
                    format!(
                        "spec.template.spec.network.cidr {cidr} overlaps \
                         clusters.{}.network.cidr {}",
                        facts.key, network.cidr
                    ),
                ));
            }
        }
        issues.push(Issue::new(
            template,
            format!(
                "spec.template.spec.network.cidr is {cidr:?} but clusters.{}.network.cidr is \
                 {:?}",
                facts.key, network.cidr
            ),
        ));
    }

    let gateway = template
        .lookup("spec.template.spec.network.gateway")
        .and_then(Value::as_str)
        .and_then(|value| value.parse::<Ipv4Addr>().ok());
    if let Some(gateway) = gateway {
        if !manifest_network.contains(gateway) {
            issues.push(Issue::new(
                template,
                format!(
                    "spec.template.spec.network.gateway {gateway} is outside \
                     spec.template.spec.network.cidr {cidr}"
                ),
            ));
        }
        if gateway != network.gateway {
            issues.push(Issue::new(
                template,
                format!(
                    "spec.template.spec.network.gateway is {gateway} but \
                     clusters.{}.network.gateway is {}",
                    facts.key, network.gateway
                ),
            ));
        }
    }

    let dns = template
        .lookup("spec.template.spec.network.dnsIP")
        .and_then(Value::as_str)
        .and_then(|value| value.parse::<Ipv4Addr>().ok());
    if let Some(dns) = dns {
        if !manifest_network.contains(dns) {
            issues.push(Issue::new(
                template,
                format!(
                    "spec.template.spec.network.dnsIP {dns} is outside \
                     spec.template.spec.network.cidr {cidr}"
                ),
            ));
        }
        if Some(dns) != gateway {
            issues.push(Issue::new(
                template,
                format!(
                    "spec.template.spec.network.dnsIP is {dns} but \
                     spec.template.spec.network.gateway is {}",
                    gateway.map_or_else(|| "<missing>".to_string(), |value| value.to_string())
                ),
            ));
        }
        if dns != network.dns {
            issues.push(Issue::new(
                template,
                format!(
                    "spec.template.spec.network.dnsIP is {dns} but clusters.{}.network.dns is {}",
                    facts.key, network.dns
                ),
            ));
        }
    }

    for (field, expected) in [
        ("bridgeName", network.bridge_name.as_str()),
        ("natTable", network.nat_table.as_str()),
    ] {
        let location = format!("spec.template.spec.network.{field}");
        if let Some(actual) = template.lookup(&location).and_then(Value::as_str) {
            if actual != expected {
                issues.push(Issue::new(
                    template,
                    format!(
                        "{location} is {actual:?} but clusters.{}.network configures \
                         {expected:?}",
                        facts.key
                    ),
                ));
            }
        }
    }
}

fn check_machine_shape(
    template: &Manifest,
    configured_at: &str,
    expected: MachineConfig,
    issues: &mut Vec<Issue>,
) {
    for (field, wanted) in [
        ("cpu", u64::from(expected.cpu)),
        ("ram", expected.ram),
        ("disk", expected.disk),
    ] {
        let location = format!("spec.template.spec.{field}");
        let actual = template.lookup(&location).and_then(Value::as_u64);
        if actual != Some(wanted) {
            let rendered = actual.map_or_else(|| "missing".to_string(), |value| value.to_string());
            issues.push(Issue::new(
                template,
                format!("{location} is {rendered} but {configured_at} configures {field} {wanted}"),
            ));
        }
    }
}

/// Check that every ClusterResourceSet selects a cluster in this set and that
/// every referenced Secret is declared in the set or found in `addon_dir`.
///
/// Selector matching always runs. The directory scan only runs when
/// `addon_dir` is given, which the deep mode always does.
#[must_use]
pub fn check_addons(
    manifests: &[Manifest],
    clusters: &[NamespacedKind],
    addon_dir: Option<&Path>,
) -> Vec<Issue> {
    let mut issues = Vec::new();
    let sets = Objects::resource_sets(manifests);
    if sets.is_empty() {
        return issues;
    }
    if clusters.is_empty() {
        // A topology-only manifest carries ClusterResourceSets without the
        // Cluster they select; the configured manifest supplies it.
        if addon_dir.is_some() {
            issues.push(Issue::new(
                sets[0],
                "a ClusterResourceSet is declared but no Cluster is in this manifest set to \
                 satisfy its clusterSelector; pass the manifest that declares the Cluster",
            ));
        }
        return issues;
    }
    let declared = secret_names(manifests);
    let on_disk = addon_dir.map(secret_names_on_disk).unwrap_or_default();

    for set in sets {
        let labels = set
            .lookup("spec.clusterSelector.matchLabels")
            .and_then(Value::as_mapping)
            .cloned()
            .unwrap_or_default();
        if !clusters
            .iter()
            .any(|cluster| match_labels(&labels, cluster))
        {
            let selectors: Vec<String> = labels
                .iter()
                .map(|(key, value)| {
                    format!(
                        "{}={}",
                        key.as_str().unwrap_or_default(),
                        value.as_str().unwrap_or_default()
                    )
                })
                .collect();
            let available: Vec<String> = clusters
                .iter()
                .map(|cluster| {
                    format!(
                        "{}({})",
                        cluster.name,
                        cluster
                            .cluster_name_label
                            .as_deref()
                            .unwrap_or("no cluster-name label")
                    )
                })
                .collect();
            issues.push(Issue::new(
                set,
                format!(
                    "spec.clusterSelector selects [{}] but no Cluster in this manifest set \
                     carries those labels (clusters: {})",
                    selectors.join(", "),
                    available.join(", ")
                ),
            ));
        }

        for resource in set
            .get("spec")
            .and_then(|spec| spec.get("resources"))
            .and_then(Value::as_sequence)
            .cloned()
            .unwrap_or_default()
        {
            if resource.get("kind").and_then(Value::as_str) != Some("Secret") {
                continue;
            }
            let Some(resource_name) = resource.get("name").and_then(Value::as_str) else {
                continue;
            };
            if declared.contains(resource_name) || on_disk.contains(resource_name) {
                continue;
            }
            // Without a directory to search, the Secret may still be produced
            // at download time — the addon Secrets are generated into the
            // cache, not committed — so only a run that searched can report
            // it missing.
            let Some(directory) = addon_dir else {
                continue;
            };
            issues.push(Issue::new(
                set,
                format!(
                    "spec.resources references Secret {resource_name}, which is neither \
                     declared in this manifest set nor defined by any Secret in {}; the \
                     Secret must exist before the ClusterResourceSet is applied",
                    directory.display()
                ),
            ));
        }
    }
    issues
}

fn match_labels(labels: &serde_yaml::Mapping, cluster: &NamespacedKind) -> bool {
    labels.iter().all(|(key, value)| {
        let (Some(key), Some(value)) = (key.as_str(), value.as_str()) else {
            return false;
        };
        cluster.labels.get(key).map(String::as_str) == Some(value)
    })
}

/// Secret names declared by the given manifests.
#[must_use]
pub fn secret_names(manifests: &[Manifest]) -> BTreeSet<String> {
    manifests
        .iter()
        .filter(|manifest| manifest.kind() == Some("Secret"))
        .filter_map(|manifest| manifest.name())
        .map(str::to_string)
        .collect()
}

/// Secret names declared by the YAML documents under `directory`, including
/// subdirectories (the addon Secrets live in `capi/addons/secrets/`).
///
/// Files that do not parse are skipped: the deep file check reports them on
/// its own so the message keeps the file name.
#[must_use]
pub fn secret_names_on_disk(directory: &Path) -> BTreeSet<String> {
    let mut names = BTreeSet::new();
    let mut paths = Vec::new();
    collect_yaml_files(directory, &mut paths);
    paths.sort();
    for path in paths {
        let Ok(source) = std::fs::read_to_string(&path) else {
            continue;
        };
        let Ok(manifests) = parse_documents(&path, &source) else {
            continue;
        };
        names.extend(secret_names(&manifests));
    }
    names
}

fn collect_yaml_files(directory: &Path, paths: &mut Vec<PathBuf>) {
    let Ok(entries) = std::fs::read_dir(directory) else {
        return;
    };
    for entry in entries.filter_map(Result::ok) {
        let path = entry.path();
        if path.is_dir() {
            collect_yaml_files(&path, paths);
        } else if path.is_file()
            && path
                .extension()
                .is_some_and(|extension| extension == "yaml" || extension == "yml")
        {
            paths.push(path);
        }
    }
}

/// Check that the image path of every cluster template names a real file.
///
/// `resolve` maps a manifest path to a host path; the deep mode passes a
/// resolver that searches the cache.
#[must_use]
pub fn check_image_files(
    manifests: &[Manifest],
    resolve: &dyn Fn(&str) -> Option<PathBuf>,
) -> Vec<Issue> {
    let mut issues = Vec::new();
    for manifest in manifests {
        if manifest.kind() != Some("HypervisorClusterTemplate") {
            continue;
        }
        for (index, image) in manifest
            .lookup("spec.template.spec.images")
            .and_then(Value::as_sequence)
            .cloned()
            .unwrap_or_default()
            .iter()
            .enumerate()
        {
            let Some(path) = image.get("path").and_then(Value::as_str) else {
                continue;
            };
            let found = resolve(path).filter(|resolved| resolved.is_file());
            if found.is_none() {
                issues.push(Issue::new(
                    manifest,
                    format!(
                        "spec.template.spec.images[{index}].path {path:?} does not exist on \
                         this host; run `k8labs image build` or point global.base_image at an \
                         existing image"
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

    #[test]
    fn cidr_parser_rejects_host_addresses() {
        assert!(Network::parse("192.168.124.0/24").is_some());
        assert!(Network::parse("192.168.124.5/24").is_none());
        assert!(Network::parse("192.168.124.0").is_none());
        assert!(Network::parse("192.168.124.0/33").is_none());
        assert!(Network::parse("not-a-cidr/24").is_none());
    }

    #[test]
    fn overlap_detection_is_symmetric() {
        let wide = Network::parse("192.168.0.0/16").expect("valid");
        let narrow = Network::parse("192.168.124.0/24").expect("valid");
        let other = Network::parse("10.0.0.0/24").expect("valid");
        assert!(wide.overlaps(&narrow));
        assert!(narrow.overlaps(&wide));
        assert!(!narrow.overlaps(&other));
    }

    #[test]
    fn contains_checks_membership() {
        let network = Network::parse("192.168.124.0/24").expect("valid");
        assert!(network.contains(Ipv4Addr::new(192, 168, 124, 1)));
        assert!(network.contains(Ipv4Addr::new(192, 168, 124, 254)));
        assert!(!network.contains(Ipv4Addr::new(192, 168, 125, 1)));
    }

    #[test]
    fn prefix_zero_masks_everything() {
        let network = Network::parse("0.0.0.0/0").expect("valid");
        assert!(network.contains(Ipv4Addr::new(203, 0, 113, 7)));
    }
}
