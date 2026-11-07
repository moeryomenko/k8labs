//! The restore path: the pod reschedule, the snapshot tooling, and the
//! arrangement `cluster up` makes.

use super::*;

use crate::cluster::{ClusterManager, ClusterPaths, RecordingRunner};

fn config() -> crate::config::Config {
    crate::config::Config::from_yaml_str(
        "\
schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubeconfig: build/kubeconfig
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
",
    )
    .expect("configuration")
}

fn manager(directory: &Path) -> ClusterManager {
    let paths = ClusterPaths {
        config_dir: directory.to_path_buf(),
        kind_config: directory.join("kind.yaml"),
        lock_file: directory.join("versions.lock.yaml"),
        cache_root: directory.join("cache"),
        manifest: directory.join("capi/cluster.yaml"),
        addons_dir: directory.join("capi/addons"),
        addon_output: std::path::PathBuf::from("build/capi-addons"),
        require_manifest_cluster_name: false,
        workload_kubeconfig: Some(directory.join("build/kubeconfig")),
        agent_root: directory.join("agent"),
        snapshot_root: directory.join("snapshots"),
        lock_dir: directory.join("locks"),
        network: crate::config::NetworkConfig::default(),
        base_image: directory.join("build/base.qcow2"),
        firmware: directory.join("build/CLOUDHV.fd"),
    };
    ClusterManager::new(config(), "k8labs", paths).expect("manager")
}

#[test]
fn test_restore_reschedules_the_pods_created_before_it() {
    let deletions = reschedule_argv("kind-k8labs-mgmt");
    assert_eq!(deletions.len(), 3);
    assert_eq!(
        deletions[0],
        vec![
            "--context",
            "kind-k8labs-mgmt",
            "-n",
            "kube-system",
            "delete",
            "pod",
            "-l",
            "k8s-app=kube-dns",
            "--ignore-not-found",
            "--force",
            "--grace-period=0",
            "--wait=false",
        ]
    );
    assert_eq!(
        deletions[1],
        vec![
            "--context",
            "kind-k8labs-mgmt",
            "-n",
            "kube-system",
            "delete",
            "pod",
            "-l",
            "k8s-app=kindnet",
            "--ignore-not-found",
            "--force",
            "--grace-period=0",
            "--wait=false",
        ]
    );
    assert_eq!(
        deletions[2],
        vec![
            "--context",
            "kind-k8labs-mgmt",
            "-n",
            "local-path-storage",
            "delete",
            "pod",
            "--all",
            "--ignore-not-found",
            "--force",
            "--grace-period=0",
            "--wait=false",
        ]
    );
}

#[test]
fn test_restore_refuses_a_missing_snapshot() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let error = manager
        .restore(&RecordingRunner::new(), "2026-11-02T21-12-29Z")
        .expect_err("no snapshot");
    assert!(
        error.report().contains("does not exist"),
        "{}",
        error.report()
    );
    assert!(
        error.report().contains("snapshot list"),
        "{}",
        error.report()
    );
}

#[test]
fn test_restore_refuses_a_snapshot_without_the_pki_archive() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let snapshots = manager.snapshots().expect("store");
    let id = "2026-11-02T21-12-29Z";
    let snapshot = snapshots.layout().snapshot_dir(id);
    std::fs::create_dir_all(&snapshot).expect("snapshot directory");
    for name in [
        "etcd.db",
        "kind-config.yaml",
        "capi-state.yaml",
        "journal.json",
    ] {
        std::fs::write(snapshot.join(name), "x").expect("input");
    }
    let mut metadata = crate::snapshot::SnapshotMetadata {
        schema_version: crate::snapshot::SNAPSHOT_SCHEMA_VERSION,
        id: id.to_string(),
        cluster: "k8labs".to_string(),
        kind_cluster: "k8labs-mgmt".to_string(),
        created_at: 1_700_000_000,
        status: crate::snapshot::SnapshotStatus::Complete,
        tool_version: "0.1.0".to_string(),
        paths: crate::snapshot::MetadataPaths::default(),
        etcd: crate::snapshot::EtcdSnapshot {
            file: "etcd.db".to_string(),
            member: "k8labs-mgmt-control-plane".to_string(),
            peer_url: "https://10.89.0.3:2380".to_string(),
            endpoint: "https://127.0.0.1:2379".to_string(),
            revision: 1,
            keys: 1,
            size: 1,
            server_version: "3.7.0".to_string(),
        },
        kind: crate::snapshot::KindClusterIdentity {
            name: "k8labs-mgmt".to_string(),
            node: "k8labs-mgmt-control-plane".to_string(),
            config_file: "kind-config.yaml".to_string(),
            config_sha256: "0".repeat(64),
        },
        kind_pki: None,
        restore_path: crate::snapshot::RestorePathMode::Etcd,
        files: Vec::new(),
        vm_disks: Vec::new(),
        dependencies: Vec::new(),
        restores: Vec::new(),
        note: None,
    };
    for name in [
        "etcd.db",
        "kind-config.yaml",
        "capi-state.yaml",
        "journal.json",
    ] {
        metadata
            .files
            .push(crate::snapshot::SnapshotFile::record(&snapshot, name).expect("recorded"));
    }
    metadata.write(&snapshot).expect("metadata");
    let error = manager
        .restore(&RecordingRunner::new(), id)
        .expect_err("no PKI archive");
    assert!(
        error.report().contains("kind-pki.tar"),
        "{}",
        error.report()
    );
}

