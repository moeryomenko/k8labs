//! An end-to-end `install` against a temporary installation root.
//!
//! The test runs the real pipeline with the real `openssl` and `ssh-keygen`
//! against a fixture cache generation and build tree, so the artefacts it
//! asserts are the artefacts an operator would receive. The only host input it
//! replaces is the Kind network discovery: `podman network inspect kind` is
//! scripted, because creating the Kind network is not this command's job.
//! `/dev/kvm` is required by design and must exist on the host.

use std::fs;
use std::path::{Path, PathBuf};

use serde_json::json;

use k8labs_core::agent::{
    self, AgentSettings, InstallOptions, OpensslCommands, SystemRunner, TlsLayout,
    MANAGER_IDENTITY, SERVER_COMMON_NAME,
};
use k8labs_core::cache::{self, ArtifactEntry, CacheManager, CompletionMarker, ImageEntry};
use k8labs_core::config::Config;
use k8labs_core::lock::LockFile;

const KIND_NETWORK: &str = r#"[
  {
    "name": "kind",
    "subnets": [
      {"subnet": "fc00:f853:ccd:e793::/64", "gateway": "fc00:f853:ccd:e793::1"},
      {"subnet": "10.89.0.0/24", "gateway": "10.89.0.1"}
    ]
  }
]"#;

/// The address the fixture network yields: the gateway plus one.
const ADDRESS: &str = "10.89.0.2";

/// Attempts tried before the fixture gives up on matching a pinned digest.
const FIXTURE_ATTEMPTS: u8 = 8;

/// A minimal lock document naming one provider image.
///
/// `sha` pins the provider source, the cert-manager manifest, the OCI
/// reference, and the Kind node image. [`fixture_lock`] builds the document
/// and the cache together, so the two always describe the same bytes.
fn fixture_source(sha: &str) -> String {
    format!(
        "schema_version: 2\n\
         platform: linux/amd64\n\
         fedora:\n\
         \x20 release: \"44\"\n\
         \x20 kernel: \"7.3.0-65.fc46\"\n\
         kubernetes:\n\
         \x20 version: \"v1.37.0\"\n\
         \x20 cri_o: \"v1.37.0\"\n\
         \x20 crun: \"1.29.1\"\n\
         \x20 cni_plugins: \"v1.9.1\"\n\
         cilium:\n\
         \x20 version: \"v1.20.2\"\n\
         \x20 gateway_api: \"v1.6.2\"\n\
         cluster_api:\n\
         \x20 version: \"v1.14.2\"\n\
         cert_manager:\n\
         \x20 version: \"v1.21.2\"\n\
         \x20 manifest:\n\
         \x20   url: \"https://example.invalid/cert-manager.yaml\"\n\
         \x20   sha256: \"{sha}\"\n\
         cluster_api_hypervisor:\n\
         \x20 version: \"v0.3.17\"\n\
         \x20 commit: \"9633fede2b0f6c5cec40a93f935e9ae823768a99\"\n\
         \x20 source:\n\
         \x20   url: \"https://example.invalid/provider.tar.gz\"\n\
         \x20   sha256: \"{sha}\"\n\
         \x20 image:\n\
         \x20   reference: \"ghcr.io/example/cluster-api-hypervisor:v0.3.17@sha256:{sha}\"\n\
         \x20   platform: linux/amd64\n\
         oci_images:\n\
         \x20 - id: cluster-api-hypervisor\n\
         \x20   cache_path: oci/cluster-api-hypervisor\n\
         \x20   reference: \"ghcr.io/example/cluster-api-hypervisor:v0.3.17@sha256:{sha}\"\n\
         \x20   platform: linux/amd64\n\
         kind:\n\
         \x20 version: \"v0.33.0\"\n\
         \x20 node_image: \"kindest/node:v1.37.0@sha256:{sha}\"\n\
         packer:\n\
         \x20 version: \"v1.15.0\"\n\
         cloud_hypervisor:\n\
         \x20 version: \"v51.0\"\n"
    )
}

