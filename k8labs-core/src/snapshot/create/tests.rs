//! Creation tests: command sequence, rollback, copy modes, and publication.

use std::fs;

use super::*;
use crate::snapshot::create;
use crate::snapshot::etcd::parse_server_version;
use crate::snapshot::metadata::SnapshotMetadata;
use crate::snapshot::{SnapshotJournal, SnapshotManager, METADATA_FILE};

const ID: &str = "2026-01-02T03-04-05Z";
const NOW: u64 = 1_767_325_445;
const STATUS_TABLE: &str = "\
┌──────────┬──────────┬────────────┬────────────┬─────────┐
│   HASH   │ REVISION │ TOTAL KEYS │ TOTAL SIZE │ VERSION │
├──────────┼──────────┼────────────┼────────────┼─────────┤
│ dd436834 │      520 │        361 │     1.1 MB │   3.7.0 │
└──────────┴──────────┴────────────┴────────────┴─────────┘
";

/// A lab directory with a Kind configuration and two machines.
fn lab() -> (tempfile::TempDir, PathBuf, PathBuf) {
    let root = tempfile::tempdir().expect("temp dir");
    let kind_config = root.path().join("kind.yaml");
    fs::write(&kind_config, "kind: Cluster\nname: k8labs-mgmt\n").expect("kind config");
    let host_state = root.path().join("host-agent");
    let vms = host_state.join("vms");
    fs::create_dir_all(&vms).expect("vms");
    fs::write(
        vms.join("k8labs-k8labs-control-plane-0-root.qcow2"),
        b"control-plane disk",
    )
    .expect("cp disk");
    fs::write(vms.join("k8labs-md-0-abc123-root.qcow2"), b"worker disk").expect("worker disk");
    (root, kind_config, host_state)
}

fn request(kind_config: &Path, host_state: &Path) -> SnapshotRequest {
    SnapshotRequest::new("k8labs", "k8labs-mgmt", kind_config, host_state)
        .with_machines([
            "k8labs-k8labs-control-plane-0".to_string(),
            "k8labs-md-0-abc123".to_string(),
        ])
        .with_snapshot_id(ID)
        .with_now(NOW)
}

fn tools() -> SnapshotTools {
    SnapshotTools::new(
        Path::new("podman"),
        Path::new("kubectl"),
        Path::new("kind"),
        "kind-k8labs-mgmt",
    )
    .with_node("k8labs-mgmt-control-plane")
}

fn staging(manager: &SnapshotManager, id: &str) -> StagingArea {
    StagingArea {
        directory: manager.layout().staging_dir(id),
    }
}

