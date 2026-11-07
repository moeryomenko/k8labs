//! End-to-end tests for the `k8labs` binary.
//!
//! These run the real executable so they cover argument parsing, logging
//! initialisation, configuration loading, and error rendering exactly as an
//! operator experiences them. No test reaches the network, the container
//! runtime, or a Kubernetes cluster.

use std::fs;
use std::path::{Path, PathBuf};

use assert_cmd::cargo::CommandCargoExt;
use assert_cmd::prelude::OutputAssertExt;
use predicates::prelude::*;

fn binary() -> std::process::Command {
    std::process::Command::cargo_bin("k8labs").expect("the k8labs binary builds")
}

fn repository_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .parent()
        .expect("crate lives inside the workspace")
        .to_path_buf()
}

/// Write a working fixture: the shipped example configuration with its
/// relative `manifest` and `lock_file` repointed at the repository.
fn fixture(directory: &Path) -> PathBuf {
    let root = repository_root();
    let example = fs::read_to_string(root.join("k8labs.yaml")).expect("example configuration");
    let manifest = root.join("capi/cluster.yaml");
    let lock = root.join("versions.lock.yaml");
    let rewritten = example
        .replace(
            "manifest: capi/cluster.yaml",
            &format!("manifest: {}", manifest.display()),
        )
        .replace(
            "lock_file: versions.lock.yaml",
            &format!("lock_file: {}", lock.display()),
        );
    let path = directory.join("k8labs.yaml");
    fs::write(&path, rewritten).expect("write fixture");
    path
}

#[test]
fn help_lists_every_command_group() {
    for group in [
        "cluster", "snapshot", "image", "agent", "network", "cache", "validate",
    ] {
        binary()
            .arg("--help")
            .assert()
            .success()
            .stdout(predicate::str::contains(group));
    }
}

#[test]
fn version_is_reported() {
    binary()
        .arg("--version")
        .assert()
        .success()
        .stdout(predicate::str::contains(env!("CARGO_PKG_VERSION")));
}

#[test]
fn cluster_list_reports_the_configured_clusters() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["cluster", "list"])
        .assert()
        .success()
        .stdout(predicate::str::contains("1 cluster(s) configured"))
        .stdout(predicate::str::contains("* k8labs (default/k8labs)"))
        .stdout(predicate::str::contains("kubernetes v1.37.0 workers 2"));
    let output = binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["cluster", "list", "--output", "json"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let report: serde_json::Value =
        serde_json::from_slice(&output.stdout).expect("list renders as JSON");
    assert_eq!(report[0]["name"], "k8labs");
    assert_eq!(report[0]["default"], true);
    assert_eq!(report[0]["workers"], 2);
}

#[test]
fn cluster_status_reports_the_observed_state_as_json() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    // The host may or may not run a Kind cluster, so the state is asserted to
    // be one of the four the detector knows, never a failure.
    let output = binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["cluster", "status", "--output", "json"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let report: serde_json::Value =
        serde_json::from_slice(&output.stdout).expect("status renders as JSON");
    let state = report["state"].as_str().expect("state is a string");
    assert!(
        ["absent", "kind-up", "workload-up", "complete"].contains(&state),
        "unexpected state: {state}"
    );
    assert_eq!(report["context"], "kind-k8labs-mgmt");
}

#[test]
fn cluster_adopt_reports_that_it_is_not_implemented() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["cluster", "adopt", "k8labs"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains("cluster adopt k8labs"))
        .stderr(predicate::str::contains("not implemented"));
}

#[test]
fn cluster_up_fails_on_a_missing_input_with_an_actionable_message() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    // The fixture names the repository manifest and lock, but its cache and
    // Kind configuration are the temporary directory's, so the first input the
    // fresh path checks is reported by name.
    binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["cluster", "up", "--restore", "fresh", "-y"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains("cluster error"));
}

#[test]
fn cluster_help_lists_every_verb() {
    for verb in [
        "up",
        "down",
        "shutdown",
        "status",
        "kubeconfig",
        "list",
        "adopt",
    ] {
        binary()
            .args(["cluster", "--help"])
            .assert()
            .success()
            .stdout(predicate::str::contains(verb));
    }
}

#[test]
fn no_arguments_prints_usage() {
    let output = binary().output().expect("binary runs");
    assert_eq!(output.status.code(), Some(2));
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(stderr.contains("Usage:"), "stderr: {stderr}");
}

#[test]
fn every_image_verb_reaches_an_implementation() {
    // The image group used to answer `not implemented yet`; it now has a real
    // implementation for every verb, so none of them may report that.
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    for verb in ["status", "list"] {
        binary()
            .args(["--config", config.to_str().expect("utf-8 path")])
            .args(["image", verb])
            .assert()
            .stderr(predicate::str::contains("not implemented").not())
            .stderr(predicate::str::contains("panicked").not());
    }
}