fn parse_lock(sha: &str) -> LockFile {
    LockFile::from_yaml_str(&fixture_source(sha))
        .map_err(|error| panic!("fixture lock: {}", error.report()))
        .expect("fixture lock parses")
}

/// A manifest body, its digest, and the OCI config blob it names.
struct Layout {
    /// The manifest bytes.
    manifest: Vec<u8>,
    /// The SHA-256 of `manifest`, which names its blob.
    manifest_digest: String,
    /// The config blob bytes.
    config: Vec<u8>,
    /// The media type recorded in the index.
    platform: String,
}

/// Build the OCI layout for `platform` and candidate `attempt`.
fn build_blobs(platform: &str, attempt: u8) -> Layout {
    let (os, architecture) = platform.split_once('/').expect("platform is os/arch");
    let config = serde_json::to_vec(&json!({
        "os": os,
        "architecture": architecture,
        "config": {},
        "rootfs": {"type": "layers", "diff_ids": []},
    }))
    .expect("config json");
    let config_digest = cache::sha256_hex(&config);
    let manifest = serde_json::to_vec(&json!({
        "schemaVersion": 2,
        "mediaType": "application/vnd.oci.image.manifest.v1+json",
        "annotations": {"fixture.attempt": attempt.to_string()},
        "config": {
            "mediaType": "application/vnd.oci.image.config.v1+json",
            "digest": format!("sha256:{config_digest}"),
            "size": config.len(),
        },
        "layers": [],
    }))
    .expect("manifest json");
    Layout {
        manifest_digest: cache::sha256_hex(&manifest),
        manifest,
        config,
        platform: platform.to_string(),
    }
}

fn write_blob(directory: &Path, bytes: &[u8]) {
    let hex = cache::sha256_hex(bytes);
    let blobs = directory.join("blobs/sha256");
    fs::create_dir_all(&blobs).expect("blobs directory");
    fs::write(blobs.join(hex), bytes).expect("blob");
}

/// Write `layout` into `directory`, returning the locked image entry.
fn write_layout(directory: &Path, layout: &Layout) -> ImageEntry {
    write_blob(directory, &layout.config);
    write_blob(directory, &layout.manifest);
    let (os, architecture) = layout.platform.split_once('/').expect("platform");
    let index = json!({
        "schemaVersion": 2,
        "manifests": [{
            "mediaType": "application/vnd.oci.image.manifest.v1+json",
            "digest": format!("sha256:{}", layout.manifest_digest),
            "size": layout.manifest.len(),
            "platform": {"os": os, "architecture": architecture},
        }],
    });
    fs::write(
        directory.join("index.json"),
        serde_json::to_vec(&index).expect("index json"),
    )
    .expect("index");
    fs::write(
        directory.join("oci-layout"),
        serde_json::to_vec(&json!({"imageLayoutVersion": "1.0.0"})).expect("marker json"),
    )
    .expect("layout marker");
    ImageEntry {
        id: "cluster-api-hypervisor".to_string(),
        cache_path: "oci/cluster-api-hypervisor".to_string(),
        // The recorded reference is tag-less: the cache inventory strips the
        // tag, so the fixture records what `oci_inventory` produces.
        reference: format!(
            "ghcr.io/example/cluster-api-hypervisor@sha256:{}",
            layout.manifest_digest
        ),
        manifest_digest: format!("sha256:{}", layout.manifest_digest),
        platform: layout.platform.clone(),
    }
}

/// A verified cache generation and the lock that describes it.
struct Fixture {
    lock: LockFile,
    directory: PathBuf,
}

