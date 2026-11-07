//! Unit tests for bridge argv rendering, sysfs membership, and reconciliation.

use std::fs;
use std::net::Ipv4Addr;
use std::path::Path;

use super::*;
use crate::network::RecordingRunner;

fn spec() -> BridgeSpec {
    BridgeSpec {
        name: "k8sbr0".to_string(),
        cidr: "192.168.124.0/24".to_string(),
        gateway: Ipv4Addr::new(192, 168, 124, 1),
        nat_table: "k8slab".to_string(),
        wan_interface: Some("enp8s0".to_string()),
    }
}

fn config() -> crate::config::NetworkConfig {
    crate::config::NetworkConfig {
        bridge_name: "k8sbr0".to_string(),
        cidr: "192.168.124.0/24".to_string(),
        gateway: Ipv4Addr::new(192, 168, 124, 1),
        dns: Ipv4Addr::new(192, 168, 124, 1),
        nat_table: "k8slab".to_string(),
        wan_interface: Some("enp8s0".to_string()),
    }
}

/// A sysfs tree with `bridge` present and `members` attached to it.
fn sysfs(root: &Path, bridge: &str, members: &[&str]) {
    let brif = root.join(bridge).join("brif");
    fs::create_dir_all(&brif).expect("brif directory");
    for member in members {
        fs::write(brif.join(member), b"").expect("member entry");
    }
}

#[test]
fn bridge_argv_matches_the_documented_commands() {
    let spec = spec();
    assert_eq!(
        spec.link_add_args(),
        vec!["link", "add", "k8sbr0", "type", "bridge"]
    );
    assert_eq!(
        spec.addr_add_args(),
        vec!["addr", "add", "192.168.124.1/24", "dev", "k8sbr0"]
    );
    assert_eq!(spec.link_up_args(), vec!["link", "set", "k8sbr0", "up"]);
    assert_eq!(
        spec.link_delete_args(),
        vec!["link", "delete", "k8sbr0", "type", "bridge"]
    );
    assert_eq!(spec.link_show_args(), vec!["link", "show", "k8sbr0"]);
    assert_eq!(
        spec.nat_table_args(),
        vec![
            "add",
            "table",
            "inet",
            "k8slab",
            ";",
            "add",
            "chain",
            "inet",
            "k8slab",
            "postrouting",
            "{",
            "type",
            "nat",
            "hook",
            "postrouting",
            "priority",
            "100",
            ";",
            "}",
        ]
    );
    assert_eq!(
        spec.nat_rule_args("enp8s0"),
        vec![
            "add",
            "rule",
            "inet",
            "k8slab",
            "postrouting",
            "ip",
            "saddr",
            "192.168.124.0/24",
            "oifname",
            "enp8s0",
            "masquerade",
        ]
    );
    assert_eq!(
        spec.nat_delete_args(),
        vec!["delete", "table", "inet", "k8slab"]
    );
    assert_eq!(spec.gateway_cidr(), "192.168.124.1/24");
    assert_eq!(spec.prefix(), 24);
    assert!(spec.nat_enabled());
    assert_eq!(spec.to_string(), "k8sbr0 (192.168.124.1/24)");
}

#[test]
fn empty_nat_table_disables_nat() {
    let mut spec = spec();
    spec.nat_table = String::new();
    assert!(!spec.nat_enabled());
}

#[test]
fn bridge_spec_follows_the_cluster_configuration() {
    let spec = BridgeSpec::from_config(&config()).expect("valid network");
    assert_eq!(spec.name, "k8sbr0");
    assert_eq!(spec.gateway, Ipv4Addr::new(192, 168, 124, 1));
    assert_eq!(spec.gateway_cidr(), "192.168.124.1/24");
    assert_eq!(spec.wan_interface.as_deref(), Some("enp8s0"));

    let mut broken = config();
    broken.cidr = "not-a-cidr".to_string();
    let error = BridgeSpec::from_config(&broken).expect_err("bad cidr");
    assert!(error.to_string().contains("is not an IPv4 CIDR"), "{error}");

    let mut outside = config();
    outside.gateway = Ipv4Addr::new(10, 0, 0, 1);
    let error = BridgeSpec::from_config(&outside).expect_err("gateway outside");
    assert!(error.to_string().contains("is outside"), "{error}");
}