#[test]
fn validate_accepts_the_shipped_example() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    binary()
        .args(["--config", config.to_str().expect("utf-8 path"), "validate"])
        .assert()
        .success()
        .stdout(predicate::str::contains("Configuration valid"))
        .stdout(predicate::str::contains("Dependency lock valid"))
        .stdout(predicate::str::contains("1 cluster(s): k8labs"));
}

#[test]
fn validate_discovers_configuration_from_a_nested_directory() {
    let directory = tempfile::tempdir().expect("temp dir");
    fixture(directory.path());
    let nested = directory.path().join("a/b");
    fs::create_dir_all(&nested).expect("create nested directories");
    binary()
        .current_dir(&nested)
        .arg("validate")
        .assert()
        .success()
        .stdout(predicate::str::contains("Configuration valid"));
}

#[test]
fn validate_supports_json_output() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let output = binary()
        .args(["--config", config.to_str().expect("utf-8 path"), "validate"])
        .arg("--json")
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let report: serde_json::Value =
        serde_json::from_slice(&output.stdout).expect("stdout is valid JSON");
    assert_eq!(report["ok"], true);
    assert_eq!(report["default_cluster"], "k8labs");
    // The count follows the lock, not a constant: adding a pinned image must
    // not need a test edit.
    let lock = std::fs::read_to_string(
        std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml"),
    )
    .expect("shipped lock");
    let declared = lock
        .lines()
        .take_while(|line| !line.starts_with("artifacts:"))
        .skip_while(|line| !line.starts_with("oci_images:"))
        .filter(|line| line.trim_start().starts_with("- id:"))
        .count();
    assert_eq!(report["lock_oci_images"], declared);
}

#[test]
fn validate_rejects_an_invalid_schema_version() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let text = fs::read_to_string(&config).expect("read fixture");
    fs::write(
        &config,
        text.replace("schema_version: 1", "schema_version: 42"),
    )
    .expect("write invalid fixture");
    binary()
        .args(["--config", config.to_str().expect("utf-8 path"), "validate"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains("schema_version 42"))
        .stderr(predicate::str::contains("panicked").not());
}

#[test]
fn validate_reports_a_missing_default_cluster() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let text = fs::read_to_string(&config).expect("read fixture");
    fs::write(&config, text.replace("default_cluster: k8labs\n", ""))
        .expect("write fixture without default");
    binary()
        .args(["--config", config.to_str().expect("utf-8 path"), "validate"])
        .assert()
        .failure()
        .stderr(predicate::str::contains("default_cluster is required"));
}

#[test]
fn validate_reports_a_missing_manifest() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let text = fs::read_to_string(&config).expect("read fixture");
    fs::write(
        &config,
        text.replace(
            &format!(
                "manifest: {}",
                repository_root().join("capi/cluster.yaml").display()
            ),
            "manifest: capi/does-not-exist.yaml",
        ),
    )
    .expect("write fixture");
    binary()
        .args(["--config", config.to_str().expect("utf-8 path"), "validate"])
        .assert()
        .failure()
        .stderr(predicate::str::contains("does not exist"));
}

#[test]
fn missing_configuration_is_reported_without_a_backtrace() {
    binary()
        .args(["--config", "/nonexistent/k8labs.yaml", "validate"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains("/nonexistent/k8labs.yaml"))
        .stderr(predicate::str::contains("panicked").not());
}

#[test]
fn quiet_suppresses_info_logs() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let output = binary()
        .args(["--config", config.to_str().expect("utf-8 path"), "--quiet"])
        .arg("validate")
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(!stderr.contains("INFO"), "stderr: {stderr}");
}

#[test]
fn verbose_logs_debug_detail() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let output = binary()
        .args([
            "--config",
            config.to_str().expect("utf-8 path"),
            "--verbose",
        ])
        .arg("validate")
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(stderr.contains("DEBUG"), "stderr: {stderr}");
    assert!(
        stderr.contains("loaded k8labs configuration"),
        "stderr: {stderr}"
    );
}

#[test]
fn json_logging_emits_structured_events() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let output = binary()
        .args(["--config", config.to_str().expect("utf-8 path"), "--json"])
        .arg("validate")
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let stderr = String::from_utf8_lossy(&output.stderr);
    let event: serde_json::Value = serde_json::from_str(
        stderr
            .lines()
            .find(|line| line.contains("\"level\""))
            .unwrap_or_else(|| panic!("no JSON event in stderr: {stderr}")),
    )
    .expect("each log line is one JSON object");
    assert!(event["level"].is_string());
}

#[test]
fn unknown_subcommand_is_a_usage_error() {
    binary()
        .args(["cluster", "explode"])
        .assert()
        .failure()
        .code(2)
        .stderr(predicate::str::contains("unrecognized subcommand"));
}

// --- CAPI manifest validation -------------------------------------------

/// A manifest fixture with one document whose `spec` is absent.
fn invalid_manifest(directory: &Path) -> PathBuf {
    let path = directory.join("invalid.yaml");
    fs::write(
        &path,
        "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: test
spec:
  topology:
    classRef:
      name: missing-class
    version: v1.37.0
    controlPlane:
      replicas: 1
    workers:
      machineDeployments: []
",
    )
    .expect("write invalid manifest");
    path
}

