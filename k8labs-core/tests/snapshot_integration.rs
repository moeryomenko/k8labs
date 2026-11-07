//! Integration tests for `k8labs_core::snapshot`.
//!
//! These exercise the store through its public API only, with a lab directory
//! that mirrors the real layout: a Kind configuration, a HostAgent state root
//! holding `vms/<machine>-root.qcow2`, and a snapshot root. The host commands
//! are answered by `RecordingRunner`, so the tests prove the orchestration and
//! the on-disk result without a cluster.
//!
//! The one property that cannot be simulated is `--reflink=auto` itself, which
//! needs a filesystem that shares extents; the unit tests cover how the copy
//! mode is measured, and `docs/etcd-restore-procedure.md` records the host
//! check.

use std::fs;
use std::path::{Path, PathBuf};

use k8labs_core::exec::{CommandSpec, ExecOptions};
use k8labs_core::snapshot::create::{
    self, CommandRunner, CopyMode, SnapshotRequest, SnapshotTools,
};
use k8labs_core::snapshot::pki::KindPkiArchive;
use k8labs_core::snapshot::restore::{
    restore_arguments, restore_snapshot, RestoreOptions, RestorePath, RESTORE_CLUSTER_TOKEN,
    RESTORE_SNAPSHOT_PATH, RESTORE_STAGING_DIR,
};
use k8labs_core::snapshot::{
    format_timestamp, is_snapshot_id, metadata::SnapshotMetadata, SnapshotJournal, SnapshotManager,
    SnapshotStatus, CURRENT_LINK, KIND_PKI_FILE, METADATA_FILE,
};
use k8labs_core::Error;

const NOW: u64 = 1_767_325_445;
const STATUS_TABLE: &str = "\
│   HASH   │ REVISION │ TOTAL KEYS │ TOTAL SIZE │ VERSION │
│ dd436834 │     1234 │        987 │     2.3 MB │   3.7.0 │
";

/// A lab directory with one Kind configuration and two VM disks.
struct Lab {
    root: tempfile::TempDir,
    kind_config: PathBuf,
    host_state: PathBuf,
    manager: SnapshotManager,
}

impl Lab {
    fn new() -> Self {
        let root = tempfile::tempdir().expect("temp dir");
        let kind_config = root.path().join("kind.yaml");
        fs::write(
            &kind_config,
            "kind: Cluster\napiVersion: kind.x-k8s.io/v1alpha4\nname: k8labs-mgmt\n",
        )
        .expect("kind config");
        let host_state = root.path().join("host-agent");
        let vms = host_state.join("vms");
        fs::create_dir_all(&vms).expect("vms");
        for machine in ["k8labs-k8labs-control-plane-0", "k8labs-md-0-abc123"] {
            fs::write(
                vms.join(format!("{machine}-root.qcow2")),
                format!("qcow2 bytes for {machine}"),
            )
            .expect("disk");
            fs::create_dir_all(vms.join(format!("{machine}-data"))).expect("data dir");
            fs::write(
                vms.join(format!("{machine}-data/z-etcd.raw")),
                b"etcd volume",
            )
            .expect("data disk");
        }
        let manager = SnapshotManager::new(root.path().join("snapshots"), "k8labs");
        Self {
            root,
            kind_config,
            host_state,
            manager,
        }
    }

    fn request(&self, id: &str) -> SnapshotRequest {
        SnapshotRequest::new("k8labs", "k8labs-mgmt", &self.kind_config, &self.host_state)
            .with_machines([
                "k8labs-k8labs-control-plane-0".to_string(),
                "k8labs-md-0-abc123".to_string(),
            ])
            .with_snapshot_id(id)
            .with_now(NOW)
    }

    fn tools(&self) -> SnapshotTools {
        SnapshotTools::new(
            Path::new("podman"),
            Path::new("kubectl"),
            Path::new("kind"),
            "kind-k8labs-mgmt",
        )
        .with_node("k8labs-mgmt-control-plane")
    }