/// Build a cache generation whose every digest is genuine.
///
/// The provider manifest digest is fixed by the two fixtures that carry it
/// together: the lock's OCI reference and the layout's manifest blob. The
/// candidate manifests are therefore tried in turn and the lock is pinned to
/// the one the layout actually produced, which keeps the fixture honest — the
/// installer's cache check passes because the bytes match, not because the
/// check is lenient.
fn fixture(root: &Path) -> Fixture {
    for attempt in 0..FIXTURE_ATTEMPTS {
        let layout = build_blobs("linux/amd64", attempt);
        let lock = parse_lock(&layout.manifest_digest);
        let manager = CacheManager::new(root, &lock).expect("cache manager");
        let directory = manager.directory().to_path_buf();
        if directory.exists() {
            fs::remove_dir_all(&directory).expect("clean generation");
        }
        fs::create_dir_all(&directory).expect("generation directory");
        let image = write_layout(&directory.join(&image_entry(&lock).cache_path), &layout);
        let manager = CacheManager::from_inventory(
            root,
            manager.digest(),
            Vec::<ArtifactEntry>::new(),
            vec![image],
        );
        write_generation(&directory, &manager, &lock);
        let problems = manager.verify().expect("verification runs");
        if problems.is_empty() {
            return Fixture { lock, directory };
        }
    }
    panic!("no fixture candidate produced a verifiable generation");
}

fn image_entry(lock: &LockFile) -> ImageEntry {
    lock.oci_images
        .first()
        .map(|image| ImageEntry {
            id: image.id.clone(),
            cache_path: image.cache_path.clone(),
            reference: image.reference.clone(),
            manifest_digest: String::new(),
            platform: image.platform.clone(),
        })
        .expect("the fixture lock names one image")
}

/// Write the generation metadata and completion marker.
fn write_generation(directory: &Path, manager: &CacheManager, lock: &LockFile) {
    let canonical = lock.canonical_json().expect("lock renders canonically");
    cache::write_atomic(&directory.join("lock.json"), &canonical).expect("lock copy");
    write_json(&directory.join("artifacts.json"), manager.artifacts());
    write_json(&directory.join("oci-images.json"), manager.images());
    let mut checksums = String::new();
    for item in manager.artifacts() {
        checksums.push_str(&format!("{}  {}\n", item.sha256, item.cache_path));
    }
    cache::write_atomic(&directory.join("checksums.txt"), checksums.as_bytes()).expect("checksums");
    let marker = CompletionMarker {
        schema_version: cache::CACHE_SCHEMA_VERSION,
        lock_sha256: manager.digest().to_string(),
        artifact_count: manager.artifacts().len(),
        oci_image_count: manager.images().len(),
    };
    write_json(&directory.join("complete.json"), &marker);
}

fn write_json<T: serde::Serialize + ?Sized>(path: &Path, value: &T) {
    let mut rendered = serde_json::to_string_pretty(value).expect("metadata json");
    rendered.push('\n');
    cache::write_atomic(path, rendered.as_bytes()).expect("metadata");
}

fn config(agent_root: &Path) -> Config {
    let source = format!(
        "schema_version: 1\n\
         default_cluster: k8labs\n\
         global:\n\
         \x20 agent_config_dir: {}\n\
         clusters:\n\
         \x20 k8labs:\n\
         \x20   kubernetes_version: v1.37.0\n\
         \x20   control_plane:\n\
         \x20     cpu: 2\n\
         \x20     ram: 2048\n\
         \x20     disk: 20480\n",
        agent_root.display()
    );
    Config::from_yaml_str(&source).expect("fixture configuration")
}

/// The build outputs the installer stages.
fn build_tree(root: &Path) -> PathBuf {
    let build = root.join("build");
    fs::create_dir_all(&build).expect("build directory");
    fs::write(build.join("k8labs-base.qcow2"), b"base image bytes").expect("base image");
    fs::write(
        build.join("k8labs-custom-kernel.qcow2"),
        b"custom kernel image",
    )
    .expect("kernel image");
    fs::write(build.join("fedora-cloud-base.qcow2"), b"upstream").expect("upstream image");
    fs::write(build.join("CLOUDHV.fd"), b"firmware bytes").expect("firmware");
    root.to_path_buf()
}

fn mode(path: &Path) -> u32 {
    use std::os::unix::fs::PermissionsExt as _;
    fs::metadata(path)
        .map(|metadata| metadata.permissions().mode() & 0o777)
        .unwrap_or_else(|error| panic!("{}: {error}", path.display()))
}

