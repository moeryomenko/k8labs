//! Cache lifecycle integration tests.
//!
//! These exercise the real `k8labs` binary against a temporary cache root, so
//! they cover configuration loading, the lock digest, the on-disk layout, and
//! error rendering end to end. No test reaches the network, a registry, or a
//! Kubernetes cluster.
//!
//! The fixture configuration pins `cache_root` at a temp directory and a
//! `versions.lock.yaml` with no artifacts and no images, which makes the
//! populated generation small and the checks exact.

use std::fs;
use std::path::PathBuf;

use assert_cmd::cargo::CommandCargoExt;
use assert_cmd::prelude::OutputAssertExt;
use predicates::prelude::*;
use serde_json::json;

/// The digest `scripts/lock.py` computes for [`EMPTY_LOCK`].
const EMPTY_LOCK: &str = "\
schema_version: 2
platform: linux/amd64
fedora:
  release: \"44\"
  kernel: \"7.3.0-65.fc46\"
kubernetes:
  version: v1.37.0
  cri_o: v1.37.0
  crun: 1.29.1
  cni_plugins: v1.9.1
cilium:
  version: v1.20.2
  gateway_api: v1.6.2
cluster_api:
  version: v1.14.2
cert_manager:
  version: v1.21.2
  manifest:
    url: \"https://github.com/cert-manager/cert-manager/releases/download/v1.21.2/cert-manager.yaml\"
    sha256: \"e03b668ec8675214af6b0a671699d088f2601fa3878e0dbe1b41d3feafd1879f\"
cluster_api_hypervisor:
  version: v0.3.17
  commit: \"9633fede2b0f6c5cec40a93f935e9ae823768a99\"
  source:
    url: \"https://codeload.github.com/moeryomenko/cluster-api-hypervisor/tar.gz/refs/tags/v0.3.17\"
    sha256: \"160687cc486f37429e7f2e4aa06576fe94f819a5e8446d1735e0c6edb12091b4\"
  image:
    reference: \"ghcr.io/moeryomenko/cluster-api-hypervisor@sha256:1bed4cf9a104e71c26a74fe89aa152fd600b6804f7b3959cf100d0124f079a10\"
    platform: linux/amd64
oci_images: []
artifacts: []
guest_upgrade_artifacts: []
kind:
  version: v0.33.0
  node_image: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"
packer:
  version: v1.16.1
cloud_hypervisor:
  version: v53.0
";

/// A directory holding one test's configuration, lock, and cache root.
struct Fixture {
    /// Owns the temporary directory for the lifetime of the fixture.
    _directory: tempfile::TempDir,
    config: PathBuf,
    lock: PathBuf,
    cache: PathBuf,
}

impl Fixture {
    fn new() -> Self {
        Self::build(EMPTY_LOCK)
    }

    /// A fixture whose lock pins one artifact that already exists in the
    /// generation, so tests can populate without any network access.
    ///
    /// `populate` becomes a no-op for it: the artifact is installed with the
    /// locked digest before the run, and the download step recognises it as
    /// already verified.
    fn with_sample_artifact() -> Self {
        let fixture = Self::build(EMPTY_LOCK);
        let text = lock_with_artifacts(&sample_artifact_body("https://example.com/sample.yaml"));
        let generation = fixture.selected_generation(&text);
        fs::write(&fixture.lock, &text).expect("rewrite lock");
        let artifact = generation.join("manifests/sample.yaml");
        fs::create_dir_all(artifact.parent().expect("parent")).expect("artifact dir");
        fs::write(&artifact, b"abc").expect("seed artifact");
        fixture
    }

    fn build(lock_text: &str) -> Self {
        let directory = tempfile::tempdir().expect("temp dir");
        let lock = directory.path().join("versions.lock.yaml");
        let cache = directory.path().join("cache");
        fs::write(&lock, lock_text).expect("write lock");
        let manifest = directory.path().join("cluster.yaml");
        fs::write(&manifest, "apiVersion: v1\nkind: List\nitems: []\n").expect("write manifest");
        let config = directory.path().join("k8labs.yaml");
        fs::write(
            &config,
            format!(
                "schema_version: 1\n\
                 default_cluster: k8labs\n\
                 global:\n\
                 \x20 cache_root: {cache}\n\
                 management:\n\
                 \x20 lock_file: {lock}\n\
                 clusters:\n\
                 \x20 k8labs:\n\
                 \x20   manifest: {manifest}\n\
                 \x20   kubernetes_version: v1.37.0\n\
                 \x20   control_plane:\n\
                 \x20     cpu: 2\n\
                 \x20     ram: 2048\n\
                 \x20     disk: 20480\n",
                cache = cache.display(),
                lock = lock.display(),
                manifest = manifest.display(),
            ),
        )
        .expect("write configuration");
        Self {
            _directory: directory,
            config,
            lock,
            cache,
        }
    }

    fn binary(&self) -> std::process::Command {
        let mut command = std::process::Command::cargo_bin("k8labs").expect("the binary builds");
        command.args(["--config", self.config.to_str().expect("utf-8 path")]);
        command
    }

