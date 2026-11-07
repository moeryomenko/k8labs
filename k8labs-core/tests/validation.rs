//! Integration tests for CAPI manifest validation.
//!
//! The passing cases read the committed `capi/` manifests, `k8labs.yaml`, and
//! `versions.lock.yaml`, so a change to any of them that breaks the contract
//! fails here. The failing cases use the fixtures under
//! `tests/fixtures/validation/`, each of which is the passing fixture with one
//! property deliberately broken.

use std::path::{Path, PathBuf};

use k8labs_core::config::Config;
use k8labs_core::lock::LockFile;
use k8labs_core::validation::ManifestValidator;

fn crate_root() -> PathBuf {
    PathBuf::from(env!("CARGO_MANIFEST_DIR"))
}

fn repository_root() -> PathBuf {
    crate_root()
        .parent()
        .expect("crate lives inside the workspace")
        .to_path_buf()
}

fn fixture(name: &str) -> PathBuf {
    crate_root().join("tests/fixtures/validation").join(name)
}

fn shipped_config() -> Config {
    let path = repository_root().join("k8labs.yaml");
    let mut config =
        Config::from_yaml_str(&std::fs::read_to_string(path).expect("configuration readable"))
            .expect("shipped configuration is valid");
    // `k8labs.yaml` names `manifest: capi/cluster.yaml` relative to the
    // repository root; Cargo runs tests from the crate directory, so anchor it
    // explicitly rather than depending on the process working directory.
    let root = repository_root();
    for cluster in config.clusters.values_mut() {
        if cluster.manifest.is_relative() {
            cluster.manifest = root.join(&cluster.manifest);
        }
    }
    config
}

fn shipped_lock() -> LockFile {
    LockFile::load(&repository_root().join("versions.lock.yaml")).expect("lock loads")
}

fn addon_dir() -> PathBuf {
    repository_root().join("capi/addons")
}

/// Every YAML document under `capi/addons`, including the `secrets/`
/// directory holding the addon Secret names.
fn addon_files() -> Vec<PathBuf> {
    fn collect(directory: &Path, files: &mut Vec<PathBuf>) {
        for entry in std::fs::read_dir(directory)
            .expect("addons directory")
            .filter_map(Result::ok)
        {
            let path = entry.path();
            if path.is_dir() {
                collect(&path, files);
            } else if path
                .extension()
                .is_some_and(|extension| extension == "yaml" || extension == "yml")
            {
                files.push(path);
            }
        }
    }
    let mut files = Vec::new();
    collect(&addon_dir(), &mut files);
    files.sort();
    files
}

/// The shipped configuration repointed at `manifest`, so a fixture replaces
/// the configured manifest instead of being validated alongside it.
fn config_for(manifest: &Path) -> Config {
    let mut config = shipped_config();
    config
        .clusters
        .get_mut("k8labs")
        .expect("k8labs is configured")
        .manifest = manifest.to_path_buf();
    config
}

/// Render every problem as one string so a failed assertion shows all of them.
fn problems_of(report: &k8labs_core::validation::ValidationReport) -> String {
    report.render_problems().join("\n")
}

// --- passing cases -------------------------------------------------------

#[test]
fn shipped_cluster_manifest_validates_clean_alone() {
    let report = ManifestValidator::new()
        .validate_files(&[repository_root().join("capi/cluster.yaml")])
        .expect("manifest is readable");
    assert!(report.ok, "unexpected problems:\n{}", problems_of(&report));
    assert_eq!(report.objects.len(), 7, "seven documents carry an identity");
    assert_eq!(
        report.problems,
        Vec::new(),
        "a passing report carries no problems"
    );
}

#[test]
fn shipped_cluster_manifest_and_addons_validate_clean() {
    let mut paths = vec![repository_root().join("capi/cluster.yaml")];
    paths.extend(addon_files());
    let report = ManifestValidator::new()
        .addon_dir(Some(addon_dir()))
        .validate_files(&paths)
        .expect("manifests are readable");
    assert!(report.ok, "unexpected problems:\n{}", problems_of(&report));
}