fn runner() -> RecordingRunner {
    RecordingRunner::new()
        .with_stdout("crictl ps -q --name etcd", "7a143e0404355\n")
        .with_stdout("crictl inspect", "{\"info\":{\"pid\":1},\"pid\":695}\n")
        .with_stdout("etcdutl snapshot status", STATUS_TABLE)
        .with_stdout(
            "cat /etc/kubernetes/manifests/etcd.yaml",
            "  - --name=k8labs-mgmt-control-plane\n  - --initial-advertise-peer-urls=https://10.89.0.3:2380\n",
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
        .with_stdout(
            "get hypervisormachines",
            "apiVersion: v1\nkind: List\nitems:\n  - metadata:\n      name: k8labs-md-0-abc123\n",
        )
}

/// The recording runner cannot create `etcd.db` from `podman cp`; this wrapper
/// writes it so the rest of the pipeline sees a real file.
struct LabRunner {
    inner: RecordingRunner,
    etcd_path: PathBuf,
    argv: std::cell::RefCell<Vec<Vec<String>>>,
}
/// The destination of a `podman cp ... <destination> >/dev/null` line.
///
/// A copy runs through `sh -c`, so the destination is a word inside the script
/// and not the last argument.
fn pki_copy_destination(line: &str) -> Option<String> {
    line.split(":/tmp/k8labs-kind-pki.tar ")
        .nth(1)
        .and_then(|rest| rest.split(" >/dev/null").next())
        .map(|destination| destination.trim().to_string())
        .filter(|destination| !destination.is_empty())
}

impl CommandRunner for LabRunner {
    fn run(&self, spec: &CommandSpec, options: &ExecOptions) -> Result<String, Error> {
        self.argv.borrow_mut().push(spec.argv());
        let line = spec.argv().join(" ");
        // The capture is two plain commands: `tar` writes one stream into the
        // node and `podman cp` moves it out. The runner stands in for each,
        // because the recorded answers belong to the etcd capture.
        if line.contains("tar -C / -cf /tmp/k8labs-kind-pki.tar etc/kubernetes") {
            self.inner.run(spec, options)?;
            return Ok(String::new());
        }
        if line.contains("ip -4 -o addr show eth0") {
            self.inner.run(spec, options)?;
            return Ok("    inet 10.89.0.3/24 brd 10.89.0.255 scope global eth0\n".to_string());
        }
        if line.contains(":/tmp/k8labs-kind-pki.tar ") {
            self.inner.run(spec, options)?;
            if let Some(destination) = pki_copy_destination(&line) {
                fs::write(&destination, b"tar stream bytes")
                    .map_err(|error| Error::io(IoOp::Write, Path::new(&destination), error))?;
            }
            return Ok(String::new());
        }
        let document = self.inner.run(spec, options)?;
        if line.contains("podman cp ") && !line.contains("kind-pki") {
            fs::write(&self.etcd_path, b"etcd snapshot bytes")
                .map_err(|error| Error::io(IoOp::Write, &self.etcd_path, error))?;
        }
        Ok(document)
    }

    fn copy_reflink(&self, source: &Path, destination: &Path) -> Result<CopyMode, Error> {
        self.inner.copy_reflink(source, destination)
    }
}

#[test]
fn create_writes_every_required_file() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    let path = create::build(&manager, staging(&manager, ID), &inputs, &probe, &tools())
        .expect("snapshot created");
    assert_eq!(path, manager.layout().snapshot_dir(ID));
    for name in [
        "etcd.db",
        "kind-config.yaml",
        "capi-state.yaml",
        "kind-pki.tar",
        "vm-k8labs-k8labs-control-plane-0.qcow2",
        "vm-k8labs-md-0-abc123.qcow2",
        "journal.json",
        "metadata.json",
    ] {
        assert!(path.join(name).is_file(), "{name} is missing");
    }
    let metadata = SnapshotMetadata::read(&path).expect("metadata readable");
    assert_eq!(metadata.id, ID);
    assert_eq!(metadata.etcd.revision, 520);
    assert_eq!(metadata.etcd.keys, 361);
    assert_eq!(metadata.etcd.server_version, "3.7.0");
    assert_eq!(metadata.vm_disks.len(), 2);
    let pki = metadata.pki().expect("the PKI archive is recorded");
    assert_eq!(pki.file, KIND_PKI_FILE);
    assert_eq!(pki.node_ip, "10.89.0.3");
    assert_eq!(pki.size, b"tar stream bytes".len() as u64);
    assert!(metadata.verify(&path).expect("verify").is_empty());
    let journal = SnapshotJournal::read(&path).expect("journal readable");
    assert!(journal.is_complete());
}

#[test]
fn create_hashes_every_file_it_wrote() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    let path = create::build(&manager, staging(&manager, ID), &inputs, &probe, &tools())
        .expect("snapshot created");
    let metadata = SnapshotMetadata::read(&path).expect("metadata");
    let mut on_disk: Vec<String> = fs::read_dir(&path)
        .expect("read dir")
        .filter_map(|entry| entry.ok())
        .map(|entry| entry.file_name().to_string_lossy().into_owned())
        .filter(|name| name != METADATA_FILE)
        .collect();
    on_disk.sort();
    let mut recorded: Vec<String> = metadata
        .files
        .iter()
        .map(|file| file.name.clone())
        .collect();
    recorded.sort();
    assert_eq!(recorded, on_disk, "every file must be recorded");
    for file in &metadata.files {
        assert_eq!(file.sha256.len(), 64);
        assert_eq!(
            crate::cache::sha256_file(&path.join(&file.name)).expect("digest"),
            file.sha256
        );
    }
}