    /// Directory of the generation selected by the fixture lock.
    fn generation(&self) -> PathBuf {
        let locks = self.cache.join("locks");
        let mut entries = fs::read_dir(&locks)
            .expect("lock generations exist")
            .map(|entry| entry.expect("entry").path())
            .filter(|path| path.is_dir());
        let generation = entries.next().expect("one generation exists");
        assert!(entries.next().is_none(), "exactly one generation exists");
        generation
    }

    /// The generation directory the given lock text selects, computed without
    /// running the binary so a test can seed files before the first run.
    fn selected_generation(&self, text: &str) -> PathBuf {
        let lock = k8labs_core::lock::LockFile::from_yaml_str(text).expect("lock parses");
        let digest = k8labs_core::cache::lock_digest(&lock).expect("digest");
        self.cache.join("locks").join(digest)
    }
}

/// Replace the empty `artifacts: []` list with `body`.
///
/// `str::replace` rewrites every match, and the lock has a second empty list
/// (`guest_upgrade_artifacts: []`), so the anchor keeps the replacement to the
/// first line.
fn lock_with_artifacts(body: &str) -> String {
    EMPTY_LOCK.replacen("\nartifacts: []\n", &format!("\nartifacts:\n{body}"), 1)
}

/// The sample artifact body, pre-installed by [`Fixture::new`] with the digest
/// of `abc`.
fn sample_artifact_body(url: &str) -> String {
    format!(
        "  - id: sample\n\
         \x20   cache_path: manifests/sample.yaml\n\
         \x20   sha256: \"ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad\"\n\
         \x20   url: \"{url}\"\n"
    )
}

#[test]
fn populate_with_the_offline_variable_creates_nothing() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .env("OFFLINE", "1")
        .args(["cache", "populate"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains(
            "OFFLINE=1 forbids cache population",
        ))
        .stderr(predicate::str::contains("panicked").not());
    assert!(
        !fixture.cache.exists() || !fixture.cache.join("locks").exists(),
        "offline populate must not create a generation"
    );
}

#[test]
fn populate_with_the_offline_flag_creates_nothing() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["--offline", "cache", "populate"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains(
            "OFFLINE=1 forbids cache population",
        ));
    assert!(!fixture.cache.join("locks").exists());
}

#[test]
fn populate_writes_the_python_compatible_layout() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    let generation = fixture.generation();
    for name in [
        "lock.json",
        "artifacts.json",
        "oci-images.json",
        "checksums.txt",
        "complete.json",
    ] {
        assert!(generation.join(name).is_file(), "missing {name}");
    }
    let marker: serde_json::Value =
        serde_json::from_str(&fs::read_to_string(generation.join("complete.json")).expect("read"))
            .expect("marker is JSON");
    assert_eq!(marker["schema_version"], 1);
    assert_eq!(marker["artifact_count"], 0);
    assert_eq!(marker["oci_image_count"], 0);
    assert_eq!(
        marker["lock_sha256"],
        generation
            .file_name()
            .expect("name")
            .to_str()
            .expect("utf-8")
    );
    // `lock.json` is the canonical rendering the Python tooling compares against.
    let lock = fs::read_to_string(generation.join("lock.json")).expect("read lock.json");
    assert!(lock.ends_with("}\n"), "canonical JSON ends with a newline");
    assert!(!lock.contains(": "), "canonical separators have no spaces");
    assert_eq!(
        fs::read_to_string(generation.join("checksums.txt")).expect("read"),
        ""
    );
    assert_eq!(
        fs::read_to_string(generation.join("artifacts.json")).expect("read"),
        "[]\n"
    );
}

#[test]
fn verify_accepts_a_populated_generation() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .success()
        .stdout(predicate::str::contains("artifact cache ready"))
        .stdout(predicate::str::contains(
            "pins 0 artifact(s) and 0 OCI image(s)",
        ));
}

#[test]
fn verify_reports_json() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    let output = fixture
        .binary()
        .args(["cache", "verify", "--output", "json"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let report: serde_json::Value = serde_json::from_slice(&output.stdout).expect("JSON stdout");
    assert_eq!(report["ok"], true);
    assert_eq!(report["artifacts"], 0);
    assert_eq!(report["problems"], json!([]));
}

#[test]
fn verify_refuses_a_missing_generation() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .failure()
        .code(1)
        .stderr(predicate::str::contains("cache directory is missing"))
        .stderr(predicate::str::contains("panicked").not());
    assert!(
        !fixture.cache.join("locks").exists(),
        "verify must not create"
    );
}

#[test]
fn verify_reports_a_missing_completion_marker() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    fs::remove_file(fixture.generation().join("complete.json")).expect("remove marker");
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .failure()
        .stderr(predicate::str::contains(
            "missing cache metadata: complete.json",
        ));
}