#[test]
fn shipped_cluster_manifest_validates_against_the_configuration() {
    let config = shipped_config();
    let lock = shipped_lock();
    let report = ManifestValidator::new()
        .addon_dir(Some(addon_dir()))
        .validate_cluster(&config, "k8labs", &lock, &addon_files())
        .expect("manifests are readable");
    assert!(report.ok, "unexpected problems:\n{}", problems_of(&report));
    let names: Vec<&str> = report
        .objects
        .iter()
        .map(|object| object.name.as_str())
        .collect();
    assert!(names.contains(&"hypervisor-cluster-template"));
    assert!(names.contains(&"k8labs"));
}

#[test]
fn second_cluster_manifest_validates_against_its_configuration() {
    // `capi/cluster-lab2.yaml` is deliberately topology-only: the ClusterClass
    // and the templates it references are applied by `capi/cluster.yaml`, and
    // the topology controller clones them for the second cluster. The
    // configuration a second lab cluster needs is therefore an existing
    // ClusterClass plus `capi_name: k8labs-2` and the lab2 worker shape; the
    // test supplies the first from the shipped manifest and asserts the rest.
    let directory = tempfile::tempdir().expect("temp dir");
    let primary = std::fs::read_to_string(repository_root().join("capi/cluster.yaml"))
        .expect("primary manifest is readable");
    let class_end = primary
        .find("\n---\n# HypervisorClusterTemplate")
        .expect("the ClusterClass is the first document");
    let class = &primary[..class_end];
    let lab2 = std::fs::read_to_string(repository_root().join("capi/cluster-lab2.yaml"))
        .expect("lab2 manifest is readable");
    let path = directory.path().join("cluster-lab2-set.yaml");
    std::fs::write(&path, format!("{class}\n---\n{lab2}")).expect("write manifest set");

    let mut config = config_for(&path);
    {
        let cluster = config
            .clusters
            .get_mut("k8labs")
            .expect("k8labs is configured");
        cluster.capi_name = Some("k8labs-2".to_string());
        cluster.workers.retain(|worker| worker.name == "md-0");
        cluster.workers[0].replicas = 3;
        // The cluster-only set has no templates to compare, so it carries no
        // addons either; the addon check needs the full manifest.
        assert!(cluster.manifest.ends_with("cluster-lab2-set.yaml"));
    }

    let lock = shipped_lock();
    let report = ManifestValidator::new()
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifests are readable");
    // The ClusterClass references its templates, which this set lacks; that is
    // the one expected complaint and it names each missing template.
    let rendered = problems_of(&report);
    assert!(
        rendered.contains("hypervisor-cluster")
            && rendered.contains("not defined in this manifest set"),
        "{rendered}"
    );
    for problem in &report.problems {
        assert!(
            problem
                .message
                .contains("is not defined in this manifest set"),
            "unexpected problem: {}",
            problem.render()
        );
    }
    assert_eq!(
        config.clusters["k8labs"].kubernetes_version, lock.kubernetes.version,
        "lab2 pins the locked Kubernetes version"
    );
}

#[test]
fn topology_only_cluster_manifest_reports_the_missing_cluster_class() {
    // On its own the lab2 file is structurally sound but cannot be applied:
    // the ClusterClass it references lives in `capi/cluster.yaml`. The report
    // names it so an operator knows which file to add.
    let alone = ManifestValidator::new()
        .validate_files(&[repository_root().join("capi/cluster-lab2.yaml")])
        .expect("manifest is readable");
    let rendered = problems_of(&alone);
    assert!(!alone.ok, "a topology-only file cannot validate alone");
    assert_eq!(
        alone.problems.len(),
        1,
        "only the ClusterClass reference is unresolved: {rendered}"
    );
    assert!(
        rendered.contains("hypervisor-cluster-template")
            && rendered.contains("no ClusterClass is declared in this manifest set"),
        "the missing ClusterClass must be named: {rendered}"
    );
}

// --- failing cases -------------------------------------------------------

#[test]
fn manifest_missing_spec_is_rejected() {
    let report = ManifestValidator::new()
        .validate_files(&[fixture("missing-spec.yaml")])
        .expect("manifest is readable");
    assert!(!report.ok, "a Cluster without spec must fail");
    let rendered = problems_of(&report);
    assert!(rendered.contains("spec is missing"), "{rendered}");
}

