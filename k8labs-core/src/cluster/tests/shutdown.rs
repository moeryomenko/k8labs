//! `cluster shutdown`: the confirmation gate and the snapshot deletion.

use std::path::Path;

use crate::cluster::{ClusterManager, ClusterPaths, RecordingRunner};

fn manager(directory: &Path) -> ClusterManager {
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
        config_dir: directory.to_path_buf(),
        kind_config: directory.join("kind.yaml"),
        lock_file: directory.join("versions.lock.yaml"),
        cache_root: directory.join("cache"),
        manifest: directory.join("capi/cluster.yaml"),
        addons_dir: directory.join("capi/addons"),
        addon_output: std::path::PathBuf::from("build/capi-addons"),
        require_manifest_cluster_name: false,
        workload_kubeconfig: None,
        agent_root: directory.join("agent"),
        snapshot_root: directory.join("snapshots"),
        lock_dir: directory.join("locks"),
        network: crate::config::NetworkConfig::default(),
        base_image: directory.join("build/base.qcow2"),
        firmware: directory.join("build/CLOUDHV.fd"),
    };
    ClusterManager::new(config, "k8labs", paths).expect("manager")
}

fn publish(manager: &ClusterManager, ids: &[&str]) {
    let store = manager.snapshots().expect("store");
    let layout = store.ensure_layout().expect("layout");
    for id in ids {
        std::fs::create_dir_all(layout.snapshot_dir(id)).expect("snapshot");
    }
    std::os::unix::fs::symlink(
        std::path::Path::new("snapshots").join(ids[ids.len() - 1]),
        &layout.current,
    )
    .expect("current");
}

#[test]
fn test_shutdown_without_confirmation_changes_nothing() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    publish(&manager, &["2026-11-02T00-00-00Z"]);
    let runner = RecordingRunner::new();
    let report = manager
        .shutdown_answering(&runner, false, |_| false)
        .expect("refused");
    assert!(!report.confirmed);
    assert!(runner.commands().is_empty(), "no command may run");
    assert_eq!(report.snapshots, vec!["2026-11-02T00-00-00Z".to_string()]);
    assert!(manager
        .snapshots()
        .expect("store")
        .exists("2026-11-02T00-00-00Z"));
}

#[test]
fn test_shutdown_asks_before_it_inspects_anything() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    publish(&manager, &["2026-11-02T00-00-00Z"]);
    let mut asked = None;
    let report = manager
        .shutdown_answering(&RecordingRunner::new(), false, |ids| {
            asked = Some(ids.to_vec());
            false
        })
        .expect("refused");
    assert_eq!(asked, Some(vec!["2026-11-02T00-00-00Z".to_string()]));
    assert!(!report.confirmed);
}

#[test]
fn test_shutdown_confirmed_deletes_every_snapshot() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    publish(&manager, &["2026-11-01T00-00-00Z", "2026-11-02T00-00-00Z"]);
    let store = manager.snapshots().expect("store");
    let layout = store.layout();
    let report = manager
        .shutdown_answering(&RecordingRunner::new(), true, |_| false)
        .expect("shut down");
    assert!(report.confirmed);
    assert!(!report.kind_deleted);
    // `remove_all` reports the removed ids in ascending order.
    assert_eq!(
        report.snapshots,
        vec![
            "2026-11-01T00-00-00Z".to_string(),
            "2026-11-02T00-00-00Z".to_string()
        ]
    );
    assert!(store.ids().expect("ids").is_empty());
    assert!(!layout.current.exists());
    assert!(report
        .steps
        .iter()
        .any(|step| step.contains("2 snapshot(s)")));
}

#[test]
fn test_shutdown_deletes_the_kind_cluster_it_finds() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    publish(&manager, &["2026-11-02T00-00-00Z"]);
    std::fs::write(directory.path().join("lock.yaml"), "x").expect("file");
    let runner = RecordingRunner::new()
        .with_stdout("get clusters", "k8labs-mgmt\n")
        .failing("get cluster.cluster.x-k8s.io", "not found");
    let report = manager
        .shutdown_answering(&runner, true, |_| false)
        .expect("shut down");
    assert!(report.kind_deleted);
    let commands = runner.commands();
    assert_eq!(commands[0], "kind get clusters");
    assert!(
        commands.contains(&"kind delete cluster --name k8labs-mgmt".to_string()),
        "{commands:?}"
    );
}

#[test]
fn test_shutdown_snapshot_ids_are_newest_first() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    publish(&manager, &["2026-11-01T00-00-00Z", "2026-11-02T00-00-00Z"]);
    assert_eq!(
        manager.snapshot_ids().expect("ids"),
        vec![
            "2026-11-02T00-00-00Z".to_string(),
            "2026-11-01T00-00-00Z".to_string()
        ]
    );
}
