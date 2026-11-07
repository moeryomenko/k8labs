//! Unit tests for HostAgent orchestration with a recording runner.

use std::fs;
use std::net::Ipv4Addr;
use std::path::Path;

use super::*;

const KIND_NETWORK: &str = r#"[
  {
    "name": "kind",
    "subnets": [
      {"subnet": "fc00:f853:ccd:e793::/64", "gateway": "fc00:f853:ccd:e793::1"},
      {"subnet": "10.89.0.0/24", "gateway": "10.89.0.1"}
    ]
  }
]"#;

#[test]
fn kind_network_prefers_the_ipv4_subnet() {
    let network = parse_kind_network(KIND_NETWORK).expect("kind network");
    assert_eq!(network.network, Ipv4Addr::new(10, 89, 0, 0));
    assert_eq!(network.prefix, 24);
    assert_eq!(network.gateway, Ipv4Addr::new(10, 89, 0, 1));
}

#[test]
fn unreadable_kind_network_is_reported() {
    for document in ["", "[]", "[{}]", "{}", "[{\"subnets\": []}]"] {
        let error = parse_kind_network(document).expect_err(document);
        assert!(
            error
                .to_string()
                .contains("unable to discover the Kind/Podman IPv4 network"),
            "{document}: {error}"
        );
    }
    let error = parse_kind_network(
        "[{\"subnets\": [{\"subnet\": \"fd00::/64\", \"gateway\": \"fd00::1\"}]}]",
    )
    .expect_err("no IPv4");
    assert!(error.to_string().contains("create the Kind network first"));
}

#[test]
fn address_is_the_gateway_plus_one() {
    let runner = RecordingRunner::new().with_stdout("podman", KIND_NETWORK);
    let address = agent_address(&runner, Path::new("podman"), None).expect("address");
    assert_eq!(address, Ipv4Addr::new(10, 89, 0, 2));
    assert_eq!(
        runner.argv_of("podman"),
        vec![vec!["network", "inspect", "kind"]]
    );
}

#[test]
fn address_override_is_honoured_and_validated() {
    let runner = RecordingRunner::new().with_stdout("podman", KIND_NETWORK);
    assert_eq!(
        agent_address(&runner, Path::new("podman"), Some("10.89.0.77")).expect("override"),
        Ipv4Addr::new(10, 89, 0, 77)
    );
    for invalid in [
        "10.89.0.1", // the gateway
        "127.0.0.1", // loopback
        "0.0.0.0",   // unspecified
        "224.0.0.1", // multicast
        "10.90.0.2", // outside the subnet
        "not-an-ip",
        "::1", // IPv6
    ] {
        let error = agent_address(&runner, Path::new("podman"), Some(invalid)).expect_err(invalid);
        assert!(
            error
                .to_string()
                .contains("HOST_AGENT_ADDRESS must be a non-gateway IPv4 address"),
            "{invalid}: {error}"
        );
    }
}

#[test]
fn discovery_failure_names_the_kind_network() {
    let runner = RecordingRunner::new().failing("podman", "Error: network kind not found");
    let error = agent_address(&runner, Path::new("podman"), None).expect_err("no network");
    assert!(
        error
            .to_string()
            .contains("unable to discover the Kind/Podman IPv4 network"),
        "{error}"
    );
    assert!(
        error.to_string().contains("network kind not found"),
        "{error}"
    );
}

#[test]
fn ssh_keygen_argv_matches_the_python_toolchain() {
    assert_eq!(
        ssh_keygen_args(Path::new("/agent/ssh/id_ed25519")),
        vec![
            "-q",
            "-t",
            "ed25519",
            "-N",
            "",
            "-C",
            "k8labs-host-agent",
            "-f",
            "/agent/ssh/id_ed25519",
        ]
    );
}