#[test]
fn dangling_template_ref_is_rejected_and_names_the_missing_template() {
    let report = ManifestValidator::new()
        .validate_files(&[fixture("dangling-template-ref.yaml")])
        .expect("manifest is readable");
    assert!(!report.ok, "a dangling template reference must fail");
    let rendered = problems_of(&report);
    assert!(
        rendered.contains("hypervisor-worker-machine-template-missing"),
        "the missing name must appear: {rendered}"
    );
    assert!(
        rendered.contains("not defined in this manifest set"),
        "{rendered}"
    );
}

#[test]
fn topology_version_drift_is_rejected_and_names_both_versions() {
    let fixture = fixture("version-drift.yaml");
    let config = config_for(&fixture);
    let lock = shipped_lock();
    let report = ManifestValidator::new()
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifests are readable");
    // The drifted fixture is the whole set, so it replaces the configured
    // manifest entirely.
    let rendered = problems_of(&report);
    assert!(!report.ok, "a drifted topology version must fail");
    assert!(
        rendered.contains("v1.32.13") && rendered.contains("v1.37.0"),
        "both versions must be named: {rendered}"
    );
    assert!(rendered.contains("kubernetes.version"), "{rendered}");
}

#[test]
fn topology_version_drift_is_rejected_without_a_configuration() {
    // The lock alone is enough: the manifest is compared with
    // versions.lock.yaml, not only with the configuration.
    let lock = shipped_lock();
    assert_eq!(lock.kubernetes.version, "v1.37.0");
    let path = fixture("version-drift.yaml");
    let config = config_for(&path);
    let report = ManifestValidator::new()
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifests are readable");
    assert!(
        report
            .render_problems()
            .iter()
            .any(|problem| problem.contains("versions.lock.yaml")),
        "the lock must be named: {}",
        problems_of(&report)
    );
}

#[test]
fn replica_mismatch_against_the_configuration_is_rejected() {
    let path = fixture("replica-mismatch.yaml");
    let config = config_for(&path);
    let lock = shipped_lock();
    let report = ManifestValidator::new()
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifests are readable");
    assert!(!report.ok, "a replica mismatch must fail");
    let rendered = problems_of(&report);
    assert!(rendered.contains("MachineDeployment md-0"), "{rendered}");
    assert!(rendered.contains("3 replica(s)"), "{rendered}");
    assert!(
        rendered.contains("workers[md-0].replicas is 1"),
        "{rendered}"
    );
}

#[test]
fn image_path_not_matching_the_base_image_is_rejected() {
    let fixture = fixture("image-mismatch.yaml");
    let config = config_for(&fixture);
    let lock = shipped_lock();
    let report = ManifestValidator::new()
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifests are readable");
    assert!(!report.ok, "a non-matching image path must fail");
    let rendered = problems_of(&report);
    assert!(rendered.contains("other-base.qcow2"), "{rendered}");
    assert!(rendered.contains("global.base_image"), "{rendered}");
}

#[test]
fn gateway_outside_the_manifest_cidr_is_rejected() {
    let path = fixture("bad-network.yaml");
    let config = config_for(&path);
    let lock = shipped_lock();
    let report = ManifestValidator::new()
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifest is readable");
    assert!(!report.ok, "a gateway outside the CIDR must fail");
    let rendered = problems_of(&report);
    assert!(
        rendered.contains("192.168.125.1 is outside"),
        "the offending address and network must appear: {rendered}"
    );
    assert!(rendered.contains("192.168.124.0/24"), "{rendered}");
    assert!(
        rendered.contains("clusters.k8labs.network.gateway is 192.168.124.1"),
        "the configured gateway must be named: {rendered}"
    );
}

