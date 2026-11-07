//! End-to-end tests for `k8labs snapshot list`, `prune`, `delete`, and `verify`.
//!
//! The store is built in a temporary directory and pointed at through the
//! fixture configuration's `global.snapshot_dir`, so every test runs the real
//! binary against a real snapshot tree and no host state is touched.

use std::fs;
use std::path::{Path, PathBuf};

use assert_cmd::cargo::CommandCargoExt;
use assert_cmd::prelude::OutputAssertExt;
use predicates::prelude::*;

fn binary() -> std::process::Command {
    std::process::Command::cargo_bin("k8labs").expect("the k8labs binary builds")
}

fn repository_root() -> PathBuf {
    Path::new(env!("CARGO_MANIFEST_DIR"))
        .parent()
        .expect("crate lives inside the workspace")
        .to_path_buf()
}

/// A lab directory holding a configuration that points the snapshot store at
/// `snapshots/`.
struct Lab {
    root: tempfile::TempDir,
    config: PathBuf,
    snapshots: PathBuf,
}

impl Lab {
    fn new(snapshots: &str) -> Self {
        let root = tempfile::tempdir().expect("temp dir");
        let repository = repository_root();
        let example =
            fs::read_to_string(repository.join("k8labs.yaml")).expect("example configuration");
        let manifest = repository.join("capi/cluster.yaml");
        let lock = repository.join("versions.lock.yaml");
        let store = root.path().join("snapshots");
        let rewritten = example
            .replace(
                "manifest: capi/cluster.yaml",
                &format!("manifest: {}", manifest.display()),
            )
            .replace(
                "lock_file: versions.lock.yaml",
                &format!("lock_file: {}", lock.display()),
            )
            .replace(
                "snapshot_dir: ~/.local/state/k8labs/snapshots",
                &format!("snapshot_dir: {}", store.display()),
            )
            .replace(
                "agent_config_dir: ~/.config/k8labs/host-agent",
                &format!(
                    "agent_config_dir: {}",
                    root.path().join("host-agent").display()
                ),
            )
            .replace(
                "lock_dir: ~/.local/state/k8labs/locks",
                &format!("lock_dir: {}", root.path().join("locks").display()),
            );
        let config = root.path().join("k8labs.yaml");
        fs::write(&config, with_snapshots(&rewritten, snapshots)).expect("write fixture");
        Self {
            root,
            config,
            snapshots: store,
        }
    }

    /// The cluster directory of the store.
    fn cluster_dir(&self) -> PathBuf {
        self.snapshots.join("k8labs")
    }

    /// The published snapshot directory for `id`.
    fn snapshot_dir(&self, id: &str) -> PathBuf {
        self.cluster_dir().join("snapshots").join(id)
    }