#[test]
fn default_route_names_the_wan_interface() {
    assert_eq!(
        parse_default_interface("default via 192.0.2.1 dev enp8s0 proto dhcp metric 100\n"),
        Some("enp8s0".to_string())
    );
    assert_eq!(
        parse_default_interface("default via fe80::1 dev wg1 proto ra\n    nexthop dev enp8s0\n"),
        Some("wg1".to_string())
    );
    assert_eq!(
        parse_default_interface("default via 192.0.2.1 dev wg1 metric 50\n"),
        Some("wg1".to_string())
    );
    assert_eq!(parse_default_interface(""), None);
    assert_eq!(
        parse_default_interface("192.168.1.0/24 via 192.168.1.1\n"),
        None
    );
    assert_eq!(parse_default_interface("default\n"), None);

    let runner = RecordingRunner::new().with_stdout(
        "ip",
        "default via 192.0.2.1 dev enp8s0 proto dhcp metric 100\n",
    );
    assert_eq!(discover_wan(&runner).expect("wan"), "enp8s0");
    let runner = RecordingRunner::new().with_stdout("ip", "");
    let error = discover_wan(&runner).expect_err("no default route");
    assert!(error.to_string().contains("no default route"), "{error}");
}

#[test]
fn attachments_are_read_from_sysfs_and_sorted() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), "k8sbr0", &["vnet1", "vnet0"]);
    let attachments = read_attachments("k8sbr0", directory.path()).expect("read");
    assert_eq!(attachments.bridge, "k8sbr0");
    assert_eq!(
        attachments.members,
        vec!["vnet0".to_string(), "vnet1".to_string()]
    );
    assert_eq!(attachments.source, directory.path().join("k8sbr0/brif"));
    assert!(!attachments.is_empty());

    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    assert!(bridge.exists());
    let runner = RecordingRunner::new();
    assert_eq!(
        bridge.attachments_with(&runner).expect("attachments"),
        attachments
    );
    assert!(
        runner.argv().is_empty(),
        "sysfs answers without touching the network stack"
    );
}

#[test]
fn attachments_fall_back_to_ip_outside_sysfs() {
    // `/sys/class/net` is not namespaced, so a bridge created in a user
    // namespace has no sysfs entry; the members are then read from `ip`.
    let directory = tempfile::tempdir().expect("temp dir");
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let listing = "6: v1@v0: <BROADCAST,MULTICAST,M-DOWN> mtu 1500 master k8sbr0 state disabled\n\
                   5: v0@v1: <BROADCAST,MULTICAST,M-DOWN> mtu 1500 master k8sbr0 state disabled\n";
    let runner = RecordingRunner::new().with_stdout("ip", listing);
    let attachments = bridge.attachments_with(&runner).expect("attachments");
    assert_eq!(
        attachments.members,
        vec!["v0".to_string(), "v1".to_string()]
    );
    assert_eq!(
        attachments.source,
        Path::new("ip link show master k8sbr0"),
        "the source names the fallback"
    );
    assert!(!attachments.is_empty());
    assert_eq!(
        runner.argv_of("ip")[0],
        vec!["link", "show", "master", "k8sbr0"]
    );

    let empty = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new().with_stdout("ip", "");
    assert!(empty.attachments_with(&runner).expect("none").is_empty());

    // An absent bridge makes `ip` fail; that is "no members", not an error.
    let absent = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new().failing(
        "ip",
        "Error: argument \"k8sbr0\" is wrong: Device does not exist",
    );
    let attachments = absent.attachments_with(&runner).expect("absent bridge");
    assert!(attachments.is_empty());
    assert!(!attachments.directory_exists);
}

#[test]
fn missing_bridge_has_no_attachments() {
    let directory = tempfile::tempdir().expect("temp dir");
    let attachments = read_attachments("k8sbr0", directory.path()).expect("read");
    assert!(attachments.is_empty());
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    assert!(!bridge.exists());
}