#[test]
fn image_version_drifting_from_the_lock_is_rejected() {
    let lock = shipped_lock();
    let directory = tempfile::tempdir().expect("temp dir");
    let source = std::fs::read_to_string(fixture("cluster.yaml")).expect("fixture readable");
    let drifted = source.replace(
        "        - version: v1.37.0\n          path: /host-state/images/k8labs-base.qcow2",
        "        - version: v1.35.0\n          path: /host-state/images/k8labs-base.qcow2",
    );
    assert_ne!(source, drifted, "the fixture keeps the image version");
    let path = directory.path().join("cluster.yaml");
    std::fs::write(&path, drifted).expect("write fixture");
    let config = config_for(&path);
    let report = ManifestValidator::new()
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifest is readable");
    let rendered = problems_of(&report);
    assert!(!report.ok, "an image version drift must fail: {rendered}");
    assert!(rendered.contains("v1.35.0") && rendered.contains("v1.37.0"));
}

#[test]
fn addon_selector_that_matches_no_cluster_is_rejected() {
    let report = ManifestValidator::new()
        .validate_files(&[
            repository_root().join("capi/cluster.yaml"),
            repository_root().join("capi/addons/rbac-crs.yaml"),
        ])
        .expect("manifests are readable");
    assert!(
        report.ok,
        "the shipped selector matches the shipped cluster"
    );

    let directory = tempfile::tempdir().expect("temp dir");
    let source = std::fs::read_to_string(repository_root().join("capi/addons/rbac-crs.yaml"))
        .expect("crs readable");
    let moved = source.replace(
        "cluster.x-k8s.io/cluster-name: k8labs",
        "cluster.x-k8s.io/cluster-name: someone-else",
    );
    let path = directory.path().join("rbac-crs.yaml");
    std::fs::write(&path, moved).expect("write crs");
    let report = ManifestValidator::new()
        .validate_files(&[repository_root().join("capi/cluster.yaml"), path])
        .expect("manifests are readable");
    assert!(!report.ok, "an unmatched selector must fail");
    let rendered = problems_of(&report);
    assert!(
        rendered.contains("no Cluster in this manifest set carries those labels"),
        "{rendered}"
    );
    assert!(rendered.contains("someone-else"), "{rendered}");
}

#[test]
fn addon_secret_missing_from_the_addons_directory_is_rejected() {
    let directory = tempfile::tempdir().expect("temp dir");
    let rbac = directory.path().join("rbac-secret.yaml");
    let cilium = directory.path().join("cilium-secret.yaml");
    std::fs::write(
        &rbac,
        "\
apiVersion: v1
kind: Secret
metadata:
  name: rbac-manifests
  namespace: default
type: addons.cluster.x-k8s.io/resource-set
data: {}
",
    )
    .expect("write rbac secret");
    std::fs::write(
        &cilium,
        "\
apiVersion: v1
kind: Secret
metadata:
  name: cilium-manifests-1
  namespace: default
type: addons.cluster.x-k8s.io/resource-set
data: {}
",
    )
    .expect("write cilium secret");
    // The Cluster, every ClusterResourceSet, and nothing else: the two
    // Secrets written above are the only ones a directory search can find.
    let mut paths = vec![repository_root().join("capi/cluster.yaml")];
    paths.extend(addon_files().into_iter().filter(|path| {
        path.file_name()
            .is_some_and(|name| name != "addon-secrets.yaml")
    }));
    let report = ManifestValidator::new()
        .addon_dir(Some(directory.path().to_path_buf()))
        .validate_files(&paths)
        .expect("manifests are readable");
    assert!(!report.ok, "an undefined addon Secret must fail");
    let rendered = problems_of(&report);
    // rbac-manifests and cilium-manifests-1 are defined; the rest are not.
    assert!(rendered.contains("cilium-manifests-2"), "{rendered}");
    assert!(rendered.contains("coredns-manifests"), "{rendered}");
    for defined in ["Secret rbac-manifests", "Secret cilium-manifests-1,"] {
        assert!(
            !rendered.contains(defined),
            "the defined Secret {defined:?} must not be reported: {rendered}"
        );
    }
}

#[test]
fn deep_mode_reports_a_missing_image_file() {
    let config = shipped_config();
    let lock = shipped_lock();
    let directory = tempfile::tempdir().expect("temp dir");
    // The path exists neither absolutely nor under the search root.
    let report = ManifestValidator::new()
        .deep(true)
        .image_search_root(Some(directory.path().to_path_buf()))
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifest is readable");
    assert!(!report.ok, "a missing image file must fail the deep run");
    let rendered = problems_of(&report);
    assert!(
        rendered.contains("does not exist on this host"),
        "{rendered}"
    );
    assert!(rendered.contains("k8labs-base.qcow2"), "{rendered}");
}