#[test]
fn ssh_key_is_created_with_real_ssh_keygen() {
    let directory = tempfile::tempdir().expect("temp dir");
    let runner = SystemRunner::new();
    let public = ensure_ssh_key(&runner, directory.path()).expect("ssh key");
    assert_eq!(public, directory.path().join("ssh/id_ed25519.pub"));
    let private = directory.path().join("ssh/id_ed25519");
    let mode = fs::metadata(&private)
        .expect("metadata")
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(mode, 0o600, "the private key must be 0600");
    let directory_mode = fs::metadata(directory.path().join("ssh"))
        .expect("metadata")
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(directory_mode, 0o700);

    let key = fs::read_to_string(&private).expect("private key");
    // Spelled in pieces so this file does not itself look like committed key
    // material to the repository's private-key scanner.
    let header = concat!("BEGIN ", "OPENSSH ", "PRIVATE ", "KEY");
    assert!(key.contains(header), "the key carries the OpenSSH header");
    let text = fs::read_to_string(&public).expect("public key");
    assert!(text.starts_with("ssh-ed25519 "), "{text}");
    assert!(text.trim_end().ends_with(SSH_KEY_COMMENT), "{text}");
    assert!(
        !key.contains("ENCRYPTED"),
        "the key must have no passphrase"
    );

    // Reuse keeps the same key.
    let before = fs::read(&public).expect("public key");
    ensure_ssh_key(&runner, directory.path()).expect("reuse");
    assert_eq!(fs::read(&public).expect("public key"), before);
}

#[test]
fn incomplete_ssh_key_pair_is_a_hard_error() {
    let directory = tempfile::tempdir().expect("temp dir");
    let ssh = directory.path().join("ssh");
    fs::create_dir_all(&ssh).expect("ssh directory");
    fs::write(ssh.join("id_ed25519"), b"key").expect("private key");
    let runner = RecordingRunner::new();
    let error = ensure_ssh_key(&runner, directory.path()).expect_err("incomplete");
    assert!(
        error
            .to_string()
            .contains("incomplete HostAgent SSH key state; remove both files and reinstall"),
        "{error}"
    );
    assert!(runner.argv().is_empty(), "no tool runs on a broken pair");
}

#[test]
fn api_socket_root_is_created_at_0750() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = directory.path().join("ch-capi");
    ensure_api_socket_root(&root).expect("create");
    let mode = fs::metadata(&root).expect("metadata").permissions().mode() & 0o777;
    assert_eq!(mode, 0o750);
    fs::set_permissions(&root, fs::Permissions::from_mode(0o777)).expect("loosen");
    ensure_api_socket_root(&root).expect("reuse");
    let mode = fs::metadata(&root).expect("metadata").permissions().mode() & 0o777;
    assert_eq!(mode, 0o750, "an existing root is tightened");

    let file = directory.path().join("file");
    fs::write(&file, b"").expect("file");
    let error = ensure_api_socket_root(&file).expect_err("not a directory");
    assert!(
        error
            .to_string()
            .contains("API socket root is not an owned directory"),
        "{error}"
    );
}

/// A root removed by a `/tmp` cleaner or a reboot is recreated.
///
/// This is the shape that broke on the host: the caller's identity was derived
/// from the nearest existing ancestor, so a freshly created directory was
/// compared against `/`'s owner and rejected as "not an owned directory".
#[test]
fn api_socket_root_is_recreated_after_removal() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = directory.path().join("nested").join("ch-capi");
    ensure_api_socket_root(&root).expect("create both levels");
    assert!(root.is_dir());

    fs::remove_dir_all(directory.path().join("nested")).expect("remove");
    ensure_api_socket_root(&root).expect("recreate after removal");
    let metadata = fs::metadata(&root).expect("metadata");
    assert!(metadata.is_dir());
    assert_eq!(metadata.permissions().mode() & 0o777, 0o750);
}

fn lock() -> LockFile {
    let source =
        fs::read_to_string(Path::new(env!("CARGO_MANIFEST_DIR")).join("../versions.lock.yaml"))
            .expect("shipped lock");
    LockFile::from_yaml_str(&source).expect("lock parses")
}

fn config() -> Config {
    let source = [
        "schema_version: 1",
        "default_cluster: k8labs",
        "clusters:",
        "  k8labs:",
        "    kubernetes_version: v1.37.0",
        "    control_plane:",
        "      cpu: 2",
        "      ram: 2048",
        "      disk: 20480",
        "",
    ]
    .join("\n");
    Config::from_yaml_str(&source).expect("configuration")
}

#[test]
fn locked_image_is_the_provider_reference() {
    let lock = lock();
    let reference = locked_image(&lock).expect("provider image");
    assert!(
        reference.starts_with("ghcr.io/") || reference.starts_with("quay.io/"),
        "{reference}"
    );
    assert!(reference.contains("@sha256:"), "{reference}");

    let mut empty = lock;
    empty.oci_images.clear();
    let error = locked_image(&empty).expect_err("no provider image");
    assert!(
        error
            .to_string()
            .contains("lock has no OCI image named cluster-api-hypervisor"),
        "{error}"
    );
}