#[test]
fn verify_reports_a_missing_artifact() {
    let fixture = Fixture::with_sample_artifact();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    let artifact = fixture.generation().join("manifests/sample.yaml");
    assert_eq!(fs::read(&artifact).expect("artifact"), b"abc");
    fs::remove_file(&artifact).expect("remove artifact");
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .failure()
        .stderr(predicate::str::contains(
            "missing artifact: sample (manifests/sample.yaml)",
        ));
}

#[test]
fn verify_reports_a_checksum_mismatch() {
    let fixture = Fixture::with_sample_artifact();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    fs::write(
        fixture.generation().join("manifests/sample.yaml"),
        b"tampered",
    )
    .expect("tamper artifact");
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .failure()
        .stderr(predicate::str::contains(
            "checksum mismatch: sample (manifests/sample.yaml)",
        ));
}

#[test]
fn verify_reports_an_inventory_that_disagrees_with_the_lock() {
    let fixture = Fixture::with_sample_artifact();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    // Valid JSON of the right shape, but a different inventory.
    fs::write(fixture.generation().join("artifacts.json"), "[]\n").expect("corrupt inventory");
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .failure()
        .stderr(predicate::str::contains(
            "artifacts.json does not match the active lock inventory",
        ));
}

#[test]
fn verify_reports_malformed_metadata() {
    let fixture = Fixture::with_sample_artifact();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    fs::write(fixture.generation().join("artifacts.json"), "not json").expect("corrupt inventory");
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .failure()
        .stderr(predicate::str::contains("invalid artifacts.json"));
}

#[test]
fn verify_reports_an_invalid_oci_layout() {
    let lock = EMPTY_LOCK.replace(
        "oci_images: []",
        "oci_images:\n\
         \x20 - id: kind-node\n\
         \x20   cache_path: oci/kind-node\n\
         \x20   reference: \"kindest/node:v1.37.0@sha256:1aac8018c42eb5d48fae5be507caaee789fc6d9b9b3f560359dd4157ac00d4f6\"\n\
         \x20   platform: linux/amd64\n",
    );
    let fixture = Fixture::build(&lock);
    // Seed the metadata and a broken layout directly: `verify` must reject it
    // without any registry pull, which is the behaviour under test.
    let directory = fixture.selected_generation(&lock);
    let layout = directory.join("oci/kind-node");
    fs::create_dir_all(&layout).expect("layout dir");
    fs::write(
        layout.join("oci-layout"),
        "{\"imageLayoutVersion\":\"9.9.9\"}\n",
    )
    .expect("bad marker");
    fs::write(layout.join("index.json"), "{\"manifests\":[]}\n").expect("bad index");
    let parsed = k8labs_core::lock::LockFile::from_yaml_str(&lock).expect("lock parses");
    let manager = k8labs_core::cache::CacheManager::new(&fixture.cache, &parsed).expect("manager");
    k8labs_core::cache::write_metadata(&directory, &manager, &parsed).expect("seed metadata");
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .failure()
        .stderr(predicate::str::contains(
            "invalid OCI layout marker for kind-node",
        ))
        .stderr(predicate::str::contains(
            "OCI index for kind-node must contain exactly one manifest",
        ));
}

#[test]
fn prune_removes_generations_that_the_active_lock_does_not_select() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    let stale = fixture.cache.join("locks").join("0".repeat(64));
    fs::create_dir_all(&stale).expect("stale generation");
    fs::write(stale.join("stale"), "old").expect("stale file");

    fixture
        .binary()
        .args(["cache", "prune", "--dry-run"])
        .assert()
        .success()
        .stdout(predicate::str::contains("would remove locks/"));
    assert!(stale.is_dir(), "a dry run removes nothing");

    fixture
        .binary()
        .args(["cache", "prune"])
        .assert()
        .success()
        .stdout(predicate::str::contains("removed locks/"));
    assert!(!stale.exists(), "the stale generation is gone");
    assert!(fixture.generation().is_dir(), "the active generation stays");
    fixture
        .binary()
        .args(["cache", "verify"])
        .assert()
        .success();
}

#[test]
fn prune_on_an_empty_cache_is_a_no_op() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["cache", "prune"])
        .assert()
        .success()
        .stdout(predicate::str::contains("no stale cache generations"));
    assert!(
        !fixture.cache.join("locks").exists()
            || fs::read_dir(fixture.cache.join("locks"))
                .expect("read")
                .next()
                .is_none()
    );
}

#[test]
fn verify_uses_the_lock_digest_as_the_generation_name() {
    let fixture = Fixture::new();
    fixture
        .binary()
        .args(["cache", "populate"])
        .assert()
        .success();
    let generation = fixture.generation();
    let name = generation
        .file_name()
        .expect("name")
        .to_str()
        .expect("utf-8");
    assert_eq!(name.len(), 64, "the name is a SHA-256 digest: {name}");
    assert!(
        name.chars().all(|character| character.is_ascii_hexdigit()),
        "the name is hexadecimal: {name}"
    );
    assert_eq!(
        generation.parent(),
        Some(fixture.cache.join("locks").as_path())
    );
}