/// A runner backed by the real tools for `openssl`, with Kind-network
/// discovery scripted.
///
/// `openssl` is not scripted because certificate generation is what this test
/// proves: the recorder takes over afterwards and answers the `podman` probe.
#[derive(Debug, Clone, Default)]
struct InstallRunner {
    podman_stdout: String,
    openssl: SystemRunner,
}

impl k8labs_core::agent::tls::CommandRunner for InstallRunner {
    fn output(&self, spec: &k8labs_core::exec::CommandSpec) -> Result<String, k8labs_core::Error> {
        k8labs_core::agent::tls::CommandRunner::output(&self.openssl, spec)
    }
}

impl k8labs_core::agent::CommandRunner for InstallRunner {
    fn output(&self, spec: &k8labs_core::exec::CommandSpec) -> Result<String, k8labs_core::Error> {
        if spec.program == std::ffi::OsStr::new("podman") {
            return Ok(self.podman_stdout.clone());
        }
        k8labs_core::agent::tls::CommandRunner::output(&self.openssl, spec)
    }
}

/// Run `install` with the agent environment pointed at `directory`.
fn install_in(
    directory: &Path,
    config: &Config,
    lock: &LockFile,
    options: &InstallOptions,
) -> Result<agent::InstallReport, k8labs_core::Error> {
    let runner = InstallRunner {
        podman_stdout: KIND_NETWORK.to_string(),
        openssl: SystemRunner::new(),
    };
    let runtime = directory.join("runtime");
    fs::create_dir_all(runtime.join("k8snet")).expect("k8netd directory");
    if !runtime.join("bus").exists() {
        fs::write(runtime.join("bus"), b"").expect("dbus socket");
    }
    let previous_runtime = std::env::var_os("XDG_RUNTIME_DIR");
    let previous_config = std::env::var_os("XDG_CONFIG_HOME");
    std::env::set_var("XDG_RUNTIME_DIR", &runtime);
    std::env::set_var("XDG_CONFIG_HOME", directory.join("config"));
    let result = agent::install(&runner, config, lock, options);
    match previous_runtime {
        Some(value) => std::env::set_var("XDG_RUNTIME_DIR", value),
        None => std::env::remove_var("XDG_RUNTIME_DIR"),
    }
    match previous_config {
        Some(value) => std::env::set_var("XDG_CONFIG_HOME", value),
        None => std::env::remove_var("XDG_CONFIG_HOME"),
    }
    result
}