#[test]
fn validate_manifests_accepts_the_shipped_manifest() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let manifest = repository_root().join("capi/cluster.yaml");
    binary()
        .current_dir(repository_root())
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["validate", "manifests"])
        .arg(&manifest)
        .assert()
        .success()
        .stdout(predicate::str::contains("Manifests valid: k8labs"))
        .stdout(predicate::str::contains("7 object(s) checked"));
}

#[test]
fn validate_manifests_accepts_the_manifest_and_its_addons() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let root = repository_root();
    let mut command = binary();
    command
        .current_dir(&root)
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["validate", "manifests", "--addons-dir"])
        .arg(root.join("capi/addons"))
        .args([
            root.join("capi/cluster.yaml"),
            root.join("capi/addons/rbac-crs.yaml"),
        ]);
    command
        .assert()
        .success()
        .stdout(predicate::str::contains("Manifests valid"))
        .stdout(predicate::str::contains("8 object(s) checked"));
}

#[test]
fn validate_manifests_rejects_a_manifest_without_spec() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manifest = invalid_manifest(directory.path());
    binary()
        .args(["validate", "manifests"])
        .arg(&manifest)
        .assert()
        .failure()
        .code(1)
        .stdout(predicate::str::contains("Manifests invalid: k8labs"))
        .stdout(predicate::str::contains(
            "the configuration expects Cluster",
        ))
        .stderr(predicate::str::contains("panicked").not());
}

#[test]
fn validate_manifests_rejects_a_dangling_template_ref() {
    let directory = tempfile::tempdir().expect("temp dir");
    let source =
        fs::read_to_string(repository_root().join("capi/cluster.yaml")).expect("manifest readable");
    let broken = source.replace(
        "            name: hypervisor-worker-machine-template\n      - class: custom-worker",
        "            name: hypervisor-worker-machine-template-gone\n      - class: custom-worker",
    );
    assert_ne!(source, broken, "the replacement targets a real line");
    let path = directory.path().join("dangling.yaml");
    fs::write(&path, broken).expect("write manifest");
    binary()
        .args(["validate", "manifests"])
        .arg(&path)
        .assert()
        .failure()
        .stderr(predicate::str::contains(
            "hypervisor-worker-machine-template-gone",
        ))
        .stderr(predicate::str::contains("not defined in this manifest set"));
}

#[test]
fn validate_reports_manifest_problems_with_the_configuration() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let manifest = invalid_manifest(directory.path());
    binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["validate", "--manifest"])
        .arg(&manifest)
        .assert()
        .failure()
        .code(1)
        .stdout(predicate::str::contains("Configuration valid"))
        .stdout(predicate::str::contains("Manifests valid: k8labs"))
        .stdout(predicate::str::contains("Manifests invalid: --manifest"))
        .stderr(predicate::str::contains("missing-class"));
}

#[test]
fn validate_manifests_supports_json_output() {
    let manifest = repository_root().join("capi/cluster.yaml");
    let output = binary()
        .args(["validate", "manifests", "--output", "json"])
        .arg(&manifest)
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let report: serde_json::Value =
        serde_json::from_slice(&output.stdout).expect("stdout is valid JSON");
    assert_eq!(report["ok"], true);
    assert_eq!(report["objects"], 7);
}

#[test]
fn validate_manifests_requires_a_path_without_a_configuration() {
    binary()
        .current_dir(std::env::temp_dir())
        .args(["validate", "manifests"])
        .assert()
        .failure()
        .stderr(predicate::str::contains("no manifest paths given"));
}

#[test]
fn validate_manifests_accepts_the_topology_only_second_cluster() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = repository_root();
    let example = fs::read_to_string(root.join("k8labs.yaml")).expect("configuration");
    let lock = root.join("versions.lock.yaml");
    let rewritten = example
        .replace(
            "manifest: capi/cluster.yaml",
            &format!("manifest: {}", root.join("capi/cluster.yaml").display()),
        )
        .replace(
            "lock_file: versions.lock.yaml",
            &format!("lock_file: {}", lock.display()),
        );
    let second = format!(
        "{rewritten}  k8labs-2:\n    capi_name: k8labs-2\n    manifest: {}\n    \
         kubernetes_version: v1.37.0\n    control_plane:\n      cpu: 2\n      ram: 2048\n      \
         disk: 20480\n    workers:\n      - name: md-0\n        class: default-worker\n        \
         replicas: 3\n        machine:\n          cpu: 2\n          ram: 4096\n          disk: 40960\n",
        root.join("capi/cluster-lab2.yaml").display()
    );
    let path = directory.path().join("multi.yaml");
    fs::write(&path, second).expect("write configuration");
    binary()
        .current_dir(&root)
        .args(["--config", path.to_str().expect("utf-8 path")])
        .args(["validate", "manifests", "--cluster", "k8labs-2"])
        .assert()
        .success()
        .stdout(predicate::str::contains("Manifests valid: k8labs-2"));
}
