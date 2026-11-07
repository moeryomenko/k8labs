use super::*;

use crate::cluster::RecordingRunner;

/// A manager whose addon source trees and output live under `directory`.
fn manager(directory: &Path) -> crate::cluster::ClusterManager {
    let paths = crate::cluster::ClusterPaths {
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
    let config = crate::config::Config::from_yaml_str(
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
    .expect("configuration");
    crate::cluster::ClusterManager::new(config, "k8labs", paths).expect("manager")
}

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
        kind: std::path::PathBuf::from("kind"),
        kubectl: std::path::PathBuf::from("/usr/bin/kubectl"),
        podman: std::path::PathBuf::from("podman"),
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
fn test_workload_node_counting_skips_the_header() {
    let listing = "\
NAME                        STATUS    ROLES           AGE   VERSION
k8labs-xzc6j-0              Ready     control-plane   5m    v1.37.0
k8labs-md-0-abc-1           Ready     <none>          4m    v1.37.0
k8labs-md-custom-abc-1      NotReady  <none>          4m    v1.37.0
";
    assert_eq!(count_nodes(listing), (2, 3));
    assert_eq!(count_nodes(""), (0, 0));
}

#[test]
fn test_workload_normalize_resolves_only_shell_defaults() {
    assert_eq!(
        normalize_manifest("- --feature-gates=${A:=true},${B:=false}"),
        "- --feature-gates=true,false"
    );
    assert_eq!(
        normalize_manifest("no expression here $HOME ${NOT_A_DEFAULT}"),
        "no expression here $HOME ${NOT_A_DEFAULT}"
    );
    assert_eq!(normalize_manifest("${:=broken} $ {x}"), "${:=broken} $ {x}");
    assert_eq!(normalize_manifest("$"), "$");
}

#[test]
fn test_workload_addons_are_sorted_and_only_crs_files_are_used() {
    let directory = tempfile::tempdir().expect("temp dir");
    for name in [
        "rbac-crs.yaml",
        "cilium-crs.yaml",
        "notes.txt",
        "coredns-crs.yaml",
    ] {
        std::fs::write(directory.path().join(name), "kind: ClusterResourceSet\n").expect("write");
    }
    let manifests = addon_manifests(directory.path()).expect("listed");
    let names: Vec<String> = manifests
        .iter()
        .map(|path| {
            path.file_name()
                .and_then(|name| name.to_str())
                .unwrap_or_default()
                .to_string()
        })
        .collect();
    assert_eq!(
        names,
        vec!["cilium-crs.yaml", "coredns-crs.yaml", "rbac-crs.yaml"]
    );
    assert!(addon_manifests(&directory.path().join("missing"))
        .expect("absent directory")
        .is_empty());
}

#[test]
fn test_workload_addons_are_generated_in_process_without_spawning_a_generator() {
    // The generator is Rust code now; `apply_addons` must not shell out to
    // `uv run python scripts/generate_capi_addons.py`.
    let directory = tempfile::tempdir().expect("temp dir");
    for (directory_name, file) in [
        ("rbac", "00-a.yaml"),
        ("coredns", "deployment.yaml"),
        ("cilium", "lb-pool.yaml"),
    ] {
        let path = directory.path().join(directory_name);
        std::fs::create_dir_all(&path).expect("create addon dir");
        std::fs::write(path.join(file), "kind: Whatever\n").expect("write addon");
    }
    let addon_sets = directory.path().join("capi/addons");
    std::fs::create_dir_all(&addon_sets).expect("create addon sets");
    for name in ["cilium-crs.yaml", "coredns-crs.yaml", "rbac-crs.yaml"] {
        std::fs::write(addon_sets.join(name), "kind: ClusterResourceSet\n").expect("write crs");
    }

    let runner = RecordingRunner::new();
    let manager = self::manager(directory.path());
    let applied = manager.apply_addons(&runner).expect("apply addons");

    let programs: Vec<String> = runner
        .argv()
        .into_iter()
        .map(|argv| argv.first().cloned().unwrap_or_default())
        .collect();
    assert!(
        programs
            .iter()
            .all(|program| program != "uv" && program != "python"),
        "the addon generator must not be spawned: {programs:?}"
    );
    assert!(
        programs.iter().all(|program| program == "kubectl"),
        "only kubectl may run: {programs:?}"
    );
    assert_eq!(
        programs.len(),
        4,
        "one apply for the Secrets directory plus one per ClusterResourceSet"
    );
    assert!(
        directory
            .path()
            .join("build/capi-addons/rbac-manifests.yaml")
            .is_file(),
        "the Secret must be generated"
    );
    assert_eq!(applied.len(), 3);
}

fn kubeconfig(kind: &str) -> String {
    format!(
        "apiVersion: v1\nkind: {kind}\nclusters:\n- cluster:\n    server: https://host.containers.internal:20452\n  name: k8labs\n"
    )
}

#[test]
fn test_workload_kubeconfig_decodes_base64_and_repoints_the_server() {
    let payload = kubeconfig("Config");
    let encoded = base64(payload.as_bytes());
    let secret = format!(
        "apiVersion: v1\nkind: Secret\nmetadata:\n  name: k8labs-kubeconfig\ndata:\n  value: {encoded}\n"
    );
    let decoded = decode_kubeconfig(&secret).expect("decoded");
    assert_eq!(
        decoded,
        payload.replace("host.containers.internal", "127.0.0.1")
    );
    assert!(
        decoded.contains("server: https://127.0.0.1:20452"),
        "{decoded}"
    );
}

#[test]
fn test_workload_kubeconfig_accepts_string_data() {
    let secret = format!(
        "apiVersion: v1\nkind: Secret\nstringData:\n  value: |\n{}",
        indent_nested(&kubeconfig("Config"))
    );
    assert!(decode_kubeconfig(&secret)
        .expect("decoded")
        .contains("kind: Config"));
}

#[test]
fn test_workload_kubeconfig_refuses_ambiguous_and_invalid_payloads() {
    assert!(decode_kubeconfig(&format!(
        "kind: Secret\ndata:\n  value: {}\n",
        base64(b"apiVersion: v1\nkind: Config\n")
    ))
    .expect("a minimal kubeconfig decodes")
    .contains("kind: Config"));
    for (document, expected) in [
        (
            "kind: Secret\ndata:\n  value: abc\nstringData:\n  value: abc\n".to_string(),
            "both data and stringData",
        ),
        ("kind: Secret\n".to_string(), "no `value` key"),
        (
            "kind: Secret\ndata:\n  value: '%%%'\n".to_string(),
            "not valid base64",
        ),
        (
            format!(
                "kind: Secret\ndata:\n  value: {}\n",
                base64(b"apiVersion: v1\nkind: Deployment\n")
            ),
            "kind=Config",
        ),
        (
            "kind: Secret\ndata:\n  value: ' '\nstringData:\n  value: ' '\n".to_string(),
            "both data and stringData",
        ),
        ("not: [yaml".to_string(), "does not parse as YAML"),
    ] {
        let error = decode_kubeconfig(&document).expect_err("refused");
        assert!(
            error.report().contains(expected),
            "{expected} not in {}",
            error.report()
        );
    }
}

#[test]
fn test_workload_base64_rejects_invalid_input() {
    assert!(decode_base64("aGVsbG8=").expect("decodes") == "hello");
    assert!(decode_base64("aGVs\nbG8=").is_ok(), "newlines are ignored");
    assert!(decode_base64("a=bc").is_err(), "padding must be last");
    assert!(decode_base64("!!").is_err());
}

fn base64(input: &[u8]) -> String {
    const TABLE: &[u8; 64] = b"ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/";
    let mut encoded = String::new();
    for chunk in input.chunks(3) {
        let bytes = [
            chunk[0],
            *chunk.get(1).unwrap_or(&0),
            *chunk.get(2).unwrap_or(&0),
        ];
        let value = (u32::from(bytes[0]) << 16) | (u32::from(bytes[1]) << 8) | u32::from(bytes[2]);
        encoded.push(char::from(TABLE[((value >> 18) & 0x3F) as usize]));
        encoded.push(char::from(TABLE[((value >> 12) & 0x3F) as usize]));
        encoded.push(if chunk.len() > 1 {
            char::from(TABLE[((value >> 6) & 0x3F) as usize])
        } else {
            '='
        });
        encoded.push(if chunk.len() > 2 {
            char::from(TABLE[(value & 0x3F) as usize])
        } else {
            '='
        });
    }
    encoded
}

fn indent_nested(document: &str) -> String {
    document
        .lines()
        .map(|line| format!("    {line}\n"))
        .collect()
}

#[test]
fn test_workload_kubectl_specs_carry_the_right_selector() {
    let spec = kubectl_spec(
        Path::new("kubectl"),
        "kind-k8labs-mgmt",
        &["-n", "default", "get", "pods"],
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
            "pods"
        ]
    );
    let spec = kubectl_kubeconfig_spec(
        Path::new("kubectl"),
        Path::new("/tmp/kc"),
        &["get", "nodes"],
    );
    assert_eq!(
        spec.argv(),
        vec!["kubectl", "--kubeconfig", "/tmp/kc", "get", "nodes"]
    );
}

#[test]
fn test_workload_wait_argv_names_the_condition() {
    let targets = vec!["cluster.cluster.x-k8s.io/k8labs".to_string()];
    assert_eq!(
        wait_argv(&targets, "Available", "1800s"),
        vec![
            "wait",
            "--for=condition=Available",
            "cluster.cluster.x-k8s.io/k8labs",
            "--timeout",
            "1800s",
        ]
    );
}

#[test]
fn test_workload_kubeconfig_secret_reads_the_provider_secret() {
    let runner = RecordingRunner::new();
    workload_kubeconfig_secret(&runner, &tools(), "default", "k8labs").expect("read");
    assert_eq!(
        args(&runner),
        vec!["/usr/bin/kubectl --context kind-k8labs-mgmt -n default get secret k8labs-kubeconfig -o yaml"]
    );
}

#[test]
fn test_workload_declared_cluster_name_reads_the_cluster_document() {
    let source = "\
apiVersion: cluster.x-k8s.io/v1beta2
kind: ClusterClass
metadata:
  name: hypervisor-cluster-template
---
apiVersion: cluster.x-k8s.io/v1beta2
kind: Cluster
metadata:
  name: k8labs
";
    assert_eq!(declared_cluster_name(source).as_deref(), Some("k8labs"));
    assert_eq!(
        declared_cluster_name("kind: ConfigMap\nmetadata:\n  name: x\n"),
        None
    );
    assert_eq!(declared_cluster_name("not: [yaml"), None);
}

#[test]
fn test_workload_apply_refuses_a_manifest_naming_another_cluster() {
    use crate::cluster::{ClusterManager, ClusterPaths};

    let directory = tempfile::tempdir().expect("temp dir");
    std::fs::write(
        directory.path().join("cluster.yaml"),
        "apiVersion: cluster.x-k8s.io/v1beta2\nkind: Cluster\nmetadata:\n  name: k8labs\n",
    )
    .expect("manifest");
    let config = crate::config::Config::from_yaml_str(
        "\
schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    capi_name: k8labs-e2e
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
        manifest: directory.path().join("cluster.yaml"),
        addons_dir: directory.path().join("capi/addons"),
        addon_output: std::path::PathBuf::from("build/capi-addons"),
        require_manifest_cluster_name: true,
        workload_kubeconfig: None,
        agent_root: directory.path().join("agent"),
        snapshot_root: directory.path().join("snapshots"),
        lock_dir: directory.path().join("locks"),
        network: crate::config::NetworkConfig::default(),
        base_image: directory.path().join("build/base.qcow2"),
        firmware: directory.path().join("build/CLOUDHV.fd"),
    };
    let manager = ClusterManager::new(config, "k8labs", paths).expect("manager");
    let runner = RecordingRunner::new();
    let error = manager
        .apply_workload(&runner)
        .expect_err("the names disagree");
    assert!(
        error.report().contains("declares Cluster \"k8labs\""),
        "{}",
        error.report()
    );
    assert!(error.report().contains("capi_name"), "{}", error.report());
    assert!(runner.argv().is_empty(), "nothing may be applied");
}