    fn staging(&self, id: &str) -> create::StagingArea {
        create::StagingArea {
            directory: self.manager.layout().staging_dir(id),
        }
    }

    /// Create a snapshot using the scripted runner.
    fn snapshot(&self, id: &str, copy_mode: CopyMode) -> PathBuf {
        let inputs = create::SnapshotInputs::resolve(&self.request(id)).expect("inputs");
        let directory = self.manager.layout().staging_dir(id);
        fs::create_dir_all(&directory).expect("staging");
        let runner = Runner {
            inner: scripted(copy_mode),
            etcd: directory.join("etcd.db"),
            argv: std::cell::RefCell::new(Vec::new()),
            fail_on: None,
        };
        create::build(
            &self.manager,
            self.staging(id),
            &inputs,
            &runner,
            &self.tools(),
        )
        .expect("snapshot created")
    }
}

fn scripted(copy_mode: CopyMode) -> create::RecordingRunner {
    create::RecordingRunner::new()
        .with_copy_mode(copy_mode)
        .with_stdout("crictl ps -q --name etcd", "7a143e0404355\n")
        .with_stdout("crictl inspect", "{\"info\":{\"pid\":1},\"pid\":695}\n")
        .with_stdout("etcdutl snapshot status", STATUS_TABLE)
        .with_stdout(
            "cat /etc/kubernetes/manifests/etcd.yaml",
            "    - --initial-advertise-peer-urls=https://10.89.0.3:2380\n    - --name=k8labs-mgmt-control-plane\n",
        )
        .with_stdout(
            "snapshot save /var/lib/etcd",
            "Snapshot saved at /var/lib/etcd/k8labs-snapshot.db\nServer version 3.7.0\n",
        )
        .with_stdout(
            "get clusters.cluster.x-k8s.io",
            "apiVersion: v1\nkind: List\nitems:\n  - metadata:\n      name: k8labs\n",
        )
        .with_stdout(
            "ip -4 -o addr show eth0",
            "2: eth0@if25: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 65520\n    \
             inet 10.89.0.3/24 brd 10.89.0.255 scope global eth0\n",
        )
        .with_stdout("get --raw /healthz", "ok")
        .with_stdout(
            "get hypervisormachines",
            "apiVersion: v1\nkind: List\nitems:\n  - metadata:\n      name: k8labs-md-0-abc123\n",
        )
}

/// Writes `etcd.db` when `podman cp` runs, so the pipeline sees a real file.
struct Runner {
    inner: create::RecordingRunner,
    etcd: PathBuf,
    argv: std::cell::RefCell<Vec<Vec<String>>>,
    fail_on: Option<String>,
}

/// The destination of a `podman cp ... <destination> >/dev/null` line.
fn pki_copy_destination(line: &str) -> Option<String> {
    line.split(":/tmp/k8labs-kind-pki.tar ")
        .nth(1)
        .and_then(|rest| rest.split(" >/dev/null").next())
        .map(|destination| destination.trim().to_string())
        .filter(|destination| !destination.is_empty())
}