#[test]
fn teardown_refuses_while_interfaces_are_attached() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), "k8sbr0", &["vnet0", "vnet1"]);
    let attachments = read_attachments("k8sbr0", directory.path()).expect("read");
    let error = require_detachable(&attachments).expect_err("refusal");
    assert!(error
        .to_string()
        .contains("still has 2 attached interface(s)"));
    assert!(error.to_string().contains("vnet0, vnet1"));
    assert!(error.to_string().contains("--force"));
    require_detachable(&BridgeAttachments {
        bridge: "k8sbr0".to_string(),
        members: Vec::new(),
        source: attachments.source.clone(),
        directory_exists: true,
    })
    .expect("an empty bridge is detachable");
}

#[test]
fn ensure_creates_then_reuses_the_bridge() {
    let directory = tempfile::tempdir().expect("temp dir");
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new();
    let state = bridge.ensure(&runner, false).expect("first setup");
    assert_eq!(state, BridgeState::Created);
    // The first invocation probes for members through `ip`, since there is no
    // sysfs entry for the bridge yet.
    let ip = runner.argv_of("ip");
    assert_eq!(ip[0], vec!["link", "show", "master", "k8sbr0"], "{ip:?}");
    assert_eq!(
        ip[1],
        vec!["link", "add", "k8sbr0", "type", "bridge"],
        "{ip:?}"
    );
    assert_eq!(ip[2], vec!["link", "set", "k8sbr0", "up"], "{ip:?}");
    assert_eq!(
        ip[3],
        vec!["addr", "add", "192.168.124.1/24", "dev", "k8sbr0"],
        "{ip:?}"
    );
    assert_eq!(ip.len(), 4, "{ip:?}");

    // A second run finds the link present and does not recreate it.
    fs::create_dir_all(directory.path().join("k8sbr0")).expect("bridge directory");
    let runner = RecordingRunner::new();
    let state = bridge.ensure(&runner, false).expect("second setup");
    assert_eq!(state, BridgeState::Reconciled);
    let ip = runner.argv_of("ip");
    assert_eq!(ip[0], vec!["link", "set", "k8sbr0", "up"], "{ip:?}");
    assert_eq!(
        ip[1],
        vec!["addr", "add", "192.168.124.1/24", "dev", "k8sbr0"],
        "{ip:?}"
    );
    assert_eq!(ip.len(), 2, "the link is not recreated: {ip:?}");
}

#[test]
fn ensure_installs_the_nat_table_and_rule() {
    let directory = tempfile::tempdir().expect("temp dir");
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new().failing_first("nft", "Error: No such file or directory");
    bridge.ensure(&runner, false).expect("setup");
    let nft = runner.argv_of("nft");
    assert_eq!(
        nft[0],
        vec!["list", "table", "inet", "k8slab"],
        "the table is probed first: {nft:?}"
    );
    assert_eq!(
        nft[1],
        vec![
            "add",
            "table",
            "inet",
            "k8slab",
            ";",
            "add",
            "chain",
            "inet",
            "k8slab",
            "postrouting",
            "{",
            "type",
            "nat",
            "hook",
            "postrouting",
            "priority",
            "100",
            ";",
            "}",
        ],
        "{nft:?}"
    );
    assert_eq!(
        nft[2],
        vec![
            "add",
            "rule",
            "inet",
            "k8slab",
            "postrouting",
            "ip",
            "saddr",
            "192.168.124.0/24",
            "oifname",
            "enp8s0",
            "masquerade",
        ],
        "{nft:?}"
    );
    assert_eq!(nft.len(), 3, "{nft:?}");
}

#[test]
fn ensure_skips_table_creation_when_it_exists() {
    let directory = tempfile::tempdir().expect("temp dir");
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    // `nft list table` succeeding means the table is already loaded.
    let runner = RecordingRunner::new().with_stdout("nft", "table inet k8slab {\n}\n");
    bridge.ensure(&runner, false).expect("setup");
    let nft = runner.argv_of("nft");
    assert_eq!(nft.len(), 2, "{nft:?}");
    assert_eq!(nft[0], vec!["list", "table", "inet", "k8slab"]);
    assert_eq!(nft[1][0], "add");
    assert_eq!(nft[1][1], "rule");
}

