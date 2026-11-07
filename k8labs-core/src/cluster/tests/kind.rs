//! Kind creation, discovery, and health.

use super::*;

use crate::cluster::RecordingRunner;

/// Every recorded invocation as `program` followed by its arguments.
fn args(runner: &RecordingRunner) -> Vec<String> {
    runner
        .argv()
        .into_iter()
        .map(|argv| argv.join(" "))
        .collect()
}

fn tools() -> ClusterTools {
    ClusterTools {
        kind: std::path::PathBuf::from("/usr/bin/kind"),
        kubectl: std::path::PathBuf::from("/usr/bin/kubectl"),
        podman: std::path::PathBuf::from("/usr/bin/podman"),
        tar: std::path::PathBuf::from("tar"),
        management: "k8labs-mgmt".to_string(),
        context: "kind-k8labs-mgmt".to_string(),
        timeout: std::time::Duration::from_secs(600),
        kind_ready: std::time::Duration::from_secs(300),
        capi_ready: std::time::Duration::from_secs(300),
        cluster_ready: std::time::Duration::from_secs(1_800),
        nodes_ready: std::time::Duration::from_secs(600),
    }
}

#[test]
fn test_kind_listing_detects_the_management_cluster() {
    assert!(listing_contains("k8labs-mgmt\n", "k8labs-mgmt"));
    assert!(listing_contains("  k8labs-mgmt  \nother\n", "k8labs-mgmt"));
    assert!(!listing_contains("k8labs-mgmt-2\n", "k8labs-mgmt"));
    assert!(!listing_contains("", "k8labs-mgmt"));
}

#[test]
fn test_kind_node_discovery_uses_the_listed_container() {
    // The Podman provider names the container after the Pod IP, so the listing
    // is authoritative and the conventional name is never assumed.
    assert_eq!(
        first_node("10.89.0.7\n", "k8labs-mgmt").expect("node"),
        "10.89.0.7"
    );
    assert_eq!(count_nodes("a\n\nb\n"), 2);
    let error = first_node("\n", "k8labs-mgmt").expect_err("no node");
    assert!(
        error.report().contains("reports no node containers"),
        "{}",
        error.report()
    );
}

#[test]
fn test_kind_create_skips_an_existing_cluster_and_lists_the_nodes() {
    let runner = RecordingRunner::new()
        .with_stdout("get clusters", "k8labs-mgmt\n")
        .with_stdout("get nodes", "k8labs-mgmt-control-plane\n");
    let report = create(
        &runner,
        &tools(),
        &KindCreate {
            name: "k8labs-mgmt".to_string(),
            config: std::path::PathBuf::from("kind.yaml"),
        },
    )
    .expect("created");
    assert!(report.reused);
    assert_eq!(report.nodes, vec!["k8labs-mgmt-control-plane".to_string()]);
    let commands = args(&runner);
    assert!(
        !commands
            .iter()
            .any(|command| command.contains("create cluster")),
        "an existing cluster is never recreated: {commands:?}"
    );
    assert_eq!(commands[0], "/usr/bin/kind get clusters");
    assert_eq!(commands[1], "/usr/bin/kind get nodes --name k8labs-mgmt");
}

#[test]
fn test_kind_create_runs_from_the_configured_file() {
    let runner = RecordingRunner::new()
        .with_stdout("get clusters", "other\n")
        .with_stdout("get nodes", "k8labs-mgmt-control-plane\n");
    let report = create(
        &runner,
        &tools(),
        &KindCreate {
            name: "k8labs-mgmt".to_string(),
            config: std::path::PathBuf::from("/repo/kind.yaml"),
        },
    )
    .expect("created");
    assert!(!report.reused);
    assert_eq!(
        args(&runner)[1],
        "/usr/bin/kind create cluster --name k8labs-mgmt --config /repo/kind.yaml"
    );
}

#[test]
fn test_kind_create_refuses_a_cluster_with_no_node() {
    let runner = RecordingRunner::new();
    let error = create(
        &runner,
        &tools(),
        &KindCreate {
            name: "k8labs-mgmt".to_string(),
            config: std::path::PathBuf::from("kind.yaml"),
        },
    )
    .expect_err("no node");
    assert!(
        error.report().contains("no node containers"),
        "{}",
        error.report()
    );
}

#[test]
fn test_kind_cluster_exists_treats_a_failed_listing_as_absent() {
    let runner = RecordingRunner::new().failing("get clusters", "no provider configured");
    assert!(!cluster_exists(&runner, &tools()).expect("absent"));
    let runner = RecordingRunner::new().with_stdout("get clusters", "k8labs-mgmt\n");
    assert!(cluster_exists(&runner, &tools()).expect("present"));
}

#[test]
fn test_kind_export_and_wait_export_the_kubeconfig_first() {
    let runner = RecordingRunner::new().with_stdout(
        "wait --for=condition=Ready",
        "node/k8labs-mgmt-control-plane condition met",
    );
    let ready = export_and_wait(&runner, &tools())
        .expect("waits")
        .expect("output");
    assert!(ready.contains("condition met"));
    let commands = args(&runner);
    assert_eq!(
        commands[0],
        "/usr/bin/kind export kubeconfig --name k8labs-mgmt"
    );
    assert!(
        commands[1].contains("/usr/bin/kubectl --context kind-k8labs-mgmt wait --for=condition=Ready node --all --timeout 300s"),
        "{commands:?}"
    );
}

#[test]
fn test_kind_export_and_wait_names_the_timeout_when_the_node_never_greets() {
    let runner =
        RecordingRunner::new().failing("wait --for=condition=Ready", "deployment not ready");
    let error = export_and_wait(&runner, &tools()).expect_err("not ready");
    assert!(
        error.report().contains("did not report Ready within 300s"),
        "{}",
        error.report()
    );
}

#[test]
fn test_kind_delete_uses_the_configured_program() {
    let runner = RecordingRunner::new();
    delete(&runner, &tools()).expect("deleted");
    assert_eq!(
        args(&runner),
        vec!["/usr/bin/kind delete cluster --name k8labs-mgmt"]
    );
}

#[test]
fn test_kind_api_reachability_reads_cluster_info() {
    let runner = RecordingRunner::new().with_stdout("cluster-info", "Kubernetes control plane");
    assert!(api_reachable(&runner, &tools()).expect("reachable"));
    let runner = RecordingRunner::new().failing("cluster-info", "connection refused");
    assert!(!api_reachable(&runner, &tools()).expect("unreachable"));
}

#[test]
fn test_kind_node_name_reads_the_listing() {
    let runner = RecordingRunner::new().with_stdout("get nodes", "10.89.0.7\n");
    assert_eq!(node_name(&runner, &tools()).expect("node"), "10.89.0.7");
}

#[test]
fn test_kind_published_address_splits_the_podman_port_line() {
    assert_eq!(
        parse_published("127.0.0.1:46607").as_deref(),
        Some("https://127.0.0.1:46607")
    );
    assert_eq!(
        parse_published("[::1]:46607").as_deref(),
        Some("https://::1:46607")
    );
    assert_eq!(parse_published(""), None);
    assert_eq!(parse_published("127.0.0.1:notaport"), None);
    let runner = RecordingRunner::new().with_stdout("port", "127.0.0.1:46607\n");
    assert_eq!(
        published_address(&runner, &tools(), "k8labs-mgmt-control-plane")
            .expect("published")
            .as_deref(),
        Some("127.0.0.1:46607")
    );
    assert_eq!(
        args(&runner)[0],
        "/usr/bin/podman port k8labs-mgmt-control-plane 6443"
    );
}