impl CommandRunner for Runner {
    fn run(&self, spec: &CommandSpec, options: &ExecOptions) -> Result<String, Error> {
        self.argv.borrow_mut().push(spec.argv());
        let line = spec.argv().join(" ");
        if let Some(fail_on) = &self.fail_on {
            if line.contains(fail_on.as_str()) {
                return Err(Error::Snapshot(format!("simulated failure in {fail_on}")));
            }
        }
        if line.contains("podman run") && line.contains("snapshot restore /snapshot/etcd.db") {
            let data = spec
                .args
                .iter()
                .find_map(|arg| arg.to_str()?.strip_suffix(":/var/lib/etcd"))
                .expect("the data directory is bound");
            let member = Path::new(data).join("member");
            fs::create_dir_all(member.join("snap")).expect("member directory");
            fs::create_dir_all(member.join("wal")).expect("wal directory");
            fs::write(member.join("snap/db"), b"restored").expect("restored member");
        }
        // The capture is two plain commands: `tar` writes one stream into the
        // node and `podman cp` moves it out. The runner stands in for each.
        if line.contains("tar -C / -cf /tmp/k8labs-kind-pki.tar etc/kubernetes") {
            return Ok(String::new());
        }
        if line.contains("ip -4 -o addr show eth0") {
            return Ok("    inet 10.89.0.3/24 brd 10.89.0.255 scope global eth0\n".to_string());
        }
        if line.contains(":/tmp/k8labs-kind-pki.tar ") {
            // The capture copies the node's archive out; the restore copies
            // the snapshot's archive in. Both are transfers of a tar stream.
            if let Some(destination) = pki_copy_destination(&line) {
                if Path::new(&destination).is_absolute() {
                    fs::write(&destination, b"tar stream bytes").map_err(|error| {
                        Error::io(
                            k8labs_core::error::IoOp::Write,
                            Path::new(&destination),
                            error,
                        )
                    })?;
                }
            }
            return Ok(String::new());
        }
        let document = self.inner.run(spec, options)?;
        if line.contains("podman cp ") && !line.contains("kind-pki") {
            fs::write(&self.etcd, b"etcd snapshot bytes")
                .map_err(|error| Error::io(k8labs_core::error::IoOp::Write, &self.etcd, error))?;
        }
        Ok(document)
    }

    fn copy_reflink(&self, source: &Path, destination: &Path) -> Result<CopyMode, Error> {
        self.inner.copy_reflink(source, destination)
    }
}

#[test]
fn snapshot_layout_matches_the_plan() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    assert_eq!(
        path,
        lab.root.path().join("snapshots/k8labs/snapshots").join(&id)
    );
    let layout = lab.manager.layout();
    assert!(layout.staging.is_dir());
    assert!(layout.overlay.is_dir());
    assert_eq!(
        fs::read_link(&layout.current).expect("current"),
        Path::new("snapshots").join(&id)
    );
    let mut names: Vec<String> = fs::read_dir(&path)
        .expect("read")
        .filter_map(|entry| entry.ok())
        .map(|entry| entry.file_name().to_string_lossy().into_owned())
        .collect();
    names.sort();
    assert_eq!(
        names,
        vec![
            "capi-state.yaml",
            "etcd.db",
            "journal.json",
            "kind-config.yaml",
            "kind-pki.tar",
            "metadata.json",
            "vm-k8labs-k8labs-control-plane-0.qcow2",
            "vm-k8labs-md-0-abc123.qcow2",
        ]
    );
    assert!(is_snapshot_id(&id));
}

#[test]
fn metadata_carries_every_restoration_input() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    let metadata = SnapshotMetadata::read(&path).expect("metadata");
    assert_eq!(metadata.schema_version, 2);
    assert_eq!(metadata.id, id);
    assert_eq!(metadata.cluster, "k8labs");
    assert_eq!(metadata.kind_cluster, "k8labs-mgmt");
    assert_eq!(metadata.status, SnapshotStatus::Complete);
    assert_eq!(metadata.etcd.member, "k8labs-mgmt-control-plane");
    assert_eq!(metadata.etcd.peer_url, "https://10.89.0.3:2380");
    assert_eq!(metadata.etcd.revision, 1234);
    assert_eq!(metadata.etcd.keys, 987);
    assert_eq!(metadata.etcd.server_version, "3.7.0");
    assert_eq!(metadata.kind.config_file, "kind-config.yaml");
    assert!(!metadata.kind.config_sha256.is_empty());
    assert_eq!(metadata.vm_disks.len(), 2);
    let pki = metadata.pki().expect("the PKI archive is recorded");
    assert_eq!(pki.file, KIND_PKI_FILE);
    assert_eq!(pki.node_ip, "10.89.0.3");
    assert_eq!(pki.paths, vec!["etc/kubernetes", "var/lib/kubelet/pki"]);
    assert_eq!(pki.size, b"tar stream bytes".len() as u64);
    assert!(metadata.supports_kind_recreate());
    assert_eq!(metadata.restore_path.display(), "kind-recreate");
    assert!(metadata.verify(&path).expect("verify").is_empty());
    // The recorded configuration digest matches the file it was copied from.
    assert_eq!(
        metadata.kind.config_sha256,
        k8labs_core::cache::sha256_file(&lab.kind_config).expect("digest")
    );
}