#[test]
fn install_produces_a_complete_hostagent_installation() {
    if !Path::new("/dev/kvm").exists() {
        eprintln!("skipping: /dev/kvm is absent, which the installer requires");
        return;
    }
    let directory = tempfile::tempdir().expect("temp dir");
    let root = directory.path().join("agent");
    let build = build_tree(directory.path());
    let config = config(&root);
    let fixture = fixture(&directory.path().join("cache"));
    let lock = fixture.lock.clone();
    let cloud = directory.path().join("cloud-hypervisor");
    fs::write(&cloud, b"#!/bin/sh\n").expect("cloud-hypervisor stub");

    let options = InstallOptions {
        root: root.clone(),
        cache_root: directory.path().join("cache"),
        build_root: build,
        socket_root: directory.path().join("ch-capi"),
        address_override: None,
        force_tls: false,
    };
    let report =
        install_in(directory.path(), &config, &lock, &options).expect("installation succeeds");

    assert_eq!(report.address.to_string(), ADDRESS);
    assert_eq!(report.cache, fixture.directory);
    assert_eq!(report.image, agent::locked_image(&lock).expect("image"));
    assert_eq!(report.certificates.ca.to_string(), "created");
    assert_eq!(report.certificates.server.to_string(), "created");
    assert_eq!(report.certificates.manager.to_string(), "created");

    let layout = TlsLayout::under(&root);
    for key in layout.private_keys() {
        assert_eq!(mode(key), 0o600, "{} must be 0600", key.display());
    }
    for certificate in [&layout.ca_cert, &layout.server_cert, &layout.manager_cert] {
        assert!(
            certificate.is_file(),
            "{} must exist",
            certificate.display()
        );
    }
    assert_eq!(mode(&layout.directory), 0o700);

    let private_key = root.join("ssh/id_ed25519");
    assert_eq!(mode(&private_key), 0o600);
    let public_key = fs::read_to_string(&report.ssh_public_key).expect("public key");
    assert!(public_key.starts_with("ssh-ed25519 "), "{public_key}");
    assert!(public_key.trim_end().ends_with("k8labs-host-agent"));

    let settings =
        AgentSettings::from_json(&fs::read_to_string(&report.settings).expect("settings"))
            .expect("settings parse");
    assert_eq!(settings.agent_address, ADDRESS);
    assert_eq!(settings.server_name, SERVER_COMMON_NAME);
    assert_eq!(settings.manager_identity, MANAGER_IDENTITY);
    assert_eq!(settings.unit, report.unit.display().to_string());
    assert_eq!(
        settings.ssh_public_key,
        report.ssh_public_key.display().to_string()
    );
    assert_eq!(mode(&report.settings), 0o600);

    assert_eq!(report.manifest.images.len(), 2, "{:?}", report.manifest);
    assert!(report
        .manifest
        .images
        .contains_key("/host-state/images/k8labs-base.qcow2"));
    assert!(report
        .manifest
        .images
        .contains_key("/host-state/images/k8labs-custom-kernel.qcow2"));
    assert_eq!(mode(&report.staged.manifest), 0o600);
    assert!(agent::staging::verify_staged_artifacts(&root)
        .expect("verification runs")
        .is_empty());
    assert!(
        !report
            .staged
            .images
            .join("fedora-cloud-base.qcow2")
            .exists(),
        "the upstream image is never staged"
    );

    let unit_text = fs::read_to_string(&report.unit).expect("unit text");
    assert_eq!(mode(&report.unit), 0o644);
    for expected in [
        "[Unit]\n",
        "[Container]\n",
        "[Service]\n",
        "[Install]\n",
        "Pull=never\n",
        "Network=kind\n",
        "ReadOnly=true\n",
        "NoNewPrivileges=true\n",
        "DropCapability=all\n",
        "Restart=always\n",
        "RestartSec=3\n",
        "WantedBy=default.target\n",
        "Volume=/dev/kvm:/dev/kvm:rw\n",
        "--tls-cert-dir=/tls/server --client-ca=/tls/ca/ca.crt",
        "--kvm=/dev/kvm",
    ] {
        assert!(
            unit_text.contains(expected),
            "missing {expected:?} in {unit_text}"
        );
    }
    assert!(
        unit_text.contains(&format!("IP={ADDRESS}\n")),
        "{unit_text}"
    );
    assert!(
        unit_text.contains(&format!("Image={}\n", report.image)),
        "{unit_text}"
    );

    let commands = OpensslCommands::new("openssl");
    let sans = agent::tls::certificate_sans(&SystemRunner::new(), &commands, &layout.server_cert)
        .expect("SANs");
    assert!(sans.contains(&format!("IP Address:{ADDRESS}")), "{sans}");
    assert!(sans.contains("DNS:hypervisor-agent"), "{sans}");
    let manager_sans =
        agent::tls::certificate_sans(&SystemRunner::new(), &commands, &layout.manager_cert)
            .expect("SANs");
    assert!(manager_sans.contains(MANAGER_IDENTITY), "{manager_sans}");

    // A second install reuses every artifact and every certificate.
    let again = install_in(directory.path(), &config, &lock, &options).expect("second install");
    assert_eq!(again.certificates.ca.to_string(), "reused");
    assert_eq!(again.certificates.server.to_string(), "reused");
    assert_eq!(again.certificates.manager.to_string(), "reused");
    assert_eq!(
        fs::read_to_string(&again.ssh_public_key).expect("public key"),
        public_key
    );
    assert_eq!(
        fs::read_to_string(&again.unit).expect("unit"),
        unit_text,
        "the rendered unit is stable"
    );
}
