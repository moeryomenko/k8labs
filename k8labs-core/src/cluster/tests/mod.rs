//! The lifecycle orchestrator: the `up` sequence, the report, and the shared
//! runner.

use super::*;

use crate::cluster::state::{ClusterState, LifecycleAction, SnapshotAvailability};

fn config() -> Config {
    Config::from_yaml_str(
        "\
schema_version: 1
default_cluster: k8labs
global:
  base_image: build/base.qcow2
  firmware: build/CLOUDHV.fd
clusters:
  k8labs:
    kubeconfig: build/kubeconfig
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
    workers:
      - name: md-0
        class: default-worker
        replicas: 1
        machine:
          cpu: 2
          ram: 4096
          disk: 40960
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
fn test_cluster_manager_rejects_an_unknown_cluster() {
    let directory = tempfile::tempdir().expect("temp dir");
    let paths = ClusterPaths {
        config_dir: directory.path().to_path_buf(),
        kind_config: directory.path().join("kind.yaml"),
        lock_file: directory.path().join("versions.lock.yaml"),
        cache_root: directory.path().join("cache"),
        manifest: directory.path().join("capi/cluster.yaml"),
        addons_dir: directory.path().join("capi/addons"),
        addon_output: std::path::PathBuf::from("build/capi-addons"),
        require_manifest_cluster_name: false,
        workload_kubeconfig: None,
        agent_root: directory.path().join("agent"),
        snapshot_root: directory.path().join("snapshots"),
        lock_dir: directory.path().join("locks"),
        network: crate::config::NetworkConfig::default(),
        base_image: directory.path().join("build/base.qcow2"),
        firmware: directory.path().join("build/CLOUDHV.fd"),
    };
    let error = ClusterManager::new(config(), "missing", paths).expect_err("unknown cluster");
    assert!(
        error.report().contains("unknown cluster"),
        "{}",
        error.report()
    );
}

#[test]
fn test_cluster_up_checks_the_kind_configuration_first() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let error = manager
        .up(
            &RecordingRunner::new(),
            &UpOptions::default(),
            RestorePrompt::Assume(false),
        )
        .expect_err("no kind.yaml");
    assert!(
        error.report().contains("Kind configuration does not exist"),
        "{}",
        error.report()
    );
}

#[test]
fn test_cluster_up_checks_the_inputs_before_it_touches_the_cluster() {
    let directory = tempfile::tempdir().expect("temp dir");
    std::fs::write(directory.path().join("kind.yaml"), "kind: Cluster\n").expect("kind.yaml");
    let manager = manager(directory.path());
    let error = manager
        .up(
            &RecordingRunner::new(),
            &UpOptions::default(),
            RestorePrompt::Assume(false),
        )
        .expect_err("no lock");
    assert!(error.report().contains("lock"), "{}", error.report());
    std::fs::write(
        directory.path().join("versions.lock.yaml"),
        std::fs::read_to_string(
            Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml"),
        )
        .expect("the repository lock is readable"),
    )
    .expect("lock");
    let error = manager
        .up(
            &RecordingRunner::new(),
            &UpOptions::default(),
            RestorePrompt::Assume(false),
        )
        .expect_err("no cache");
    assert!(
        error.report().contains("k8labs cache populate"),
        "{}",
        error.report()
    );
}

#[test]
fn test_cluster_up_names_an_unknown_snapshot() {
    let directory = tempfile::tempdir().expect("temp dir");
    std::fs::write(directory.path().join("kind.yaml"), "kind: Cluster\n").expect("kind.yaml");
    let manager = manager(directory.path());
    let error = manager
        .snapshot_availability(&UpOptions {
            from_snapshot: Some("2026-11-02T21-12-29Z".to_string()),
            ..UpOptions::default()
        })
        .expect_err("no snapshot");
    assert!(
        error.report().contains("does not exist"),
        "{}",
        error.report()
    );
}

#[test]
fn test_cluster_up_has_no_snapshot_on_a_clean_store() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    assert_eq!(
        manager
            .snapshot_availability(&UpOptions::default())
            .expect("store readable"),
        SnapshotAvailability::None
    );
}

#[test]
fn test_cluster_report_serializes_the_decision() {
    let report = UpReport {
        state: ClusterState::Absent,
        action: LifecycleAction::Fresh,
        ..UpReport::default()
    };
    let rendered = serde_json::to_string(&report).expect("serializes");
    assert!(rendered.contains("\"state\":\"absent\""), "{rendered}");
    assert!(rendered.contains("\"action\":\"Fresh\""), "{rendered}");
}

#[test]
fn test_cluster_describe_names_the_state() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let facts = crate::cluster::state::Facts::default();
    assert_eq!(manager.describe(&facts), "absent");
}

#[test]
fn test_cluster_tools_come_from_the_configuration() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    assert_eq!(manager.tools.management, "k8labs-mgmt");
    assert_eq!(manager.tools.context, "kind-k8labs-mgmt");
    assert_eq!(
        manager.tools.conventional_node(),
        "k8labs-mgmt-control-plane"
    );
    assert_eq!(manager.capi_name().expect("name"), "k8labs");
    assert_eq!(
        manager.cluster_config().expect("config").namespace,
        "default"
    );
}

#[test]
fn test_cluster_recording_runner_answers_by_substring_and_records_stdin() {
    let runner = RecordingRunner::new().with_stdout("apply", "applied");
    let spec = CommandSpec::new("kubectl", [std::ffi::OsString::from("apply")]);
    let output = CommandRunner::run(
        &runner,
        &spec,
        Some("kind: Deployment\n"),
        &ExecOptions::new(),
    )
    .expect("runs");
    assert_eq!(output, "applied");
    assert_eq!(runner.stdin(), vec!["kind: Deployment\n".to_string()]);
    assert_eq!(
        runner.argv(),
        vec![vec!["kubectl".to_string(), "apply".to_string()]]
    );
}

#[test]
fn test_cluster_recording_runner_copies_with_a_mode() {
    let runner = RecordingRunner::new();
    let mode = runner
        .copy_reflink(Path::new("/a"), Path::new("/b"))
        .expect("copies");
    assert_eq!(mode, crate::snapshot::CopyMode::Reflink);
    assert_eq!(
        runner.copies(),
        vec![(PathBuf::from("/a"), PathBuf::from("/b"))]
    );
}

#[test]
fn test_cluster_recording_runner_reports_a_scripted_failure() {
    let runner = RecordingRunner::new().failing("get nodes", "not found");
    let spec = CommandSpec::new(
        "kubectl",
        [
            std::ffi::OsString::from("get"),
            std::ffi::OsString::from("nodes"),
        ],
    );
    let error = CommandRunner::run(&runner, &spec, None, &ExecOptions::new())
        .expect_err("scripted failure");
    assert!(error.report().contains("not found"), "{}", error.report());
    let matching = runner.argv_of("kubectl");
    assert_eq!(matching.len(), 1);
}

#[test]
fn test_cluster_down_options_are_the_flags() {
    let options = DownOptions {
        management_only: true,
        no_snapshot: true,
    };
    assert!(options.management_only);
    assert!(options.no_snapshot);
}

#[test]
fn test_cluster_system_runner_runs_a_real_command() {
    let runner = SystemRunner::new();
    let spec = CommandSpec::new("true", Vec::<std::ffi::OsString>::new());
    CommandRunner::run(&runner, &spec, None, &ExecOptions::new()).expect("true exits zero");
    let spec = CommandSpec::new("false", Vec::<std::ffi::OsString>::new());
    assert!(CommandRunner::run(&runner, &spec, None, &ExecOptions::new()).is_err());
}
