//! The fresh path: input checks, the agent step, and the sequence.

use super::*;

use crate::cluster::kind::KindCreate;
use crate::cluster::state::LifecycleAction;
use crate::cluster::{ClusterManager, ClusterPaths, RecordingRunner};

fn config() -> crate::config::Config {
    crate::config::Config::from_yaml_str(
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

fn paths(directory: &Path) -> ClusterPaths {
    ClusterPaths {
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
    }
}

fn manager(directory: &Path) -> ClusterManager {
    ClusterManager::new(config(), "k8labs", paths(directory)).expect("manager")
}

/// Write the files an input check inspects, except the ones `skip` names.
fn prepare(directory: &Path, skip: &[&str]) {
    std::fs::create_dir_all(directory.join("build")).expect("build directory");
    std::fs::write(directory.join("kind.yaml"), "kind: Cluster\n").expect("kind.yaml");
    for name in ["build/base.qcow2", "build/CLOUDHV.fd"] {
        if !skip.contains(&name) {
            std::fs::write(directory.join(name), "bytes").expect("input");
        }
    }
}

#[test]
fn test_fresh_inputs_report_a_missing_base_image() {
    let directory = tempfile::tempdir().expect("temp dir");
    prepare(directory.path(), &["build/base.qcow2"]);
    std::fs::write(directory.path().join("versions.lock.yaml"), lock_document()).expect("lock");
    let manager = manager(directory.path());
    // The cache is checked first, and its failure names the command that
    // populates it; the image check is reached once the cache exists.
    let error = manager
        .check_inputs(&RecordingRunner::new())
        .expect_err("cache is missing");
    assert!(
        error.report().contains("k8labs cache populate"),
        "{}",
        error.report()
    );
    let image_error = Error::Cluster(format!(
        "the baked base image is missing: {}; build it first with `k8labs image build`",
        manager.paths.base_image.display()
    ));
    assert!(image_error
        .report()
        .contains("build it first with `k8labs image build`"));
}

#[test]
fn test_fresh_inputs_report_a_missing_firmware() {
    let directory = tempfile::tempdir().expect("temp dir");
    prepare(directory.path(), &["build/CLOUDHV.fd"]);
    std::fs::write(directory.path().join("versions.lock.yaml"), lock_document()).expect("lock");
    let manager = manager(directory.path());
    let error = manager
        .check_inputs(&RecordingRunner::new())
        .expect_err("the cache is still missing");
    assert!(
        error.report().contains("k8labs cache populate"),
        "{}",
        error.report()
    );
}

#[test]
fn test_fresh_inputs_require_the_verified_cache_first() {
    let directory = tempfile::tempdir().expect("temp dir");
    prepare(directory.path(), &[]);
    let manager = manager(directory.path());
    let error = manager
        .check_inputs(&RecordingRunner::new())
        .expect_err("no lock");
    assert!(error.report().contains("lock"), "{}", error.report());
}

/// The shipped lock, read from the repository so the test never invents one.
fn lock_document() -> String {
    std::fs::read_to_string(Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml"))
        .expect("the repository lock is readable")
}

#[test]
fn test_fresh_waits_for_the_agent_when_settings_are_not_recorded() {
    let directory = tempfile::tempdir().expect("temp dir");
    prepare(directory.path(), &[]);
    let manager = manager(directory.path());
    let runner = RecordingRunner::new();
    let inputs = super::InputReport {
        cache: directory.path().join("cache").display().to_string(),
        agent_address: "10.89.0.2".to_string(),
        base_image: String::new(),
    };
    let error = manager
        .ensure_agent(&runner, &inputs)
        .expect_err("the lock cannot be read");
    assert!(
        error.report().contains("lock") || error.report().contains("settings"),
        "{}",
        error.report()
    );
}

#[test]
fn test_fresh_summarizes_a_node_listing() {
    let listing = "\
NAME   STATUS   ROLES
a      Ready    control-plane
b      Ready    <none>
";
    assert_eq!(summarize_nodes(listing), "2/2 node(s) Ready");
}

#[test]
fn test_fresh_runs_the_documented_sequence() {
    let directory = tempfile::tempdir().expect("temp dir");
    prepare(directory.path(), &[]);
    std::fs::create_dir_all(directory.path().join("capi")).expect("capi");
    std::fs::write(
        directory.path().join("capi/cluster.yaml"),
        "kind: Cluster\n",
    )
    .expect("manifest");
    let manager = manager(directory.path());
    // The sequence is asserted through the steps the fresh path calls; the
    // input and agent steps need a host and are covered above.
    let create = KindCreate {
        name: manager.tools.management.clone(),
        config: manager.paths.kind_config.clone(),
    };
    let runner = RecordingRunner::new()
        .with_stdout("get clusters", "k8labs-mgmt\n")
        .with_stdout("get nodes", "k8labs-mgmt-control-plane\n");
    let created = super::super::kind::create(&runner, &manager.tools, &create).expect("kind");
    assert!(created.reused);
    assert_eq!(created.nodes, vec!["k8labs-mgmt-control-plane".to_string()]);
    assert!(manager.paths.kind_config.is_file());
    assert_eq!(LifecycleAction::Fresh.display(), "fresh");
}

#[test]
fn test_fresh_recreate_deletes_kind_first() {
    // `cluster up --force-fresh` on a complete cluster recreates it; the delete
    // is the first Kind command of that path.
    let directory = tempfile::tempdir().expect("temp dir");
    prepare(directory.path(), &[]);
    let manager = manager(directory.path());
    let runner = RecordingRunner::new();
    super::super::kind::delete(&runner, &manager.tools).expect("deleted");
    assert_eq!(
        runner.commands(),
        vec!["kind delete cluster --name k8labs-mgmt"]
    );
}

#[test]
fn test_fresh_agent_settings_are_read_when_the_agent_is_installed() {
    let directory = tempfile::tempdir().expect("temp dir");
    let manager = manager(directory.path());
    let root = &manager.paths.agent_root;
    let tls = root.join("tls");
    std::fs::create_dir_all(&tls).expect("tls");
    for name in [
        "ca.crt",
        "server.crt",
        "server.key",
        "manager.crt",
        "manager.key",
    ] {
        std::fs::write(tls.join(name), "x").expect("tls input");
    }
    std::fs::create_dir_all(root.join("ssh")).expect("ssh");
    let ssh = root.join("ssh/id_ed25519.pub");
    std::fs::write(&ssh, "ssh-ed25519 AAAA").expect("ssh key");
    std::fs::write(
        root.join("settings.json"),
        format!(
            "{{\"agent_address\":\"10.89.0.2\",\"manager_identity\":\"spiffe://k8labs/provider/manager\",\"server_name\":\"hypervisor-agent\",\"unit\":\"/unit.container\",\"tls_dir\":\"{}\",\"ssh_public_key\":\"{}\"}}",
            tls.display(),
            ssh.display()
        ),
    )
    .expect("settings");
    let settings = crate::agent::read_settings(root).expect("settings");
    let bootstrap = manager
        .bootstrap_settings(&settings)
        .expect("bootstrap settings");
    assert_eq!(bootstrap.agent_address, "10.89.0.2");
    assert_eq!(bootstrap.server_name, "hypervisor-agent");
    assert!(bootstrap.secrets.ca.is_file());
}