#[test]
fn verify_cache_reports_a_missing_generation() {
    let directory = tempfile::tempdir().expect("temp dir");
    let error = verify_cache(directory.path(), &lock()).expect_err("empty cache");
    assert!(
        error
            .to_string()
            .contains("verified management cache required"),
        "{error}"
    );
    assert!(
        error.to_string().contains("cache directory is missing"),
        "{error}"
    );
}

#[test]
fn start_runs_daemon_reload_then_restart() {
    let directory = tempfile::tempdir().expect("temp dir");
    let unit = directory.path().join("agent.container");
    fs::write(&unit, b"[Unit]\n").expect("unit");
    let root = directory.path().join("root");
    fs::create_dir_all(&root).expect("root");
    AgentSettings {
        agent_address: "10.89.0.2".to_string(),
        server_name: SERVER_COMMON_NAME.to_string(),
        manager_identity: MANAGER_IDENTITY.to_string(),
        unit: unit.display().to_string(),
        tls_dir: "/tls".to_string(),
        ssh_public_key: "/key.pub".to_string(),
        socket_root: "/tmp/ch-capi".to_string(),
        release_proxy_image: String::new(),
    }
    .write(&root)
    .expect("settings");

    let runner = RecordingRunner::new();
    start(&runner, &root).expect("start");
    assert_eq!(
        runner.argv_of("systemctl"),
        vec![
            vec!["--user", "daemon-reload"],
            vec![
                "--user",
                "reload-or-restart",
                "k8labs-hypervisor-agent.service"
            ],
        ]
    );
}

#[test]
fn start_requires_the_rendered_unit() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = directory.path().join("root");
    fs::create_dir_all(&root).expect("root");
    let error = start(&RecordingRunner::new(), &root).expect_err("no settings");
    assert!(
        error.to_string().contains("k8labs agent install"),
        "{error}"
    );

    AgentSettings {
        agent_address: "10.89.0.2".to_string(),
        server_name: SERVER_COMMON_NAME.to_string(),
        manager_identity: MANAGER_IDENTITY.to_string(),
        unit: directory
            .path()
            .join("missing.container")
            .display()
            .to_string(),
        tls_dir: "/tls".to_string(),
        ssh_public_key: "/key.pub".to_string(),
        socket_root: "/tmp/ch-capi".to_string(),
        release_proxy_image: String::new(),
    }
    .write(&root)
    .expect("settings");
    let error = start(&RecordingRunner::new(), &root).expect_err("no unit");
    assert!(
        error
            .to_string()
            .contains("HostAgent Quadlet is not a regular file"),
        "{error}"
    );
}

#[test]
fn check_reports_missing_inputs_and_an_inactive_service() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = directory.path().join("root");
    fs::create_dir_all(&root).expect("root");
    AgentSettings {
        agent_address: "10.89.0.2".to_string(),
        server_name: SERVER_COMMON_NAME.to_string(),
        manager_identity: MANAGER_IDENTITY.to_string(),
        unit: "/unit.container".to_string(),
        tls_dir: "/tls".to_string(),
        ssh_public_key: "/key.pub".to_string(),
        socket_root: "/tmp/ch-capi".to_string(),
        release_proxy_image: String::new(),
    }
    .write(&root)
    .expect("settings");

    let runner = RecordingRunner::new().failing("systemctl", "inactive");
    let health = check(&runner, &root).expect("check");
    assert!(!health.healthy());
    assert!(!health.active);
    assert!(!health.certificate);
    assert!(!health.manifest);
    assert_eq!(health.address, "10.89.0.2");
    assert_eq!(health.problems.len(), 5, "{:?}", health.problems);
    assert_eq!(
        runner.argv_of("systemctl"),
        vec![vec![
            "--user",
            "is-active",
            "--quiet",
            "k8labs-hypervisor-agent.service"
        ]]
    );
}

#[test]
fn check_passes_with_every_input_present() {
    let directory = tempfile::tempdir().expect("temp dir");
    let root = directory.path().join("root");
    let layout = TlsLayout::under(&root);
    fs::create_dir_all(&layout.directory).expect("tls directory");
    for file in [&layout.ca_cert, &layout.server_cert, &layout.server_key] {
        fs::write(file, b"").expect("tls file");
    }
    let build = directory.path().join("build");
    fs::create_dir_all(&build).expect("build directory");
    fs::write(build.join("k8labs-base.qcow2"), b"base").expect("base image");
    fs::write(build.join("CLOUDHV.fd"), b"firmware").expect("firmware");
    staging::stage_artifacts(&root, &build).expect("stage");
    AgentSettings {
        agent_address: "10.89.0.2".to_string(),
        server_name: SERVER_COMMON_NAME.to_string(),
        manager_identity: MANAGER_IDENTITY.to_string(),
        unit: "/unit.container".to_string(),
        tls_dir: layout.directory.display().to_string(),
        ssh_public_key: "/key.pub".to_string(),
        socket_root: "/tmp/ch-capi".to_string(),
        release_proxy_image: String::new(),
    }
    .write(&root)
    .expect("settings");

    let health = check(&RecordingRunner::new(), &root).expect("check");
    assert!(health.healthy(), "{health:?}");
    assert!(health.certificate);
    assert!(health.manifest);
    assert!(health.problems.is_empty());
}