    /// Create a complete snapshot, newest last.
    fn snapshot(&self, id: &str, created_at: u64) {
        let directory = self.snapshot_dir(id);
        fs::create_dir_all(&directory).expect("snapshot");
        fs::write(directory.join("etcd.db"), format!("etcd for {id}")).expect("etcd");
        fs::write(directory.join("kind-config.yaml"), b"kind: Cluster\n").expect("config");
        fs::write(directory.join("capi-state.yaml"), b"items: []\n").expect("capi");
        fs::write(
            directory.join("journal.json"),
            serde_json::json!({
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
            })
            .to_string(),
        )
        .expect("journal");
        let files: Vec<serde_json::Value> = [
            "etcd.db",
            "kind-config.yaml",
            "capi-state.yaml",
            "journal.json",
        ]
        .iter()
        .map(|name| {
            serde_json::json!({
                "name": name,
                "size": fs::metadata(directory.join(name)).expect("metadata").len(),
                "sha256": digest(&directory.join(name)),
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
                "config_sha256": digest(&directory.join("kind-config.yaml"))
            },
            "restore_path": "etcd",
            "files": files,
            "vm_disks": [],
            "dependencies": [],
            "restores": [],
            "note": null
        });
        fs::write(
            directory.join("metadata.json"),
            serde_json::to_vec_pretty(&metadata).expect("json"),
        )
        .expect("metadata");
    }

    /// Point `current` at `id`.
    fn set_current(&self, id: &str) {
        let link = self.cluster_dir().join("current");
        let _ = fs::remove_file(&link);
        std::os::unix::fs::symlink(Path::new("snapshots").join(id), &link).expect("current link");
    }

    /// Run `k8labs` against this lab's configuration.
    fn run(&self, arguments: &[&str]) -> std::process::Command {
        let mut command = binary();
        command
            .current_dir(&self.root)
            .arg("--config")
            .arg(&self.config);
        for argument in arguments {
            command.arg(argument);
        }
        command
    }
}

/// Replace the example's `snapshots` block with the one a test names.
///
/// The example ships a block already; the test rewrites its `retention:` body
/// so a second top-level key is never added.
fn with_snapshots(configuration: &str, block: &str) -> String {
    const ANCHOR: &str = "snapshots:\n";
    let Some(start) = configuration.find(ANCHOR) else {
        return configuration.to_string();
    };
    let rest = &configuration[start + ANCHOR.len()..];
    // The block ends at the first blank line or the next top-level key.
    let end = rest.find("\n\n").map_or(rest.len(), |index| index + 1);
    let mut body = String::from(ANCHOR);
    for line in block.lines() {
        body.push_str("  ");
        body.push_str(line);
        body.push('\n');
    }
    format!("{}{body}{}", &configuration[..start], &rest[end..])
}

/// SHA-256 of a file, lowercase hexadecimal.
fn digest(path: &Path) -> String {
    k8labs_core::cache::sha256_file(path).expect("digest")
}

#[test]
fn snapshot_list_shows_size_age_and_the_current_marker() {
    let lab = Lab::new("retention:\n  keep: 3\n");
    lab.snapshot("2026-11-02T17-30-06Z", 1_793_640_606);
    lab.snapshot("2026-11-02T21-12-29Z", 1_793_653_949);
    lab.set_current("2026-11-02T21-12-29Z");

    lab.run(&["snapshot", "list"])
        .assert()
        .success()
        .stdout(predicate::str::contains("2 snapshot(s) for k8labs"))
        .stdout(predicate::str::contains("* 2026-11-02T21-12-29Z"))
        .stdout(predicate::str::contains("complete"))
        .stdout(predicate::str::contains(" B "))
        .stdout(predicate::str::contains(" 405 B "))
        .stdout(predicate::str::contains("current"))
        .stdout(predicate::str::contains(
            "`current` -> snapshots/2026-11-02T21-12-29Z",
        ));
}

#[test]
fn snapshot_list_reports_a_dangling_current_link() {
    let lab = Lab::new("retention:\n  keep: 3\n");
    lab.snapshot("2026-11-02T17-30-06Z", 1_793_640_606);
    let link = lab.cluster_dir().join("current");
    fs::create_dir_all(lab.cluster_dir()).expect("cluster dir");
    std::os::unix::fs::symlink(Path::new("snapshots").join("2026-01-01T00-00-00Z"), &link)
        .expect("dangling link");

    lab.run(&["snapshot", "list"])
        .assert()
        .success()
        .stdout(predicate::str::contains("`current` is dangling"))
        .stdout(predicate::str::contains("not published"));
}

#[test]
fn snapshot_prune_dry_run_reports_bytes_and_deletes_nothing() {
    let lab = Lab::new("retention:\n  keep: 1\n");
    for (index, id) in [
        "2026-11-02T17-30-06Z",
        "2026-11-02T17-31-21Z",
        "2026-11-02T21-12-29Z",
    ]
    .into_iter()
    .enumerate()
    {
        lab.snapshot(id, 1_793_640_606 + index as u64);
    }
    lab.set_current("2026-11-02T21-12-29Z");

    lab.run(&["snapshot", "prune", "--dry-run"])
        .assert()
        .success()
        .stdout(predicate::str::contains("would keep 1 recent snapshot(s)"))
        .stdout(predicate::str::contains("would delete 2 snapshot(s)"))
        .stdout(predicate::str::contains("reclaimable"));
    for id in [
        "2026-11-02T17-30-06Z",
        "2026-11-02T17-31-21Z",
        "2026-11-02T21-12-29Z",
    ] {
        assert!(lab.snapshot_dir(id).is_dir(), "{id} must survive a dry run");
    }

    // The global `--dry-run` flag means the same thing.
    lab.run(&["--dry-run", "snapshot", "prune"])
        .assert()
        .success()
        .stdout(predicate::str::contains("would delete 2 snapshot(s)"));
    assert!(lab.snapshot_dir("2026-11-02T17-30-06Z").is_dir());
}

#[test]
fn snapshot_prune_applies_retention_and_keeps_current() {
    let lab = Lab::new("retention:\n  keep: 2\n");
    for (index, id) in [
        "2026-11-02T17-30-06Z",
        "2026-11-02T17-31-21Z",
        "2026-11-02T20-27-17Z",
        "2026-11-02T21-12-29Z",
    ]
    .into_iter()
    .enumerate()
    {
        lab.snapshot(id, 1_793_640_606 + index as u64);
    }
    lab.set_current("2026-11-02T21-12-29Z");

    lab.run(&["snapshot", "prune"])
        .assert()
        .success()
        .stdout(predicate::str::contains("kept 2 recent snapshot(s)"))
        .stdout(predicate::str::contains("deleted 2 snapshot(s)"));
    assert!(!lab.snapshot_dir("2026-11-02T17-30-06Z").is_dir());
    assert!(!lab.snapshot_dir("2026-11-02T17-31-21Z").is_dir());
    assert!(lab.snapshot_dir("2026-11-02T20-27-17Z").is_dir());
    assert!(lab.snapshot_dir("2026-11-02T21-12-29Z").is_dir());
    assert!(lab.cluster_dir().join("current").symlink_metadata().is_ok());
}

#[test]
fn snapshot_prune_keep_overrides_the_configuration() {
    let lab = Lab::new("retention:\n  keep: 3\n");
    for (index, id) in [
        "2026-11-02T17-30-06Z",
        "2026-11-02T17-31-21Z",
        "2026-11-02T20-27-17Z",
    ]
    .into_iter()
    .enumerate()
    {
        lab.snapshot(id, 1_793_640_606 + index as u64);
    }
    lab.set_current("2026-11-02T20-27-17Z");

    lab.run(&["snapshot", "prune", "--keep", "1"])
        .assert()
        .success()
        .stdout(predicate::str::contains("kept 1 recent snapshot(s)"))
        .stdout(predicate::str::contains("deleted 2 snapshot(s)"));
    assert!(!lab.snapshot_dir("2026-11-02T17-30-06Z").is_dir());
    assert!(!lab.snapshot_dir("2026-11-02T17-31-21Z").is_dir());
    assert!(lab.snapshot_dir("2026-11-02T20-27-17Z").is_dir());
}

#[test]
fn snapshot_prune_refuses_keep_zero() {
    let lab = Lab::new("retention:\n  keep: 3\n");
    lab.snapshot("2026-11-02T21-12-29Z", 1_793_653_949);
    lab.set_current("2026-11-02T21-12-29Z");
    lab.run(&["snapshot", "prune", "--keep", "0"])
        .assert()
        .failure()
        .stderr(predicate::str::contains("greater than zero"));
    assert!(lab.snapshot_dir("2026-11-02T21-12-29Z").is_dir());
}

#[test]
fn snapshot_prune_refuses_a_dangling_current_link() {
    let lab = Lab::new("retention:\n  keep: 1\n");
    lab.snapshot("2026-11-02T17-30-06Z", 1_793_640_606);
    lab.snapshot("2026-11-02T21-12-29Z", 1_793_653_949);
    let link = lab.cluster_dir().join("current");
    std::os::unix::fs::symlink(Path::new("snapshots").join("2026-01-01T00-00-00Z"), &link)
        .expect("dangling link");
    lab.run(&["snapshot", "prune"])
        .assert()
        .failure()
        .stderr(predicate::str::contains("refusing to prune"))
        .stderr(predicate::str::contains("dangling"));
    assert!(lab.snapshot_dir("2026-11-02T17-30-06Z").is_dir());
    assert!(lab.snapshot_dir("2026-11-02T21-12-29Z").is_dir());
}

#[test]
fn snapshot_delete_refuses_the_current_snapshot() {
    let lab = Lab::new("retention:\n  keep: 3\n");
    lab.snapshot("2026-11-02T17-30-06Z", 1_793_640_606);
    lab.snapshot("2026-11-02T21-12-29Z", 1_793_653_949);
    lab.set_current("2026-11-02T21-12-29Z");
    lab.run(&["snapshot", "delete", "2026-11-02T21-12-29Z"])
        .assert()
        .failure()
        .stderr(predicate::str::contains("current restore point"));
    assert!(lab.snapshot_dir("2026-11-02T21-12-29Z").is_dir());

    lab.run(&["snapshot", "delete", "2026-11-02T17-30-06Z"])
        .assert()
        .success()
        .stdout(predicate::str::contains("deleted snapshot"));
    assert!(!lab.snapshot_dir("2026-11-02T17-30-06Z").exists());
}

#[test]
fn snapshot_verify_reports_a_damaged_snapshot() {
    let lab = Lab::new("retention:\n  keep: 3\n");
    lab.snapshot("2026-11-02T21-12-29Z", 1_793_653_949);
    lab.set_current("2026-11-02T21-12-29Z");
    lab.run(&["snapshot", "verify"])
        .assert()
        .success()
        .stdout(predicate::str::contains("2026-11-02T21-12-29Z: verified"));

    fs::write(
        lab.snapshot_dir("2026-11-02T21-12-29Z").join("etcd.db"),
        b"tampered",
    )
    .expect("tamper");
    lab.run(&["snapshot", "verify"])
        .assert()
        .failure()
        .stdout(predicate::str::contains("DAMAGED"))
        .stdout(predicate::str::contains("SHA-256"))
        .stderr(predicate::str::contains("damaged snapshot(s)"));
}

#[test]
fn snapshot_prune_reports_a_damaged_snapshot_and_keeps_it() {
    let lab = Lab::new("retention:\n  keep: 1\n");
    lab.snapshot("2026-11-02T17-30-06Z", 1_793_640_606);
    lab.snapshot("2026-11-02T21-12-29Z", 1_793_653_949);
    lab.set_current("2026-11-02T21-12-29Z");
    let damaged = lab.snapshot_dir("2026-11-02T17-30-06Z");
    fs::write(damaged.join("etcd.db"), b"tampered").expect("tamper");

    lab.run(&["snapshot", "prune"])
        .assert()
        .success()
        .stdout(predicate::str::contains(
            "keep 2026-11-02T17-30-06Z (untrusted)",
        ))
        .stdout(predicate::str::contains("does not verify"));
    assert!(
        damaged.is_dir(),
        "a damaged snapshot is reported, not deleted"
    );
}
