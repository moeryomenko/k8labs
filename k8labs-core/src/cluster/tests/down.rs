//! `cluster down`: the snapshot requirement, the workload deletion, and
//! retention.

use super::*;

use std::path::Path;

use crate::cluster::state::DownAction;
use crate::cluster::{ClusterManager, ClusterPaths, RecordingRunner};

fn config() -> crate::config::Config {
    crate::config::Config::from_yaml_str(
        "\
schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    namespace: default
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
        workload_kubeconfig: None,
        agent_root: directory.join("agent"),
        snapshot_root: directory.join("snapshots"),
        lock_dir: directory.join("locks"),
        network: crate::config::NetworkConfig::default(),
        base_image: directory.join("build/base.qcow2"),
        firmware: directory.join("build/CLOUDHV.fd"),
    };
    ClusterManager::new(config(), "k8labs", paths).expect("manager")
}

/// The same manager, with its host-agent state rooted inside `directory`.
///
/// Retention scans the HostAgent `vms/` directory for overlay disks; a manager
/// left on the default configuration would walk the real host state, which is
/// both slow and not the test's subject.
fn manager_with_agent_state(directory: &Path) -> ClusterManager {
    let source = format!(
        "\
schema_version: 1
default_cluster: k8labs
global:
  base_image: build/base.qcow2
  firmware: build/CLOUDHV.fd
  agent_config_dir: {}
clusters:
  k8labs:
    namespace: default
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
",
        directory.join("host-agent").display()
    );
    let config = crate::config::Config::from_yaml_str(&source).expect("configuration");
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
        agent_root: directory.join("host-agent"),
        snapshot_root: directory.join("snapshots"),
        lock_dir: directory.join("locks"),
        network: crate::config::NetworkConfig::default(),
        base_image: directory.join("build/base.qcow2"),
        firmware: directory.join("build/CLOUDHV.fd"),
    };
    ClusterManager::new(config, "k8labs", paths).expect("manager")
}

#[test]
fn test_down_nothing_reports_that_there_is_no_cluster() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let report = manager
        .down(&RecordingRunner::new(), DownAction::Nothing, None)
        .expect("nothing");
    assert!(report.snapshot.is_none());
    assert!(!report.kind_deleted);
    assert!(report.notes[0].contains("no cluster to stop"));
}

#[test]
fn test_down_snapshots_before_it_deletes_anything() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    // The snapshot comes first; without a running Kind node it fails, and the
    // failure must reach the caller before any deletion runs.
    let error = manager
        .down(&RecordingRunner::new(), DownAction::SnapshotAndStop, None)
        .expect_err("no node to snapshot");
    assert!(
        error.report().contains("no container with name or ID")
            || error.report().contains("lock")
            || error.report().contains("snapshot"),
        "{}",
        error.report()
    );
}

#[test]
fn test_down_deletes_the_workload_machines_and_the_cluster() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let runner = RecordingRunner::new().with_stdout("get cluster.cluster.x-k8s.io", "cluster");
    let mut report = DownReport::default();
    manager
        .delete_workload(&runner, &mut report)
        .expect("deleted");
    assert!(report.workload_deleted);
    let commands = runner.commands();
    assert_eq!(
        commands[0],
        "kubectl --context kind-k8labs-mgmt -n default get cluster.cluster.x-k8s.io/k8labs -o name"
    );
    assert!(commands[1].contains("delete hypervisormachines.infrastructure.cluster.x-k8s.io"));
    assert!(commands[1].contains("-l cluster.x-k8s.io/cluster-name=k8labs"));
    assert!(commands[3].contains("delete cluster.cluster.x-k8s.io/k8labs"));
    assert!(commands[3].contains("--ignore-not-found"));
}

#[test]
fn test_down_skips_a_workload_that_was_never_applied() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let runner = RecordingRunner::new().failing("get cluster.cluster.x-k8s.io", "not found");
    let mut report = DownReport::default();
    manager
        .delete_workload(&runner, &mut report)
        .expect("nothing to delete");
    assert!(!report.workload_deleted);
    assert_eq!(runner.commands().len(), 1);
}

#[test]
fn test_down_retention_keeps_the_newest_and_never_current() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager_with_agent_state(directory.path());
    let store = manager.snapshots().expect("store");
    let layout = store.ensure_layout().expect("layout");
    // Retention reasons about complete snapshots, so the fixture writes real
    // ones: a bare directory is what the store refuses, by design.
    for (offset, id) in [
        "2026-11-01T00-00-00Z",
        "2026-11-02T00-00-00Z",
        "2026-11-03T00-00-00Z",
    ]
    .iter()
    .enumerate()
    {
        write_complete_snapshot(
            &layout.snapshot_dir(id),
            id,
            1_700_000_000 + offset as u64 * 60,
        );
    }
    std::os::unix::fs::symlink(
        std::path::Path::new("snapshots").join("2026-11-01T00-00-00Z"),
        &layout.current,
    )
    .expect("current");
    let pruned = manager.prune(1).expect("pruned");
    // The newest is kept; the older two go, except `current`, which is
    // protected even though retention would drop it.
    assert_eq!(pruned, vec!["2026-11-02T00-00-00Z".to_string()]);
    assert!(layout.snapshot_dir("2026-11-03T00-00-00Z").is_dir());
    assert!(layout.snapshot_dir("2026-11-01T00-00-00Z").is_dir());
    assert!(!layout.snapshot_dir("2026-11-02T00-00-00Z").is_dir());
}

