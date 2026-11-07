//! Diagnosis of a stalled bring-up: it reports, it never guesses.

use super::*;

const STALLED: &str = "\
38m   Warning   FailedClusterPKI          hypervisorcontrolplane/k8labs-qjwt6   failed to ensure cluster PKI Secret: ensure control-plane network \"k8labs-6m75n\": rpc error: code = Internal desc = ensure network: internal: dial \"/run/user/1000/k8snet/control.sock\": dial unix /run/user/1000/k8snet/control.sock: connect: connection refused
36m   Warning   AddressNotFound           hypervisorconfig/k8labs-md-0-abc      Cluster \"k8labs\" has no control-plane machine with an internal IP
";

#[test]
fn test_diagnose_recognises_the_unreachable_network() {
    let diagnosis = classify_events(STALLED);
    assert!(diagnosis.network_unreachable);
    assert!(diagnosis.kubeconfig_missing);
    assert!(diagnosis.stalled());
    let rendered = diagnosis.render("kind-k8labs-mgmt");
    assert!(
        rendered
            .iter()
            .any(|line| line.contains("k8labs network setup")),
        "{rendered:?}"
    );
    assert!(
        rendered.iter().any(|line| line.contains(LOOPBACK_SCRIPT)),
        "{rendered:?}"
    );
}

#[test]
fn test_diagnose_is_quiet_on_a_healthy_cluster() {
    let healthy = "5m   Normal   TopologyCreate   cluster/k8labs   Created MachineDeployment \"default/k8labs-md-0\"\n";
    let diagnosis = classify_events(healthy);
    assert!(!diagnosis.stalled());
    assert!(diagnosis.render("kind-k8labs-mgmt").is_empty());
}

#[test]
fn test_diagnose_only_flags_the_known_affected_provider() {
    let lock = LockFile::load(
        &std::path::Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml"),
    )
    .expect("the repository lock parses");
    assert_eq!(
        lock.cluster_api_hypervisor.version, KNOWN_AFFECTED_PROVIDER,
        "the workaround is documented for this pinned provider"
    );
    assert!(ClusterManager::provider_needs_loopback_workaround(&lock));
}

#[test]
fn test_diagnose_finds_the_committed_script() {
    let root = std::path::Path::new(env!("CARGO_MANIFEST_DIR"))
        .parent()
        .expect("repository root");
    assert!(
        script_exists(&root.join(LOOPBACK_SCRIPT)),
        "the committed workaround script must exist"
    );
}

#[test]
fn test_diagnose_events_spec_reads_the_namespace() {
    let spec = events_spec(
        std::path::Path::new("kubectl"),
        "kind-k8labs-mgmt",
        "default",
    );
    assert_eq!(
        spec.argv(),
        vec![
            "kubectl",
            "--context",
            "kind-k8labs-mgmt",
            "-n",
            "default",
            "get",
            "events",
            "--sort-by=.lastTimestamp",
        ]
    );
}

#[test]
fn test_diagnose_reads_the_events_and_the_kubeconfig_secret() {
    use crate::cluster::{ClusterPaths, RecordingRunner};
    let directory = tempfile::tempdir().expect("temp dir");
    let config = crate::config::Config::from_yaml_str(
        "\
schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
",
    )
    .expect("configuration");
    let paths = ClusterPaths {
        config_dir: directory.path().to_path_buf(),
        kind_config: directory.path().join("kind.yaml"),
        lock_file: directory.path().join("versions.lock.yaml"),
        cache_root: directory.path().join("cache"),
        manifest: directory.path().join("capi/cluster.yaml"),
        addons_dir: directory.path().join("capi/addons"),
        addon_output: PathBuf::from("build/capi-addons"),
        require_manifest_cluster_name: false,
        workload_kubeconfig: None,
        agent_root: directory.path().join("agent"),
        snapshot_root: directory.path().join("snapshots"),
        lock_dir: directory.path().join("locks"),
        network: crate::config::NetworkConfig::default(),
        base_image: directory.path().join("build/base.qcow2"),
        firmware: directory.path().join("build/CLOUDHV.fd"),
    };
    let manager = ClusterManager::new(config, "k8labs", paths).expect("manager");
    let runner = RecordingRunner::new()
        .with_stdout("get events", STALLED)
        .failing("get secret k8labs-kubeconfig", "not found");
    let diagnosis = manager.diagnose(&runner).expect("diagnosed");
    assert!(diagnosis.network_unreachable);
    assert!(diagnosis.kubeconfig_missing);
    assert!(runner
        .commands()
        .iter()
        .any(|command| command.contains("get events")));
}

#[test]
fn test_diagnose_blames_the_host_route_only_when_the_node_answers() {
    let from_host_routed_away = classify_failure(
        "`kubectl ... get --raw /healthz` failed with exit code 1",
        true,
        "https://10.89.0.46:6443",
    );
    assert!(from_host_routed_away.host_route());
    let rendered = from_host_routed_away.render();
    assert!(
        rendered.iter().any(|line| line.contains("ip route get")),
        "{rendered:?}"
    );
    assert!(
        rendered
            .iter()
            .any(|line| line.contains("KUBECONFIG=/etc/kubernetes/super-admin.conf")),
        "{rendered:?}"
    );
    let down = classify_failure("connection refused", false, "https://10.89.0.46:6443");
    assert!(!down.host_route());
    assert!(ApiProbe::Reachable.render().is_empty());
}

#[test]
fn test_diagnose_recognises_a_stale_port_owner() {
    let events =
        "E1103 00:17:38  \"Reconciler error\" err=\"agent ensure port \\\"k8labs-9jr4x-0\\\": \
                  host-agent operation conflict: rpc error: code = Aborted desc = host-agent \
                  operation conflict: port \\\"k8labs-9jr4x-0\\\" is owned by \
                  \\\"227ee677-ee4e-47af-9ba1-8e1545926a54\\\"\"";
    let diagnosis = classify_events(events);
    assert!(diagnosis.port_conflict);
    assert!(diagnosis.stalled());
    let rendered = diagnosis.render("kind-k8labs-mgmt");
    assert!(
        rendered.iter().any(|line| line.contains("capi_name")),
        "{rendered:?}"
    );
}