#[test]
fn create_records_the_copy_mode_that_was_used() {
    for mode in [CopyMode::Reflink, CopyMode::Full] {
        let (root, kind_config, host_state) = lab();
        let manager = SnapshotManager::new(root.path(), "k8labs");
        let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
        let directory = manager.layout().staging_dir(&inputs.snapshot_id);
        fs::create_dir_all(&directory).expect("staging");
        let probe = LabRunner {
            inner: runner().with_copy_mode(mode),
            etcd_path: directory.join(ETCD_FILE),
            argv: std::cell::RefCell::new(Vec::new()),
        };
        let path = create::build(&manager, staging(&manager, ID), &inputs, &probe, &tools())
            .expect("snapshot created");
        let metadata = SnapshotMetadata::read(&path).expect("metadata");
        assert_eq!(metadata.vm_disks[0].copy_mode, mode);
        assert_eq!(metadata.vm_disks[1].copy_mode, mode);
        assert!(metadata.vm_disks[0].source.contains("-root.qcow2"));
        assert_eq!(
            metadata.vm_disks[0].file,
            "vm-k8labs-k8labs-control-plane-0.qcow2"
        );
    }
}

#[test]
fn reflink_copy_is_detected_from_the_link_count() {
    let directory = tempfile::tempdir().expect("temp dir");
    let source = directory.path().join("source");
    fs::write(&source, b"payload").expect("source");
    let full = directory.path().join("full");
    fs::copy(&source, &full).expect("plain copy");
    assert_eq!(detect_copy_mode(&full), CopyMode::Full);
    let linked = directory.path().join("linked");
    fs::hard_link(&source, &linked).expect("hard link");
    assert_eq!(detect_copy_mode(&linked), CopyMode::Reflink);
}

