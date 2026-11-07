//! The `--json`, `--quiet`, and slow-operation contract of the real binary.
//!
//! These tests run the executable the way a machine consumer does: they capture
//! the two streams and parse them. Nothing here reaches the network, a registry,
//! a container runtime, or a Kubernetes cluster.

use std::fs;
use std::path::PathBuf;

use assert_cmd::cargo::CommandCargoExt;
use assert_cmd::prelude::OutputAssertExt;
use predicates::prelude::*;
use serde_json::Value;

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

/// The digest `scripts/lock.py` computes for [`EMPTY_LOCK`].
fn empty_lock_digest() -> String {
    k8labs_core::cache::lock_digest(
        &k8labs_core::lock::LockFile::from_yaml_str(EMPTY_LOCK).expect("lock parses"),
    )
    .expect("digest")
}

/// A directory holding one test's configuration, lock, and cache root.
struct Fixture {
    _directory: tempfile::TempDir,
    config: PathBuf,
    cache: PathBuf,
}

impl Fixture {
    /// A fixture whose lock pins no artifact and no image, so `populate`
    /// touches the network not at all.
    fn new() -> Self {
        let directory = tempfile::tempdir().expect("temp dir");
        let lock = directory.path().join("versions.lock.yaml");
        let cache = directory.path().join("cache");
        fs::write(&lock, EMPTY_LOCK).expect("write lock");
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
            cache,
        }
    }

    fn binary(&self) -> std::process::Command {
        let mut command = std::process::Command::cargo_bin("k8labs").expect("the binary builds");
        command.args(["--config", self.config.to_str().expect("utf-8 path")]);
        command
    }

    /// The generation directory the empty lock selects.
    fn generation(&self) -> PathBuf {
        self.cache.join("locks").join(empty_lock_digest())
    }
}

/// Every non-empty line of `stdout` that is not part of the trailing
/// multi-line summary, parsed as one JSON object.
///
/// `--json` promises one event per line, but the command's own report stays a
/// single document for a consumer that wants the counters. The summary is
/// pretty-printed, so its opening brace is followed by a newline rather than by
/// a quoted key, while every event starts with `{"`.
fn json_lines(stdout: &[u8]) -> Vec<Value> {
    let text = String::from_utf8(stdout.to_vec()).expect("stdout is UTF-8");
    let mut events = Vec::new();
    for line in text.lines() {
        if !line.starts_with("{\"") {
            // The trailing summary is pretty-printed, so its opening brace is
            // followed by a newline rather than by a quoted key.
            continue;
        }
        let value: Value = serde_json::from_str(line)
            .unwrap_or_else(|error| panic!("line is not JSON ({error}): {line:?}"));
        assert!(value.is_object(), "line is not an object: {line:?}");
        events.push(value);
    }
    events
}

#[test]
fn json_populate_emits_one_parseable_object_per_line() {
    let fixture = Fixture::new();
    let output = fixture
        .binary()
        .args(["--json", "cache", "populate"])
        .output()
        .expect("binary runs");
    assert!(
        output.status.success(),
        "stderr: {}",
        String::from_utf8_lossy(&output.stderr)
    );
    let events = json_lines(&output.stdout);
    assert!(
        events.len() >= 4,
        "expected the populate events: {events:?}"
    );
    for event in &events {
        assert_eq!(event["schema"], "k8labs.progress");
        assert_eq!(event["schema_version"], 1);
        assert_eq!(event["origin"], "k8labs");
        assert!(event["event"].is_string());
        assert!(event["operation"].is_string());
    }
    // The download bar starts first and the operation ends last.
    let start = events
        .iter()
        .find(|event| event["event"] == "operation_start")
        .expect("an operation starts");
    assert_eq!(start["operation"], "cache download");
    assert_eq!(start["phase"], "start");
    let last = events.last().expect("an end event exists");
    assert_eq!(last["event"], "operation_end");
    assert_eq!(last["outcome"], "ok");
    assert_eq!(last["operation"], "cache populate");
    assert!(last["duration_ms"].is_u64());
    // The counters follow the event stream as one document.
    let stdout = String::from_utf8(output.stdout.clone()).expect("utf8");
    assert!(
        stdout.contains("\"downloaded_artifacts\""),
        "the summary is missing: {stdout}"
    );
}

