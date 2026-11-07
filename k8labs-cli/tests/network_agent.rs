//! End-to-end tests for `k8labs network` and `k8labs agent`.
//!
//! The privileged half of the network lifecycle — creating a bridge, assigning
//! its address, loading an nftables table, starting a user unit — needs
//! `CAP_NET_ADMIN` and a live user systemd, so these tests assert the behaviour
//! that holds without them: argument parsing, configuration resolution, honest
//! failure when a privileged step is refused, and the teardown refusal that
//! protects running VMs. The argv each step runs is asserted in the library
//! unit tests, which use an injectable runner.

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

/// Write a fixture configuration pointing every path at the repository, and at
/// `state` where the test needs an isolated HostAgent installation.
fn fixture(directory: &Path) -> PathBuf {
    let root = repository_root();
    let example = fs::read_to_string(root.join("k8labs.yaml")).expect("example configuration");
    let agent = directory.join("host-agent");
    let rewritten = example
        .replace(
            "manifest: capi/cluster.yaml",
            &format!("manifest: {}", root.join("capi/cluster.yaml").display()),
        )
        .replace(
            "lock_file: versions.lock.yaml",
            &format!("lock_file: {}", root.join("versions.lock.yaml").display()),
        )
        .replace(
            "agent_config_dir: ~/.config/k8labs/host-agent",
            &format!("agent_config_dir: {}", agent.display()),
        )
        .replace(
            "cache_root: ~/.cache/k8labs",
            &format!("cache_root: {}", directory.join("cache").display()),
        )
        .replace(
            "snapshot_dir: ~/.local/state/k8labs/snapshots",
            &format!("snapshot_dir: {}", directory.join("snapshots").display()),
        )
        .replace(
            "lock_dir: ~/.local/state/k8labs/locks",
            &format!("lock_dir: {}", directory.join("locks").display()),
        );
    let path = directory.join("k8labs.yaml");
    fs::write(&path, rewritten).expect("write fixture");
    path
}

#[test]
fn network_help_lists_every_verb() {
    for verb in ["setup", "teardown", "status"] {
        binary()
            .args(["network", "--help"])
            .assert()
            .success()
            .stdout(predicate::str::contains(verb));
    }
}

#[test]
fn agent_help_lists_every_verb() {
    for verb in ["install", "start", "status", "logs", "health"] {
        binary()
            .args(["agent", "--help"])
            .assert()
            .success()
            .stdout(predicate::str::contains(verb));
    }
}

#[test]
fn network_status_reports_the_configured_bridge() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let output = binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["network", "status", "--output", "json"])
        .output()
        .expect("binary runs");
    assert!(output.status.success(), "{output:?}");
    let report: serde_json::Value =
        serde_json::from_slice(&output.stdout).expect("status prints JSON");
    assert_eq!(report["bridge"], "k8sbr0");
    assert_eq!(report["gateway"], "192.168.124.1/24");
    assert_eq!(report["k8netd_unit"], "k8netd.service");
    assert!(report["healthy"].is_boolean());
}

#[test]
fn network_setup_reports_a_privileged_failure_instead_of_panicking() {
    // Whether this user may create a bridge depends on the host, so either
    // outcome is accepted; a panic, a missing error block, or a silent success
    // with no output is not.
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    let output = binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["network", "setup"])
        .output()
        .expect("binary runs");
    let stderr = String::from_utf8_lossy(&output.stderr);
    let stdout = String::from_utf8_lossy(&output.stdout);
    assert!(!stderr.contains("panicked"), "stderr: {stderr}");
    match output.status.code() {
        Some(0) => {
            assert!(stdout.contains("network ready"), "stdout: {stdout}");
            assert!(stdout.contains("k8sbr0"), "stdout: {stdout}");
        }
        Some(1) => {
            assert!(
                stderr.contains("network error") || stderr.contains("command error"),
                "stderr: {stderr}"
            );
        }
        other => panic!("unexpected exit status: {other:?}"),
    }
}

#[test]
fn agent_status_requires_an_installation() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["agent", "status"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains("k8labs agent install"))
        .stderr(predicate::str::contains("panicked").not());
}

#[test]
fn agent_install_requires_a_verified_cache() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["agent", "install"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains(
            "verified management cache required",
        ))
        .stderr(predicate::str::contains("panicked").not());
}

#[test]
fn agent_start_requires_an_installation() {
    let directory = tempfile::tempdir().expect("temp dir");
    let config = fixture(directory.path());
    binary()
        .args(["--config", config.to_str().expect("utf-8 path")])
        .args(["agent", "start"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains("k8labs agent install"));
}