#[test]
fn test_restore_installs_the_kind_context_against_the_archived_ca() {
    let directory = tempfile::tempdir().expect("temp dir");
    let restored = directory.path().join("restored.yaml");
    std::fs::write(
        &restored,
        "\
apiVersion: v1
kind: Config
clusters:
- cluster:
    certificate-authority-data: QVJDSElWRUQ=
    server: https://10.89.0.46:6443
  name: k8labs-mgmt
",
    )
    .expect("restored kubeconfig");
    let authority = crate::cluster::workload::kubeconfig_authority(&restored).expect("authority");
    assert_eq!(authority.certificate_authority_data, "QVJDSElWRUQ=");
    // A host file with another operator context that must survive, and a
    // `kind-` context whose CA the recreated cluster minted.
    let host = directory.path().join("kubeconfig");
    std::fs::write(
        &host,
        "\
apiVersion: v1
kind: Config
clusters:
- cluster:
    server: https://elsewhere:6443
  name: elsewhere
- cluster:
    certificate-authority-data: UkVBQ1JFQVRFRA==
    server: https://127.0.0.1:46607
  name: kind-k8labs-mgmt
users:
- name: elsewhere-user
  user:
    token: abc
- name: kind-k8labs-mgmt
  user:
    client-certificate-data: Q0VSVA==
    client-key-data: S0VZ
contexts:
- context:
    cluster: elsewhere
    user: elsewhere-user
  name: elsewhere
- context:
    cluster: kind-k8labs-mgmt
    user: kind-k8labs-mgmt
  name: kind-k8labs-mgmt
current-context: elsewhere
",
    )
    .expect("host kubeconfig");
    crate::cluster::workload::install_kind_context(
        &host,
        &authority,
        "kind-k8labs-mgmt",
        Some("https://127.0.0.1:46607".to_string()),
    )
    .expect("installed");
    let document: serde_yaml::Value =
        serde_yaml::from_str(&std::fs::read_to_string(&host).expect("read")).expect("YAML");
    assert_eq!(
        document
            .get("current-context")
            .and_then(serde_yaml::Value::as_str),
        Some("kind-k8labs-mgmt")
    );
    let cluster = |name: &str| {
        document
            .get("clusters")
            .and_then(serde_yaml::Value::as_sequence)
            .and_then(|clusters| {
                clusters.iter().find(|cluster| {
                    cluster.get("name").and_then(serde_yaml::Value::as_str) == Some(name)
                })
            })
            .cloned()
    };
    assert!(cluster("elsewhere").is_some(), "other contexts survive");
    let kind = cluster("kind-k8labs-mgmt").expect("the kind context");
    assert_eq!(
        kind.get("cluster")
            .and_then(|cluster| cluster.get("certificate-authority-data"))
            .and_then(serde_yaml::Value::as_str),
        Some("QVJDSElWRUQ="),
        "the context trusts the archived CA, not the recreated one"
    );
    assert_eq!(
        kind.get("cluster")
            .and_then(|cluster| cluster.get("server"))
            .and_then(serde_yaml::Value::as_str),
        Some("https://127.0.0.1:46607"),
        "the published loopback port is kept"
    );
}