#[test]
fn ensure_discovers_the_wan_interface_when_unset() {
    let directory = tempfile::tempdir().expect("temp dir");
    let mut spec = spec();
    spec.wan_interface = None;
    let bridge = Bridge::new(spec).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new()
        .with_stdout("ip", "default via 192.0.2.1 dev wg1 proto static\n")
        .with_stdout("nft", "table inet k8slab {}");
    bridge.ensure(&runner, false).expect("setup");
    let rule = runner
        .argv_of("nft")
        .into_iter()
        .find(|argv| argv.first().map(String::as_str) == Some("add"))
        .expect("rule");
    assert!(rule.contains(&"wg1".to_string()), "{rule:?}");
}

#[test]
fn ensure_tolerates_an_already_assigned_address() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), "k8sbr0", &[]);
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner =
        RecordingRunner::new().failing_address("ip", "addr", "RTNETLINK answers: File exists");
    let state = bridge.ensure(&runner, false).expect("reconcile");
    assert_eq!(state, BridgeState::Present);
    assert_eq!(
        runner.argv_of("ip")[0],
        vec!["link", "set", "k8sbr0", "up"],
        "an existing link is brought up, not recreated"
    );
}

#[test]
fn ensure_recreates_the_bridge_when_forced() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), "k8sbr0", &[]);
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new().with_stdout("nft", "table inet k8slab {}");
    let state = bridge.ensure(&runner, true).expect("forced setup");
    assert_eq!(state, BridgeState::Reconciled);
    let ip = runner.argv_of("ip");
    assert_eq!(
        ip[0],
        vec!["link", "delete", "k8sbr0", "type", "bridge"],
        "{ip:?}"
    );
    assert_eq!(
        ip[1],
        vec!["link", "add", "k8sbr0", "type", "bridge"],
        "{ip:?}"
    );
    assert_eq!(ip[2], vec!["link", "set", "k8sbr0", "up"], "{ip:?}");
}

#[test]
fn remove_deletes_the_table_and_the_link() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), "k8sbr0", &[]);
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new();
    bridge.remove(&runner).expect("removal");
    assert_eq!(
        runner.argv_of("nft"),
        vec![vec!["delete", "table", "inet", "k8slab"]]
    );
    assert_eq!(
        runner.argv_of("ip"),
        vec![vec!["link", "delete", "k8sbr0", "type", "bridge"]]
    );
}

#[test]
fn remove_of_a_missing_bridge_succeeds() {
    let directory = tempfile::tempdir().expect("temp dir");
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new().failing("ip", "Cannot find device \"k8sbr0\"");
    bridge.remove(&runner).expect("already removed");
    assert_eq!(
        runner.argv_of("ip"),
        vec![vec!["link", "delete", "k8sbr0", "type", "bridge"]],
        "deletion is attempted even when sysfs cannot see the bridge"
    );
}

#[test]
fn remove_tolerates_a_table_that_cannot_be_inspected() {
    // Running unprivileged, `nft delete table` fails with EPERM rather than
    // ENOENT; teardown must still succeed because the end state is reached.
    let directory = tempfile::tempdir().expect("temp dir");
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new().failing(
        "nft",
        "netlink: Error: cache initialization failed: Operation not permitted",
    );
    bridge
        .remove(&runner)
        .expect("an unprivileged teardown succeeds");
    assert!(table_already_absent("No such file or directory"));
    assert!(table_already_absent("Operation not permitted"));
    assert!(!table_already_absent("syntax error, unexpected newline"));
}

#[test]
fn status_reports_bridge_membership_and_nat() {
    let directory = tempfile::tempdir().expect("temp dir");
    sysfs(directory.path(), "k8sbr0", &["vnet0"]);
    let bridge = Bridge::new(spec()).with_sys_class_net(directory.path());
    let runner = RecordingRunner::new().with_stdout("nft", "table inet k8slab {}");
    let status = bridge.status(&runner).expect("status");
    assert_eq!(status.bridge, "k8sbr0");
    assert!(status.present);
    assert_eq!(status.gateway, "192.168.124.1/24");
    assert_eq!(status.members, vec!["vnet0".to_string()]);
    assert!(status.nat);

    let runner = RecordingRunner::new().failing("nft", "No such file or directory");
    assert!(!bridge.status(&runner).expect("status").nat);
}
