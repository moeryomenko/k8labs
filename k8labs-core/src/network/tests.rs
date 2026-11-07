//! Unit tests for the network lifecycle state machine.

use std::fs;
use std::net::Ipv4Addr;
use std::path::Path;

use super::*;

fn network() -> crate::config::NetworkConfig {
    crate::config::NetworkConfig {
        bridge_name: "k8sbr0".to_string(),
        cidr: "192.168.124.0/24".to_string(),
        gateway: Ipv4Addr::new(192, 168, 124, 1),
        dns: Ipv4Addr::new(192, 168, 124, 1),
        nat_table: "k8slab".to_string(),
        wan_interface: Some("enp8s0".to_string()),
    }
}

fn manager(sysfs: &Path) -> NetworkManager {
    // The runtime directory must not be the host's: `healthy()` also requires
    // the k8netd control socket to exist, and a test that reads
    // /run/user/<uid> passes or fails with whatever the host daemon happens to
    // be doing. A private directory keeps the assertion about the bridge.
    let runtime = sysfs.join("runtime/k8snet");
    fs::create_dir_all(&runtime).expect("runtime directory");
    fs::write(runtime.join("control.sock"), b"").expect("control socket");
    NetworkManager::new(&network(), K8netd::new(sysfs.join("runtime")))
        .expect("network configuration")
        .with_sys_class_net(sysfs)
}

fn sysfs(root: &Path, members: &[&str]) {
    let brif = root.join("k8sbr0").join("brif");
    fs::create_dir_all(&brif).expect("brif directory");
    for member in members {
        fs::write(brif.join(member), b"").expect("member entry");
    }
}

#[test]
fn setup_creates_the_bridge_and_starts_k8netd() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let runner = RecordingRunner::new().failing_first("nft", "No such file or directory");
    let report = manager.setup(&runner, false).expect("setup");

    assert_eq!(report.state, BridgeState::Created);
    assert!(
        !report.status.bridge.present,
        "sysfs is not written by the mock"
    );
    // The membership probe runs first because the bridge has no sysfs entry.
    let ip = runner.argv_of("ip");
    assert_eq!(ip[0], vec!["link", "show", "master", "k8sbr0"], "{ip:?}");
    assert_eq!(
        ip[1],
        vec!["link", "add", "k8sbr0", "type", "bridge"],
        "{ip:?}"
    );
    assert_eq!(
        ip[3],
        vec!["addr", "add", "192.168.124.1/24", "dev", "k8sbr0"]
    );
    let nft = runner.argv_of("nft");
    assert_eq!(nft[0], vec!["list", "table", "inet", "k8slab"], "{nft:?}");
    assert_eq!(nft[1][0..4], ["add", "table", "inet", "k8slab"], "{nft:?}");
    assert_eq!(
        runner.argv_of("systemctl"),
        vec![
            vec!["--user", "start", "k8netd.service"],
            vec!["--user", "is-active", "--quiet", "k8netd.service"],
        ]
    );
    assert!(report.status.bridge.nat);
    assert!(report.status.k8netd.active);
}

#[test]
fn setup_reports_the_failing_step() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let runner = RecordingRunner::new().failing("ip", "RTNETLINK answers: Operation not permitted");
    let error = manager
        .setup(&runner, false)
        .expect_err("a privileged operation fails unprivileged");
    assert!(
        error.to_string().contains("Operation not permitted"),
        "{error}"
    );
    assert!(
        runner.argv_of("systemctl").is_empty(),
        "k8netd is not started when the bridge fails"
    );
}

#[test]
fn setup_with_force_recreates_the_bridge() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), &[]);
    let manager = manager(directory.path());
    let runner = RecordingRunner::new();
    let report = manager.setup(&runner, true).expect("forced setup");
    assert_eq!(report.state, BridgeState::Reconciled);
    let ip = runner.argv_of("ip");
    assert_eq!(ip[0], vec!["link", "delete", "k8sbr0", "type", "bridge"]);
    assert_eq!(ip[1], vec!["link", "add", "k8sbr0", "type", "bridge"]);
}

#[test]
fn teardown_refuses_while_vms_are_attached() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), &["vnet0", "vnet1"]);
    let manager = manager(directory.path());
    // With a sysfs entry present the members come from sysfs; the `ip` fallback
    // is covered by the bridge tests.
    let runner = RecordingRunner::new();
    let error = manager.teardown(&runner, false).expect_err("refusal");
    assert!(
        error
            .to_string()
            .contains("still has 2 attached interface(s)"),
        "{error}"
    );
    assert!(error.to_string().contains("vnet0, vnet1"), "{error}");
    assert!(
        runner.argv().is_empty(),
        "a refused teardown changes nothing: {:?}",
        runner.argv()
    );
}

#[test]
fn teardown_with_force_stops_k8netd_then_removes_the_bridge() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), &["vnet0"]);
    let manager = manager(directory.path());
    let runner = RecordingRunner::new();
    let report = manager.teardown(&runner, true).expect("forced teardown");
    assert_eq!(report.detached, vec!["vnet0".to_string()]);
    assert_eq!(report.bridge, "k8sbr0");
    assert_eq!(report.k8netd, "k8netd.service");

    let all = runner.argv();
    let stop = all
        .iter()
        .position(|argv| argv.contains(&"stop".to_string()))
        .expect("k8netd is stopped");
    let delete = all
        .iter()
        .position(|argv| argv.contains(&"delete".to_string()))
        .expect("bridge is removed");
    assert!(
        stop < delete,
        "k8netd stops before the bridge goes: {all:?}"
    );
    assert!(all
        .iter()
        .any(|argv| argv == &["--user", "stop", "k8netd.service"]));
    assert!(all
        .iter()
        .any(|argv| argv == &["delete", "table", "inet", "k8slab"]));
}

#[test]
fn teardown_of_a_detached_bridge_removes_everything() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), &[]);
    let manager = manager(directory.path());
    let runner = RecordingRunner::new();
    let report = manager.teardown(&runner, false).expect("teardown");
    assert!(report.detached.is_empty());
    let all = runner.argv();
    assert!(all
        .iter()
        .any(|argv| argv == &["delete", "table", "inet", "k8slab"]));
    assert!(all
        .iter()
        .any(|argv| argv == &["link", "delete", "k8sbr0", "type", "bridge"]));
}

#[test]
fn status_and_health_summarize_the_network() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let runner = RecordingRunner::new();
    let status = manager.status(&runner).expect("status");
    assert!(!status.healthy());
    assert_eq!(
        status.lines(),
        vec![
            "bridge k8sbr0: absent".to_string(),
            "NAT rules: loaded".to_string(),
            "attached interfaces: none".to_string(),
            "k8netd k8netd.service: active".to_string(),
        ]
    );
    assert!(!manager.healthy(&runner).expect("health"));

    sysfs(directory.path(), &["vnet0"]);
    let status = manager.status(&runner).expect("status");
    assert!(status.bridge.present);
    assert_eq!(status.bridge.members, vec!["vnet0".to_string()]);
    assert!(manager.healthy(&runner).expect("health"));

    let runner = RecordingRunner::new().failing("nft", "No such file or directory");
    let status = manager.status(&runner).expect("status");
    assert!(!status.healthy());
    assert_eq!(status.lines()[1], "NAT rules: missing");
}

#[test]
fn manager_rejects_an_unusable_network() {
    let mut broken = network();
    broken.cidr = "192.168.124.0".to_string();
    let error =
        NetworkManager::new(&broken, K8netd::new("/run/user/1000")).expect_err("invalid cidr");
    assert!(error.to_string().contains("is not an IPv4 CIDR"), "{error}");
}