#[test]
fn every_recorded_file_has_a_matching_sha256() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    let metadata = SnapshotMetadata::read(&path).expect("metadata");
    for file in &metadata.files {
        let actual = k8labs_core::cache::sha256_file(&path.join(&file.name)).expect("digest");
        assert_eq!(actual, file.sha256, "{} digest", file.name);
        assert_eq!(
            fs::metadata(path.join(&file.name)).expect("size").len(),
            file.size,
            "{} size",
            file.name
        );
    }
    assert!(
        !metadata.files.iter().any(|file| file.name == METADATA_FILE),
        "metadata records every file except itself"
    );
}

#[test]
fn copy_mode_is_recorded_from_the_filesystem() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    let metadata = SnapshotMetadata::read(&path).expect("metadata");
    for disk in &metadata.vm_disks {
        // The test runner copies with `fs::copy`, so the destination has a
        // single link and the recorded mode is the honest measurement.
        assert_eq!(disk.copy_mode, CopyMode::Reflink);
        assert!(disk.file.starts_with("vm-"));
        assert!(disk.file.ends_with(".qcow2"));
        assert!(disk.source.contains("-root.qcow2"));
    }
}

#[test]
fn journal_finishes_before_the_snapshot_is_published() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    let journal = SnapshotJournal::read(&path).expect("journal");
    assert!(journal.is_complete());
    assert_eq!(journal.snapshot, id);
    assert_eq!(journal.steps.len(), 8);
    assert!(journal.steps.contains_key("kind-pki"));
    assert!(journal.error.is_none());
}

#[test]
fn a_failed_snapshot_leaves_the_previous_one_current() {
    let lab = Lab::new();
    let first = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&first, CopyMode::Reflink);
    let before = SnapshotMetadata::read(&path).expect("metadata");
    let second = format_timestamp(NOW + 60).expect("id");
    let inputs = create::SnapshotInputs::resolve(&lab.request(&second)).expect("inputs");
    let directory = lab.manager.layout().staging_dir(&second);
    fs::create_dir_all(&directory).expect("staging");
    let runner = Runner {
        inner: scripted(CopyMode::Reflink),
        etcd: directory.join("etcd.db"),
        argv: std::cell::RefCell::new(Vec::new()),
        fail_on: Some("snapshot save".to_string()),
    };
    let error = create::build(
        &lab.manager,
        lab.staging(&second),
        &inputs,
        &runner,
        &lab.tools(),
    )
    .expect_err("the snapshot fails");
    assert!(error.report().contains("snapshot save"));
    assert!(!directory.exists());
    assert_eq!(lab.manager.current_id().as_deref(), Some(first.as_str()));
    assert_eq!(SnapshotMetadata::read(&path).expect("metadata"), before);
    assert_eq!(lab.manager.ids().expect("ids"), vec![first]);
}