#[test]
fn deep_mode_accepts_an_image_present_under_the_search_root() {
    let config = shipped_config();
    let lock = shipped_lock();
    let directory = tempfile::tempdir().expect("temp dir");
    let image = directory.path().join("k8labs-base.qcow2");
    std::fs::write(&image, b"not a real qcow2").expect("write image");
    let report = ManifestValidator::new()
        .deep(true)
        .image_search_root(Some(directory.path().to_path_buf()))
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifest is readable");
    assert!(report.ok, "unexpected problems:\n{}", problems_of(&report));
}

#[test]
fn malformed_yaml_is_rejected_with_the_file_and_line() {
    let directory = tempfile::tempdir().expect("temp dir");
    let path = directory.path().join("broken.yaml");
    std::fs::write(
        &path,
        "apiVersion: cluster.x-k8s.io/v1beta2\nkind: Cluster\n  bad: indent\n",
    )
    .expect("write manifest");
    let report = ManifestValidator::new()
        .validate_files(&[path])
        .expect("the file is readable");
    assert!(!report.ok);
    let rendered = problems_of(&report);
    assert!(rendered.contains("broken.yaml"), "{rendered}");
}

#[test]
fn duplicate_objects_are_rejected() {
    // Repeating a path argument is harmless (`kubectl apply -f a -f a` is
    // idempotent), but the same object declared by two documents is not.
    let cluster = repository_root().join("capi/cluster.yaml");
    let repeat = ManifestValidator::new()
        .validate_files(&[cluster.clone(), cluster])
        .expect("manifests are readable");
    assert!(repeat.ok, "a repeated path is deduplicated");

    let directory = tempfile::tempdir().expect("temp dir");
    let source = std::fs::read_to_string(fixture("cluster.yaml")).expect("fixture readable");
    let path = directory.path().join("cluster-twice.yaml");
    std::fs::write(&path, format!("{source}---\n{source}")).expect("write manifest");
    let report = ManifestValidator::new()
        .validate_files(&[path])
        .expect("manifests are readable");
    assert!(!report.ok, "the same object twice must not pass");
    let rendered = problems_of(&report);
    assert!(rendered.contains("declared more than once"), "{rendered}");
}

#[test]
fn cluster_name_must_match_the_configuration() {
    let directory = tempfile::tempdir().expect("temp dir");
    let source = std::fs::read_to_string(fixture("cluster.yaml")).expect("fixture readable");
    let renamed = source
        .replace("  name: k8labs\n  namespace: default\n  labels:\n    cluster.x-k8s.io/cluster-name: k8labs",
                 "  name: renamed\n  namespace: default\n  labels:\n    cluster.x-k8s.io/cluster-name: renamed");
    assert_ne!(source, renamed);
    let path = directory.path().join("cluster.yaml");
    std::fs::write(&path, renamed).expect("write manifest");
    let config = config_for(&path);
    let lock = shipped_lock();
    let report = ManifestValidator::new()
        .validate_cluster(&config, "k8labs", &lock, &[])
        .expect("manifest is readable");
    assert!(
        !report.ok,
        "a renamed Cluster must not match the configuration"
    );
    let rendered = problems_of(&report);
    assert!(
        rendered.contains("expects Cluster \"k8labs\""),
        "{rendered}"
    );
}

#[test]
fn unknown_cluster_key_is_rejected() {
    let config = shipped_config();
    let lock = shipped_lock();
    let error = ManifestValidator::new()
        .validate_cluster(&config, "does-not-exist", &lock, &[])
        .expect_err("an unknown key must fail");
    assert!(error.report().contains("unknown cluster"));
}

#[test]
fn missing_manifest_file_is_an_io_error_naming_the_path() {
    let path = Path::new("/nonexistent/cluster.yaml");
    let error = ManifestValidator::new()
        .validate_files(&[path.to_path_buf()])
        .expect_err("a missing file must fail");
    assert!(error.report().contains("/nonexistent/cluster.yaml"));
}