#[test]
fn failed_snapshot_removes_staging_and_keeps_the_previous_one() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let first = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(ID);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    create::build(&manager, staging(&manager, ID), &first, &probe, &tools())
        .expect("first snapshot");
    let previous = manager.layout().snapshot_dir(ID);
    let previous_metadata = SnapshotMetadata::read(&previous).expect("metadata");
    assert_eq!(manager.current_id().as_deref(), Some(ID));

    let second = SnapshotRequest::new("k8labs", "k8labs-mgmt", kind_config, host_state)
        .with_machines(["k8labs-md-0-abc123".to_string()])
        .with_snapshot_id("2026-01-02T03-05-05Z")
        .with_now(NOW + 60);
    let second = SnapshotInputs::resolve(&second).expect("inputs");
    let second_staging = staging(&manager, &second.snapshot_id);
    fs::create_dir_all(&second_staging.directory).expect("staging");
    let failing = LabRunner {
        inner: runner().failing("snapshot save", "etcd is unreachable"),
        etcd_path: second_staging.path(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    let error = create::build(
        &manager,
        second_staging.clone(),
        &second,
        &failing,
        &tools(),
    )
    .expect_err("etcd save failure aborts the snapshot");
    assert!(
        error.report().contains("snapshot save"),
        "{}",
        error.report()
    );

    assert!(
        !second_staging.directory.exists(),
        "staging must be removed after a failure"
    );
    assert!(!manager.layout().snapshot_dir(&second.snapshot_id).exists());
    assert!(previous.is_dir(), "the previous snapshot must remain");
    assert_eq!(
        SnapshotMetadata::read(&previous).expect("metadata"),
        previous_metadata
    );
    assert_eq!(manager.current_id().as_deref(), Some(ID));
    assert_eq!(
        fs::read_dir(manager.layout().staging)
            .expect("staging")
            .count(),
        0
    );
}

#[test]
fn failed_pki_archive_rolls_back() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    // The first snapshot must survive the failure of the second.
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    create::build(&manager, staging(&manager, ID), &inputs, &probe, &tools()).expect("first");
    let second = SnapshotRequest::new("k8labs", "k8labs-mgmt", kind_config, host_state)
        .with_snapshot_id("2026-01-02T03-05-05Z")
        .with_now(NOW + 60);
    let second = SnapshotInputs::resolve(&second).expect("inputs");
    let second_staging = staging(&manager, &second.snapshot_id);
    fs::create_dir_all(&second_staging.directory).expect("staging");
    let failing = LabRunner {
        inner: runner().failing("kind-pki", "no space left on device"),
        etcd_path: second_staging.path(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    let error = create::build(
        &manager,
        second_staging.clone(),
        &second,
        &failing,
        &tools(),
    )
    .expect_err("a failed archive aborts the snapshot");
    assert!(
        error.report().contains("no space left"),
        "{}",
        error.report()
    );
    assert!(!second_staging.directory.exists(), "staging is removed");
    assert!(!manager.layout().snapshot_dir(&second.snapshot_id).exists());
    assert_eq!(manager.current_id().as_deref(), Some(ID));
}

#[test]
fn capture_records_the_pki_archive_and_the_node_address() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    let path = create::build(&manager, staging(&manager, ID), &inputs, &probe, &tools())
        .expect("snapshot created");
    let argv: Vec<String> = probe
        .argv
        .borrow()
        .iter()
        .map(|args| args.join(" "))
        .collect();
    let capture = argv
        .iter()
        .position(|line| line.contains("tar -C / -cf /tmp/k8labs-kind-pki.tar etc/kubernetes"))
        .unwrap_or_else(|| panic!("no archive capture: {argv:#?}"));
    let address = argv
        .iter()
        .position(|line| line.contains("ip -4 -o addr show eth0"))
        .unwrap_or_else(|| panic!("no address probe: {argv:#?}"));
    let copy = argv
        .iter()
        .position(|line| line.contains(":/tmp/k8labs-kind-pki.tar "))
        .unwrap_or_else(|| panic!("no archive copy: {argv:#?}"));
    assert!(
        capture < copy && copy < address,
        "capture, copy, then address"
    );
    let metadata = SnapshotMetadata::read(&path).expect("metadata");
    let pki = metadata.pki().expect("archive recorded");
    assert_eq!(pki.node_ip, "10.89.0.3");
    assert_eq!(pki.paths, vec!["etc/kubernetes", "var/lib/kubelet/pki"]);
    assert_eq!(metadata.restore_path.display(), "kind-recreate");
    assert_eq!(metadata.paths.kind_pki.as_deref(), Some(KIND_PKI_FILE));
    assert_eq!(
        pki.sha256,
        crate::cache::sha256_file(&path.join(KIND_PKI_FILE)).expect("digest")
    );
    let journal = SnapshotJournal::read(&path).expect("journal");
    assert!(journal.steps.contains_key("kind-pki"));
}

#[test]
fn failed_vm_copy_rolls_back() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner().failing("cp --reflink=auto", "no space left on device"),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    let error = create::build(&manager, staging(&manager, ID), &inputs, &probe, &tools())
        .expect_err("copy failure aborts the snapshot");
    assert!(
        error.report().contains("no space left"),
        "{}",
        error.report()
    );
    assert!(!directory.exists());
    assert!(manager.ids().expect("ids").is_empty());
    assert!(manager.current_id().is_none());
}

#[test]
fn create_runs_the_documented_command_sequence() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    create::build(&manager, staging(&manager, ID), &inputs, &probe, &tools())
        .expect("snapshot created");
    let argv: Vec<String> = probe
        .inner
        .argv()
        .iter()
        .map(|args| args.join(" "))
        .map(|line| line.replacen("--reflink=auto ", "cp --reflink=auto ", 1))
        .collect();
    let find = |needle: &str| -> usize {
        argv.iter()
            .position(|line| line.contains(needle))
            .unwrap_or_else(|| panic!("no invocation containing {needle:?}: {argv:#?}"))
    };
    // `find` matches the executed command line; the recorded argv starts at
    // the arguments, so the program is checked on the spec directly.
    assert_eq!(
        etcd_container_spec("k8labs-mgmt-control-plane", Path::new("podman")).program,
        OsString::from("podman")
    );
    assert!(argv[find("crictl ps -q --name etcd")]
        .starts_with("exec k8labs-mgmt-control-plane crictl ps"));
    assert!(find("crictl inspect 7a143e0404355") > find("crictl ps"));
    assert!(find("nsenter -t 695 -m -- etcdctl") > find("crictl inspect"));
    assert!(argv[find("snapshot save")].contains(
        "--cacert /etc/kubernetes/pki/etcd/ca.crt --cert /etc/kubernetes/pki/etcd/server.crt --key /etc/kubernetes/pki/etcd/server.key"
    ));
    assert!(find("cp k8labs-mgmt-control-plane:") > find("snapshot save"));
    assert!(find("etcdutl snapshot status") > find("cp k8labs-mgmt-control-plane:"));
    assert!(find("cat /etc/kubernetes/manifests/etcd.yaml") > find("snapshot status"));
    assert!(find("--context kind-k8labs-mgmt get clusters.cluster.x-k8s.io") > find("etcd.yaml"));
    assert_eq!(
        argv.iter()
            .filter(|line| line.starts_with("cp --reflink=auto"))
            .count(),
        2,
        "one reflink copy per machine: {argv:#?}"
    );
}