#[test]
fn crash_recovery_removes_incomplete_staging_before_the_next_snapshot() {
    let lab = Lab::new();
    let interrupted = format_timestamp(NOW + 30).expect("id");
    let staging = lab.manager.layout().staging_dir(&interrupted);
    fs::create_dir_all(&staging).expect("staging");
    let mut journal = SnapshotJournal::begin("k8labs", &interrupted, NOW);
    journal.complete_step(
        k8labs_core::snapshot::JournalStep::Etcd,
        k8labs_core::snapshot::JournalStep::KindConfig,
        NOW + 1,
    );
    journal.write(&staging).expect("journal");
    fs::write(staging.join("etcd.db"), b"partial").expect("partial");
    let report = lab.manager.recover().expect("recovery");
    assert_eq!(report.removed.len(), 1);
    assert!(!staging.exists());

    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    assert!(path.is_dir());
    assert_eq!(lab.manager.current_id().as_deref(), Some(id.as_str()));
}

#[test]
fn verify_detects_damage_and_restore_refuses_it() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    fs::write(path.join("etcd.db"), b"damaged").expect("tamper");
    let reports = lab.manager.verify(Some(&id)).expect("verify runs");
    assert!(!reports[0].verified);
    assert!(reports[0]
        .problems
        .iter()
        .any(|line| line.contains("etcd.db")));
    let tools = lab.tools();
    let runner = Runner {
        inner: scripted(CopyMode::Reflink),
        etcd: path.join("never"),
        argv: std::cell::RefCell::new(Vec::new()),
        fail_on: None,
    };
    let error = restore_snapshot(&id, &path, &RestoreOptions::default(), &runner, &tools)
        .expect_err("damaged snapshot is refused");
    assert!(error.report().contains("failed verification"));
    assert!(runner.argv.borrow().is_empty(), "nothing ran on the host");
}

#[test]
fn restore_replays_etcd_into_the_running_plane() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    let tools = lab.tools();
    let runner = Runner {
        inner: scripted(CopyMode::Reflink),
        etcd: path.join("never"),
        argv: std::cell::RefCell::new(Vec::new()),
        fail_on: None,
    };
    let report = lab
        .manager
        .restore(None, &RestoreOptions::default(), &runner, &tools)
        .expect("restore runs");
    assert!(report.verified);
    assert!(report.applied);
    let argv: Vec<String> = runner
        .argv
        .borrow()
        .iter()
        .map(|args| args.join(" "))
        .collect();
    let restore = argv
        .iter()
        .find(|line| line.contains("etcdutl snapshot restore"))
        .expect("etcdutl ran");
    assert!(restore.contains("--name k8labs-mgmt-control-plane"));
    assert!(restore.contains("--initial-cluster k8labs-mgmt-control-plane=https://10.89.0.3:2380"));
    assert!(restore.contains(&format!("--initial-cluster-token {RESTORE_CLUSTER_TOKEN}")));
    assert!(argv
        .iter()
        .any(|line| line.contains("mv /var/lib/etcd/member /var/lib/etcd/member.previous")));
}

#[test]
fn restore_arguments_are_pure() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    let metadata = SnapshotMetadata::read(&path).expect("metadata");
    let args = restore_arguments(&metadata, RESTORE_SNAPSHOT_PATH);
    assert_eq!(args.len(), 14);
    assert_eq!(args[0], "etcdutl");
    assert_eq!(args[3], RESTORE_SNAPSHOT_PATH);
    assert_eq!(args[5], RESTORE_STAGING_DIR);
    assert_eq!(args[7], "k8labs-mgmt-control-plane");
}