#[test]
fn json_cache_download_events_keep_the_expected_order() {
    let fixture = Fixture::new();
    let output = fixture
        .binary()
        .args(["--json", "cache", "populate"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let events = json_lines(&output.stdout);
    let downloads: Vec<&Value> = events
        .iter()
        .filter(|event| event["operation"] == "cache download")
        .collect();
    assert!(downloads
        .iter()
        .any(|event| event["event"] == "operation_start"));
    assert_eq!(downloads.last().expect("finish")["event"], "operation_end");
    let pulls: Vec<&Value> = events
        .iter()
        .filter(|event| event["operation"] == "cache pull")
        .collect();
    assert!(pulls
        .iter()
        .any(|event| event["event"] == "operation_start"));
    assert_eq!(pulls.last().expect("finish")["event"], "operation_end");
    // The artifacts are reported before the images, which is the order they run.
    let download_end = events
        .iter()
        .position(|event| {
            event["operation"] == "cache download" && event["event"] == "operation_end"
        })
        .expect("downloads finish");
    let pull_start = events
        .iter()
        .position(|event| event["operation"] == "cache pull" && event["event"] == "operation_start")
        .expect("pulls start");
    assert!(download_end < pull_start, "events: {events:?}");
    // The generation is genuinely complete: the marker is the commit point.
    assert!(fixture.generation().join("complete.json").is_file());
}

#[test]
fn quiet_emits_neither_progress_nor_info() {
    let fixture = Fixture::new();
    let output = fixture
        .binary()
        .args(["--quiet", "cache", "populate"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    assert!(
        output.stdout.is_empty(),
        "stdout must be silent: {:?}",
        String::from_utf8_lossy(&output.stdout)
    );
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(
        !stderr.contains("artifact cache ready"),
        "info chatter leaked: {stderr}"
    );
    assert!(!stderr.contains('['), "a bar leaked: {stderr}");
    assert!(
        !stderr.contains('\r'),
        "a carriage return leaked: {stderr:?}"
    );
}

#[test]
fn progress_is_suppressed_under_json() {
    let fixture = Fixture::new();
    let output = fixture
        .binary()
        .args(["--json", "cache", "populate"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(
        !stderr.contains("artifact cache ready"),
        "human progress leaked to stderr: {stderr}"
    );
    assert!(!stderr.contains('\r'), "a bar leaked: {stderr:?}");
    let stdout = String::from_utf8_lossy(&output.stdout);
    assert!(
        !stdout.contains('\r'),
        "a bar reached the event stream: {stdout:?}"
    );
    // Every stdout line is an event, never a human report.
    for event in json_lines(&output.stdout) {
        assert!(event.get("schema").is_some());
    }
}

#[test]
fn a_slow_operation_is_reported_past_the_threshold() {
    let fixture = Fixture::new();
    let output = fixture
        .binary()
        .env("K8LABS_SLOW_OPERATION_SECONDS", "0")
        .args(["--quiet", "cache", "populate"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(
        stderr.contains("slow operation: cache populate took"),
        "the warning is missing: {stderr}"
    );
    assert!(stderr.contains("threshold 0ms"), "{stderr}");
}

#[test]
fn a_fast_threshold_reports_no_slow_operation() {
    let fixture = Fixture::new();
    let output = fixture
        .binary()
        .env("K8LABS_SLOW_OPERATION_SECONDS", "3600")
        .args(["--quiet", "cache", "populate"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let stderr = String::from_utf8_lossy(&output.stderr);
    assert!(
        !stderr.contains("slow operation"),
        "an operation under the threshold was reported as slow: {stderr}"
    );
}

#[test]
fn human_mode_keeps_stdout_for_the_report() {
    let fixture = Fixture::new();
    let output = fixture
        .binary()
        .args(["cache", "populate"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let stdout = String::from_utf8_lossy(&output.stdout);
    assert!(stdout.contains("artifact cache ready"), "{stdout}");
    assert!(!stdout.contains('\r'), "a bar reached stdout: {stdout:?}");
}

#[test]
fn json_operation_errors_are_reported_on_the_stream() {
    let fixture = Fixture::new();
    // A second populate with `--offline` fails before any work starts: the
    // command's own error stays programmatic, and the failure is on stderr.
    fixture
        .binary()
        .args(["--json", "--offline", "cache", "populate"])
        .assert()
        .failure()
        .code(1)
        .stdout(predicate::str::is_empty())
        .stderr(predicate::str::contains("OFFLINE=1 forbids"));
}

#[test]
fn json_cluster_list_reports_one_document() {
    let fixture = Fixture::new();
    // `cluster list` is a read-only verb: its `--json` report is one document,
    // and no progress line may be interleaved with it.
    let output = fixture
        .binary()
        .args(["--json", "cluster", "list"])
        .output()
        .expect("binary runs");
    assert!(output.status.success());
    let stdout = String::from_utf8_lossy(&output.stdout);
    let report: Value = serde_json::from_str(&stdout).expect("one JSON document");
    assert!(report.as_array().is_some(), "{stdout}");
}

#[test]
fn cluster_up_json_reports_the_lifecycle_phases() {
    let directory = tempfile::tempdir().expect("temp dir");
    let fixture = Fixture::new();
    let kind = directory.path().join("kind.yaml");
    fs::write(&kind, "kind: Cluster\nname: k8labs-mgmt\n").expect("write kind config");
    // Point the fixture at a Kind file that exists, so the run reaches the
    // phase reporting before it fails on the cache it does not have.
    let config = fs::read_to_string(&fixture.config).expect("read config");
    let config = config.replace(
        "management:\n",
        &format!("management:\n  kind_config: {}\n", kind.display()),
    );
    fs::write(&fixture.config, config).expect("rewrite config");
    let output = fixture
        .binary()
        .args(["--json", "cluster", "up", "--restore", "fresh", "-y"])
        .output()
        .expect("binary runs");
    assert!(
        !output.status.success(),
        "an absent cache must fail the run"
    );
    let events = json_lines(&output.stdout);
    let operations: Vec<&str> = events
        .iter()
        .filter_map(|event| event["operation"].as_str())
        .collect();
    assert!(
        operations.contains(&"cluster inputs"),
        "the inputs phase must be on the stream: {operations:?}"
    );
    let inputs: Vec<&Value> = events
        .iter()
        .filter(|event| event["operation"] == "cluster inputs")
        .collect();
    let start = inputs
        .iter()
        .find(|event| event["event"] == "operation_start")
        .expect("the inputs phase starts");
    assert_eq!(start["phase"], "start");
    assert_eq!(inputs.last().expect("end")["event"], "operation_error");
}

#[test]
fn cluster_down_json_reports_the_lock_phase() {
    let fixture = Fixture::new();
    // `down` fails on the missing inputs it needs, but the lock phase is
    // reported before that, which is what the stream has to survive.
    let output = fixture
        .binary()
        .args(["--json", "cluster", "down"])
        .output()
        .expect("binary runs");
    let events = json_lines(&output.stdout);
    let phases: Vec<&Value> = events
        .iter()
        .filter(|event| event["operation"] == "cluster inputs")
        .collect();
    assert!(!phases.is_empty(), "events: {events:?}");
    assert!(phases
        .iter()
        .any(|event| event["event"] == "operation_start" && event["phase"] == "start"));
    // The run fails after the lock, on the cache it is missing while another
    // test's `populate` may be holding the lock; either way the phase is
    // closed by exactly one terminal event.
    let terminal = phases.last().expect("the phase closes");
    assert!(
        matches!(
            terminal["event"].as_str(),
            Some("operation_end" | "operation_error")
        ),
        "the phase must close: {terminal}"
    );
    let terminals = phases
        .iter()
        .filter(|event| {
            matches!(
                event["event"].as_str(),
                Some("operation_end" | "operation_error")
            )
        })
        .count();
    assert_eq!(terminals, 1, "exactly one terminal event: {phases:?}");
}