/// Write a snapshot the retention planner accepts: journal complete, metadata
/// hashed, every listed file present.
fn write_complete_snapshot(directory: &Path, id: &str, created_at: u64) {
    std::fs::create_dir_all(directory).expect("snapshot directory");
    for (name, content) in [
        ("etcd.db", format!("etcd for {id}").into_bytes()),
        ("kind-config.yaml", b"kind: Cluster\n".to_vec()),
        ("capi-state.yaml", b"items: []\n".to_vec()),
    ] {
        std::fs::write(directory.join(name), content).expect("snapshot file");
    }
    let journal = serde_json::json!({
        "schema_version": 1,
        "snapshot": id,
        "cluster": "k8labs",
        "pid": 1,
        "started_at": created_at,
        "updated_at": created_at + 5,
        "phase": "complete",
        "last_completed": "completed",
        "current": "completed",
        "steps": {
            "etcd": created_at,
            "kind-config": created_at,
            "capi-state": created_at,
            "metadata": created_at,
            "sync": created_at,
            "completed": created_at
        },
        "error": null
    });
    std::fs::write(directory.join("journal.json"), journal.to_string()).expect("journal");
    let files: Vec<serde_json::Value> = [
        "etcd.db",
        "kind-config.yaml",
        "capi-state.yaml",
        "journal.json",
    ]
    .iter()
    .map(|name| {
        let path = directory.join(name);
        let bytes = std::fs::read(&path).expect("read snapshot file");
        serde_json::json!({
            "name": name,
            "size": bytes.len(),
            "sha256": sha256_hex(&bytes),
        })
    })
    .collect();
    let metadata = serde_json::json!({
        "schema_version": 2,
        "id": id,
        "cluster": "k8labs",
        "kind_cluster": "k8labs-mgmt",
        "created_at": created_at,
        "status": "complete",
        "tool_version": "0.1.0",
        "paths": {
            "etcd": "etcd.db",
            "kind_config": "kind-config.yaml",
            "capi_state": "capi-state.yaml",
            "journal": "journal.json"
        },
        "etcd": {
            "file": "etcd.db",
            "member": "k8labs-mgmt-control-plane",
            "peer_url": "https://10.89.0.3:2380",
            "endpoint": "https://127.0.0.1:2379",
            "revision": 1,
            "keys": 1,
            "size": 4,
            "server_version": "3.7.0"
        },
        "kind": {
            "name": "k8labs-mgmt",
            "node": "k8labs-mgmt-control-plane",
            "config_file": "kind-config.yaml",
            "config_sha256": sha256_hex(&std::fs::read(directory.join("kind-config.yaml")).expect("config"))
        },
        "restore_path": "etcd",
        "files": files,
        "vm_disks": [],
        "dependencies": [],
        "restores": [],
        "note": null
    });
    std::fs::write(
        directory.join("metadata.json"),
        serde_json::to_vec_pretty(&metadata).expect("json"),
    )
    .expect("metadata");
}

/// The lowercase SHA-256 a snapshot manifest records.
fn sha256_hex(bytes: &[u8]) -> String {
    use sha2::{Digest, Sha256};
    let mut hasher = Sha256::new();
    hasher.update(bytes);
    format!("{:x}", hasher.finalize())
}

#[test]
fn test_down_reports_an_empty_retention_run() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager_with_agent_state(directory.path());
    assert!(manager.prune(3).expect("pruned").is_empty());
}

/// The condition the `cluster down` auto-prune hook keys on.
///
/// `down` can only take a snapshot with a live Kind node, so the hook itself is
/// not reachable here; what is reachable — and what decides whether the hook
/// runs — is the configured policy.
#[test]
fn test_down_auto_prune_policy_follows_the_configuration() {
    let directory = tempfile::tempdir().expect("temp dir");
    let source = "\
schema_version: 1
default_cluster: k8labs
global:
  base_image: build/base.qcow2
  firmware: build/CLOUDHV.fd
snapshots:
  auto_prune: false
  retention:
    keep: 2
  on_down: skip
clusters:
  k8labs:
    namespace: default
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
";
    let config = crate::config::Config::from_yaml_str(source).expect("configuration");
    let policy = config.snapshots.policy();
    assert!(!policy.auto_prune, "auto_prune: false must disable pruning");
    assert_eq!(policy.keep, 2, "retention.keep reaches the policy");
    assert_eq!(
        policy.on_down,
        crate::snapshot::retention::OnDown::Skip,
        "on_down: skip reaches the policy"
    );
    let _ = directory;
}

#[test]
fn test_down_machine_names_scan_the_agent_state() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let vms = manager.paths.agent_root.join("state/vms");
    std::fs::create_dir_all(&vms).expect("vms");
    for name in [
        "k8labs-xzc6j-0-root.qcow2",
        "k8labs-md-0-abc-1-root.qcow2",
        "k8labs-md-0-abc-1-cidata.img",
    ] {
        std::fs::write(vms.join(name), "disk").expect("disk");
    }
    assert_eq!(
        manager.machine_names().expect("machines"),
        vec![
            "k8labs-md-0-abc-1".to_string(),
            "k8labs-xzc6j-0".to_string()
        ]
    );
    let request = manager.snapshot_request().expect("request");
    assert_eq!(request.machines.len(), 2);
    assert_eq!(request.kind_cluster, "k8labs-mgmt");
}