#[test]
fn published_snapshot_is_listed_as_current() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    create::build(&manager, staging(&manager, ID), &inputs, &probe, &tools()).expect("snapshot");
    let listed = manager.list().expect("list");
    assert_eq!(listed.len(), 1);
    assert_eq!(listed[0].id, ID);
    assert!(listed[0].current);
    assert_eq!(
        listed[0].status,
        Some(crate::snapshot::SnapshotStatus::Complete)
    );
    assert!(listed[0].problems.is_empty(), "{:?}", listed[0].problems);
    assert!(listed[0].size_bytes > 0);
}

/// Write a complete, verified snapshot tree into `directory`.
fn prepared_tree(manager: &SnapshotManager, kind_config: &Path) -> PathBuf {
    let staging = manager.layout().staging_dir(ID);
    fs::create_dir_all(&staging).expect("staging");
    fs::write(staging.join("etcd.db"), b"prepared").expect("etcd");
    fs::copy(kind_config, staging.join("kind-config.yaml")).expect("config");
    fs::write(staging.join("capi-state.yaml"), b"kind: List\n").expect("capi");
    let mut journal = SnapshotJournal::begin("k8labs", ID, NOW);
    journal.complete_step(JournalStep::Completed, JournalStep::Completed, NOW);
    journal.write(&staging).expect("journal");
    let mut files = Vec::new();
    for name in [
        "etcd.db",
        "kind-config.yaml",
        "capi-state.yaml",
        "journal.json",
    ] {
        files.push(SnapshotFile::record(&staging, name).expect("hash"));
    }
    let metadata = SnapshotMetadata {
        schema_version: SNAPSHOT_SCHEMA_VERSION,
        id: ID.to_string(),
        cluster: "k8labs".to_string(),
        kind_cluster: "k8labs-mgmt".to_string(),
        created_at: NOW,
        status: crate::snapshot::SnapshotStatus::Complete,
        tool_version: "0.1.0".to_string(),
        paths: MetadataPaths::default(),
        etcd: EtcdSnapshot {
            file: "etcd.db".to_string(),
            member: "k8labs-mgmt-control-plane".to_string(),
            peer_url: "https://10.89.0.3:2380".to_string(),
            endpoint: "https://127.0.0.1:2379".to_string(),
            revision: 5,
            keys: 5,
            size: 8,
            server_version: "3.7.0".to_string(),
        },
        kind: KindClusterIdentity {
            name: "k8labs-mgmt".to_string(),
            node: "k8labs-mgmt-control-plane".to_string(),
            config_file: "kind-config.yaml".to_string(),
            config_sha256: files[1].sha256.clone(),
        },
        kind_pki: None,
        restore_path: RestorePathMode::Etcd,
        files,
        vm_disks: Vec::new(),
        dependencies: Vec::new(),
        restores: Vec::new(),
        note: None,
    };
    metadata.validate().expect("valid metadata");
    metadata.write(&staging).expect("metadata");
    staging
}

#[test]
fn prepared_tree_is_published_without_capturing() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = prepared_tree(&manager, &kind_config);
    let probe = runner();
    let path = create::build(
        &manager,
        StagingArea { directory },
        &inputs,
        &probe,
        &tools(),
    )
    .expect("prepared snapshot published");
    assert_eq!(path, manager.layout().snapshot_dir(ID));
    assert!(probe.argv().is_empty(), "no tool ran for a prepared tree");
    assert_eq!(manager.current_id().as_deref(), Some(ID));
}