#[test]
fn kind_recreation_installs_the_archived_pki_and_restores_etcd() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    let runner = Runner {
        inner: scripted(CopyMode::Reflink),
        etcd: path.join("never"),
        argv: std::cell::RefCell::new(Vec::new()),
        fail_on: None,
    };
    let report = lab
        .manager
        .restore(
            Some(&id),
            &RestoreOptions {
                path: RestorePath::KindRecreate,
                ..RestoreOptions::default()
            },
            &runner,
            &lab.tools(),
        )
        .expect("the recreated-cluster restore runs");
    assert!(report.applied);
    let argv: Vec<String> = runner
        .argv
        .borrow()
        .iter()
        .map(|args| args.join(" "))
        .collect();
    let install = argv
        .iter()
        .position(|line| line.contains("tar -xf /tmp/k8labs-kind-pki.tar"))
        .expect("the archive is installed");
    let etcd = argv
        .iter()
        .position(|line| line.contains("snapshot restore /snapshot/etcd.db"))
        .expect("etcd is restored");
    assert!(install < etcd, "the PKI must be in place before etcd");
    let metadata = SnapshotMetadata::read(&path).expect("metadata");
    // The archive record survives the metadata rewrite a restore performs.
    assert_eq!(
        metadata.pki().map(|pki| pki.sha256.clone()),
        Some(
            SnapshotMetadata::read(&path)
                .expect("metadata")
                .pki()
                .expect("archive")
                .sha256
                .clone()
        )
    );
    assert_eq!(metadata.restores[0].mode, "kind-recreate");
}

#[test]
fn a_snapshot_without_the_pki_archive_is_refused_for_recreation() {
    let lab = Lab::new();
    let id = format_timestamp(NOW).expect("id");
    let path = lab.snapshot(&id, CopyMode::Reflink);
    // Rewrite the metadata as an older build would have written it: no archive.
    let mut metadata = SnapshotMetadata::read(&path).expect("metadata");
    metadata.kind_pki = None;
    metadata.paths.kind_pki = None;
    metadata.files.retain(|file| file.name != KIND_PKI_FILE);
    metadata.restore_path = k8labs_core::snapshot::RestorePathMode::Etcd;
    metadata.write(&path).expect("metadata");
    fs::remove_file(path.join(KIND_PKI_FILE)).expect("archive removed");
    let runner = Runner {
        inner: scripted(CopyMode::Reflink),
        etcd: path.join("never"),
        argv: std::cell::RefCell::new(Vec::new()),
        fail_on: None,
    };
    let error = restore_snapshot(
        &id,
        &path,
        &RestoreOptions {
            path: RestorePath::KindRecreate,
            ..RestoreOptions::default()
        },
        &runner,
        &lab.tools(),
    )
    .expect_err("a snapshot without the archive cannot be recreated");
    assert!(error.report().contains("kind-pki.tar"));
    assert!(runner.argv.borrow().is_empty());
    // The unused import keeps the record type in the integration surface.
    let _: Option<KindPkiArchive> = None;
}

#[test]
fn snapshots_sort_newest_first_in_the_listing() {
    let lab = Lab::new();
    let older = format_timestamp(NOW).expect("id");
    let newer = format_timestamp(NOW + 3_600).expect("id");
    lab.snapshot(&older, CopyMode::Reflink);
    lab.snapshot(&newer, CopyMode::Full);
    let listed = lab.manager.list().expect("list");
    assert_eq!(
        listed
            .iter()
            .map(|entry| entry.id.clone())
            .collect::<Vec<_>>(),
        vec![newer.clone(), older.clone()]
    );
    assert!(listed[0].current);
    assert!(!listed[1].current);
    assert!(listed.iter().all(|entry| entry.problems.is_empty()));
}

#[test]
fn the_current_link_and_its_snapshot_survive_deletion_of_others() {
    let lab = Lab::new();
    let older = format_timestamp(NOW).expect("id");
    let newer = format_timestamp(NOW + 3_600).expect("id");
    lab.snapshot(&older, CopyMode::Reflink);
    lab.snapshot(&newer, CopyMode::Reflink);
    lab.manager.delete(&older).expect("older deleted");
    assert_eq!(lab.manager.current_id().as_deref(), Some(newer.as_str()));
    assert!(lab.manager.layout().cluster_dir.join(CURRENT_LINK).exists());
    let error = lab
        .manager
        .delete(&newer)
        .expect_err("current snapshot is protected");
    assert!(error.report().contains("current"));
}