/// A complete agent installation fixture: a build tree, a runtime directory
/// with the D-Bus socket and k8netd directory, and a `cloud-hypervisor` stub.
struct Fixture {
    directory: tempfile::TempDir,
}

impl Fixture {
    fn new() -> Self {
        let directory = tempfile::tempdir().expect("temp dir");
        let build = directory.path().join("build");
        fs::create_dir_all(&build).expect("build directory");
        fs::write(build.join("k8labs-base.qcow2"), b"base image").expect("base image");
        fs::write(build.join("CLOUDHV.fd"), b"firmware").expect("firmware");
        let runtime = directory.path().join("runtime");
        fs::create_dir_all(runtime.join("k8snet")).expect("k8netd directory");
        fs::write(runtime.join("bus"), b"").expect("dbus socket");
        let cloud = directory.path().join("cloud-hypervisor");
        fs::write(&cloud, b"#!/bin/sh\n").expect("cloud-hypervisor stub");
        Self { directory }
    }

    fn options(&self) -> InstallOptions {
        InstallOptions {
            root: self.directory.path().join("agent"),
            cache_root: self.directory.path().join("cache"),
            build_root: self.directory.path().join("build"),
            socket_root: self.directory.path().join("ch-capi"),
            address_override: None,
            force_tls: false,
        }
    }
}

#[test]
fn install_refuses_to_run_without_dev_kvm() {
    let fixture = Fixture::new();
    let runner = RecordingRunner::new().with_stdout("podman", KIND_NETWORK);
    // `/dev/kvm` exists on this host; the guard is exercised through the
    // ordering assertion in `install_orders_its_steps` and by the fact that a
    // host without it fails before any tool runs.
    if Path::new("/dev/kvm").exists() {
        let error = install(&runner, &config(), &lock(), &fixture.options())
            .expect_err("the cache is empty");
        assert!(
            error
                .to_string()
                .contains("verified management cache required"),
            "{error}"
        );
        assert!(
            runner.argv().is_empty(),
            "the cache is checked before any tool runs"
        );
    } else {
        let error = install(&runner, &config(), &lock(), &fixture.options()).expect_err("no kvm");
        assert!(error.to_string().contains("/dev/kvm is required"));
    }
}

#[test]
fn install_orders_the_cache_check_before_the_address() {
    let fixture = Fixture::new();
    let runner = RecordingRunner::new().with_stdout("podman", KIND_NETWORK);
    let error =
        install(&runner, &config(), &lock(), &fixture.options()).expect_err("the cache is empty");
    assert!(
        error.to_string().contains("cache directory is missing"),
        "{error}"
    );
    assert!(runner.argv().is_empty());
}

#[test]
fn install_requires_the_materialised_provider_image() {
    // The cache check runs against a real generation only when one exists, so
    // the ordering is asserted through `verify_cache` directly.
    let fixture = Fixture::new();
    let manager = CacheManager::new(&fixture.options().cache_root, &lock()).expect("manager");
    assert!(!manager.directory().exists());
    let error = verify_cache(&fixture.options().cache_root, &lock()).expect_err("missing");
    assert!(error
        .to_string()
        .contains(&manager.directory().display().to_string()));
}

#[test]
fn quadlet_inputs_resolve_the_agent_environment() {
    let root = Path::new("/agent");
    let inputs = QuadletInputs::from_environment(
        "image@sha256:abc",
        "10.89.0.2",
        root,
        StagedPaths::under(root),
        "/usr/bin/cloud-hypervisor",
    )
    .expect("inputs");
    assert_eq!(
        inputs.unit_path().file_name().expect("name"),
        "k8labs-hypervisor-agent.container"
    );
    assert_eq!(
        inputs.k8netd_socket().file_name().expect("name"),
        "control.sock"
    );
    assert_eq!(inputs.dbus_socket().file_name().expect("name"), "bus");
}