#[test]
fn server_version_is_read_from_the_save_trailer() {
    assert_eq!(
        parse_server_version("Snapshot saved at /x\nServer version 3.7.0\n").as_deref(),
        Some("3.7.0")
    );
    assert_eq!(parse_server_version("nothing"), None);
}

/// The events a `--json` run of the snapshot pipeline would print.
fn snapshot_events() -> Vec<crate::progress::json::JsonEvent> {
    let collected = std::sync::Arc::new(std::sync::Mutex::new(Vec::new()));
    let sink = {
        let collected = collected.clone();
        move |event: &crate::progress::json::JsonEvent| {
            collected.lock().expect("event lock").push(event.clone());
        }
    };
    let reporter = crate::progress::Reporter::json(sink);
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    create::build_with(
        &manager,
        staging(&manager, ID),
        &inputs,
        &probe,
        &tools(),
        &reporter,
    )
    .expect("snapshot created with progress");
    let collected = collected.lock().expect("event lock");
    collected.clone()
}

#[test]
fn snapshot_progress_reports_each_step_and_each_disk_copy() {
    let events = snapshot_events();
    assert!(!events.is_empty(), "the snapshot must report progress");
    for event in &events {
        assert_eq!(event.schema, crate::progress::json::SCHEMA);
        let rendered = event.render().expect("every event renders");
        assert!(!rendered.contains('\n'), "one event per line: {rendered}");
    }
    // The step spinner starts somewhere in the stream and the operation ends
    // last, after every disk copy.
    assert!(events
        .iter()
        .any(|event| event.event == "operation_start" && event.operation == "snapshot"));
    assert!(events
        .iter()
        .any(|event| event.operation == "snapshot" && event.phase.as_deref() == Some("start")));
    let last = events.last().expect("an end event exists");
    assert_eq!(last.event, "operation_end");
    assert_eq!(last.operation, "snapshot create");
    assert_eq!(last.item.as_deref(), Some(ID));
    assert!(last.duration_ms.is_some());
}

#[test]
fn snapshot_progress_lists_both_vm_disks_in_copy_order() {
    let events = snapshot_events();
    let disks: Vec<&crate::progress::json::JsonEvent> = events
        .iter()
        .filter(|event| event.operation == "snapshot disk")
        .collect();
    assert!(disks.iter().any(|event| event.event == "operation_start"));
    let total = disks
        .iter()
        .find_map(|event| event.progress.and_then(|progress| progress.total))
        .expect("the disk bar knows its total");
    assert_eq!(total, 2);
    let copies: Vec<String> = disks
        .iter()
        .filter(|event| event.event == "operation_progress")
        .filter_map(|event| event.item.clone())
        .collect();
    assert_eq!(copies.len(), 2, "one event per disk: {copies:?}");
    assert!(
        copies.iter().all(|copy| copy.contains(".qcow2")),
        "every item names its disk: {copies:?}"
    );
    assert_eq!(
        disks.last().expect("finish").event,
        "operation_end",
        "the disk bar closes"
    );
    // Every message the step spinner rendered names a step of the pipeline.
    let messages: Vec<String> = events
        .iter()
        .filter(|event| event.operation == "snapshot")
        .filter_map(|event| event.message.clone())
        .collect();
    assert!(!messages.is_empty(), "the steps are reported: {events:?}");
    assert!(
        messages
            .last()
            .is_some_and(|message| message.starts_with("snapshot published at ")),
        "messages: {messages:?}"
    );
}

#[test]
fn a_quiet_reporter_renders_no_snapshot_event() {
    let (root, kind_config, host_state) = lab();
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let inputs = SnapshotInputs::resolve(&request(&kind_config, &host_state)).expect("inputs");
    let directory = manager.layout().staging_dir(&inputs.snapshot_id);
    fs::create_dir_all(&directory).expect("staging");
    let probe = LabRunner {
        inner: runner(),
        etcd_path: directory.join(ETCD_FILE),
        argv: std::cell::RefCell::new(Vec::new()),
    };
    let path = create::build_with(
        &manager,
        staging(&manager, ID),
        &inputs,
        &probe,
        &tools(),
        &crate::progress::Reporter::quiet(),
    )
    .expect("snapshot created quietly");
    assert!(path.join("metadata.json").is_file());
}
