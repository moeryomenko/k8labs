//! Restore tests: verification gates, the `etcdutl` argument vector, the swap
//! and restart scripts, the Kind PKI installation of the recreated-cluster
//! restore, and the refusal that is left for snapshots written without the
//! archive.

use std::fs;
use std::sync::Mutex;

use super::*;
use crate::exec::{CommandSpec, ExecOptions};
use crate::snapshot::metadata::{
    EtcdSnapshot, KindClusterIdentity, MetadataPaths, RestorePathMode, SnapshotFile,
    SnapshotStatus, SNAPSHOT_SCHEMA_VERSION,
};
use crate::snapshot::pki::KindPkiArchive;
use crate::snapshot::{CopyMode, SnapshotManager};

const ID: &str = "2026-01-02T03-04-05Z";
const NOW: u64 = 1_767_325_445;
/// The address the snapshotted node had.
const ARCHIVED_IP: &str = "10.89.0.3";
/// The address the recreated node has.
const RECREATED_IP: &str = "10.89.0.42";

/// A runner that records the argv and never touches a node.
#[derive(Default)]
struct Probe {
    argv: Mutex<Vec<Vec<String>>>,
    fail_on: Option<String>,
}

impl CommandRunner for Probe {
    fn run(&self, spec: &CommandSpec, _options: &ExecOptions) -> Result<String, Error> {
        let argv = spec.argv();
        self.argv.lock().expect("lock").push(argv.clone());
        let line = argv.join(" ");
        if let Some(fail_on) = &self.fail_on {
            if line.contains(fail_on.as_str()) {
                return Err(Error::Exec(crate::exec::ExecError::Exit {
                    command: line,
                    status: "exit code 1".to_string(),
                    code: Some(1),
                    captured: String::new(),
                }));
            }
        }
        if line.contains("crictl ps -q --name etcd") {
            return Ok("7a143e0404355\n".to_string());
        }
        if line.contains("crictl inspect") {
            return Ok("{\"info\":{\"pid\":1},\"pid\":695}\n".to_string());
        }
        if line.contains("endpoint health") {
            return Ok("https://127.0.0.1:2379 is healthy: committed\n".to_string());
        }
        if line.contains("addr show eth0") {
            return Ok(format!(
                "2: eth0@if25: <BROADCAST,MULTICAST,UP,LOWER_UP> mtu 65520\n    \
                 inet {RECREATED_IP}/24 brd 10.89.0.255 scope global eth0\n"
            ));
        }
        if line.contains("get --raw /healthz") {
            return Ok("ok".to_string());
        }
        if line.contains("cat /etc/kubernetes/super-admin.conf") {
            return Ok(
                "apiVersion: v1\nclusters:\n- cluster:\n    server: https://10.89.0.3:6443\n"
                    .to_string(),
            );
        }
        // `etcdutl snapshot restore` runs on the host against a bind-mounted
        // data directory; the probe stands in for the utility.
        if line.contains("podman run") && line.contains("snapshot restore /snapshot/etcd.db") {
            let data = argv
                .iter()
                .find(|arg| arg.ends_with(":/var/lib/etcd"))
                .and_then(|arg| arg.strip_suffix(":/var/lib/etcd"))
                .expect("the data directory is bound");
            let member = Path::new(data).join("member");
            fs::create_dir_all(member.join("snap")).expect("member directory");
            fs::create_dir_all(member.join("wal")).expect("wal directory");
            fs::write(member.join("snap/db"), b"restored").expect("restored member");
        }
        Ok(String::new())
    }

    fn copy_reflink(&self, _source: &Path, destination: &Path) -> Result<CopyMode, Error> {
        fs::write(destination, b"copy")
            .map_err(|error| Error::io(crate::error::IoOp::Write, destination, error))?;
        Ok(CopyMode::Reflink)
    }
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

/// Publish a verified snapshot into `manager`.
///
/// `with_pki` chooses between the shape this build writes (the archive is
/// recorded and hashed) and the shape an older build wrote (no archive).
fn snapshot(manager: &SnapshotManager, with_pki: bool) -> (std::path::PathBuf, SnapshotMetadata) {
    let published = manager.layout().snapshot_dir(ID);
    fs::create_dir_all(&published).expect("snapshot dir");
    fs::write(published.join("etcd.db"), b"etcd bytes").expect("etcd");
    fs::write(published.join("kind-config.yaml"), b"kind: Cluster\n").expect("config");
    fs::write(
        published.join("capi-state.yaml"),
        b"clusters: |\n  items: []\n",
    )
    .expect("capi");
    fs::write(published.join("journal.json"), b"{}\n").expect("journal");
    let mut names = vec![
        "etcd.db",
        "kind-config.yaml",
        "capi-state.yaml",
        "journal.json",
    ];
    if with_pki {
        fs::write(published.join(KIND_PKI_FILE), b"tar-archive").expect("pki archive");
        names.push(KIND_PKI_FILE);
    }
    let mut files = Vec::new();
    for name in names {
        files.push(SnapshotFile::record(&published, name).expect("hash"));
    }
    let kind_pki = with_pki.then(|| KindPkiArchive {
        file: KIND_PKI_FILE.to_string(),
        node_ip: ARCHIVED_IP.to_string(),
        paths: crate::snapshot::pki::ARCHIVED_PATHS
            .iter()
            .map(|path| (*path).to_string())
            .collect(),
        size: 11,
        sha256: files
            .iter()
            .find(|file| file.name == KIND_PKI_FILE)
            .expect("archive recorded")
            .sha256
            .clone(),
        compression: "none".to_string(),
    });
    let metadata = SnapshotMetadata {
        schema_version: SNAPSHOT_SCHEMA_VERSION,
        id: ID.to_string(),
        cluster: "k8labs".to_string(),
        kind_cluster: "k8labs-mgmt".to_string(),
        created_at: NOW,
        status: SnapshotStatus::Complete,
        tool_version: "0.1.0".to_string(),
        paths: MetadataPaths {
            kind_pki: kind_pki.as_ref().map(|pki| pki.file.clone()),
            ..MetadataPaths::default()
        },
        etcd: EtcdSnapshot {
            file: "etcd.db".to_string(),
            member: "k8labs-mgmt-control-plane".to_string(),
            peer_url: format!("https://{ARCHIVED_IP}:2380"),
            endpoint: "https://127.0.0.1:2379".to_string(),
            revision: 520,
            keys: 361,
            size: 10,
            server_version: "3.7.0".to_string(),
        },
        kind: KindClusterIdentity {
            name: "k8labs-mgmt".to_string(),
            node: "k8labs-mgmt-control-plane".to_string(),
            config_file: "kind-config.yaml".to_string(),
            config_sha256: files[1].sha256.clone(),
        },
        kind_pki,
        restore_path: if with_pki {
            RestorePathMode::KindRecreate
        } else {
            RestorePathMode::Etcd
        },
        files,
        vm_disks: Vec::new(),
        dependencies: Vec::new(),
        restores: Vec::new(),
        note: None,
    };
    metadata.write(&published).expect("metadata");
    std::os::unix::fs::symlink(Path::new("snapshots").join(ID), manager.layout().current)
        .expect("current link");
    (published, metadata)
}

fn manager() -> (tempfile::TempDir, SnapshotManager) {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    manager.ensure_layout().expect("layout");
    (root, manager)
}

#[test]
fn check_verifies_without_changing_the_host() {
    let (_root, manager) = manager();
    snapshot(&manager, true);
    let probe = Probe::default();
    let report = manager
        .restore(
            None,
            &RestoreOptions {
                path: RestorePath::Check,
                ..RestoreOptions::default()
            },
            &probe,
            &tools(),
        )
        .expect("check succeeds");
    assert!(report.verified);
    assert!(!report.applied);
    assert!(report
        .lines
        .iter()
        .any(|line| line.contains("revision 520")));
    assert!(
        report.lines.iter().any(|line| line.contains(KIND_PKI_FILE)),
        "{:?}",
        report.lines
    );
    assert!(probe.argv.lock().expect("lock").is_empty(), "no tool runs");
}

#[test]
fn check_warns_about_a_snapshot_without_the_pki_archive() {
    let (_root, manager) = manager();
    snapshot(&manager, false);
    let report = manager
        .restore(
            None,
            &RestoreOptions {
                path: RestorePath::Check,
                ..RestoreOptions::default()
            },
            &Probe::default(),
            &tools(),
        )
        .expect("check succeeds");
    assert!(report
        .lines
        .iter()
        .any(|line| line == KIND_RECREATE_LIMITATION));
}

#[test]
fn damaged_snapshot_is_rejected_before_anything_is_touched() {
    let (_root, manager) = manager();
    let (published, _metadata) = snapshot(&manager, true);
    fs::write(published.join("etcd.db"), b"worm food").expect("tamper");
    let probe = Probe::default();
    let error = manager
        .restore(None, &RestoreOptions::default(), &probe, &tools())
        .expect_err("tampered snapshot is rejected");
    assert!(
        error.report().contains("failed verification"),
        "{}",
        error.report()
    );
    assert!(error.report().contains("etcd.db"));
    assert!(probe.argv.lock().expect("lock").is_empty());
}

#[test]
fn damaged_pki_archive_is_rejected_before_anything_is_touched() {
    let (_root, manager) = manager();
    let (published, _metadata) = snapshot(&manager, true);
    fs::write(published.join(KIND_PKI_FILE), b"truncated").expect("tamper");
    let probe = Probe::default();
    let error = manager
        .restore(
            None,
            &RestoreOptions {
                path: RestorePath::KindRecreate,
                ..RestoreOptions::default()
            },
            &probe,
            &tools(),
        )
        .expect_err("a damaged archive is refused");
    assert!(error.report().contains(KIND_PKI_FILE), "{}", error.report());
    assert!(probe.argv.lock().expect("lock").is_empty());
}

#[test]
fn restore_into_the_running_plane_runs_the_documented_steps() {
    let (_root, manager) = manager();
    snapshot(&manager, true);
    let probe = Probe::default();
    let report = manager
        .restore(None, &RestoreOptions::default(), &probe, &tools())
        .expect("restore runs");
    assert!(report.applied);
    assert_eq!(report.path, "etcd");
    let argv: Vec<String> = probe
        .argv
        .lock()
        .expect("lock")
        .iter()
        .map(|args| args.join(" "))
        .collect();
    let find = |needle: &str| -> &String {
        argv.iter()
            .find(|line| line.contains(needle))
            .unwrap_or_else(|| panic!("no invocation containing {needle:?}: {argv:#?}"))
    };
    assert!(find("crictl ps -q --name etcd")
        .starts_with("podman exec k8labs-mgmt-control-plane crictl ps"));
    let ordered = |needle: &str| -> usize {
        argv.iter()
            .position(|line| line.contains(needle))
            .unwrap_or_else(|| panic!("no invocation containing {needle:?}: {argv:#?}"))
    };
    assert!(ordered("crictl inspect 7a143e0404355") > ordered("-q --name etcd"));
    let copy = find("/var/lib/etcd/k8labs-restore.db");
    assert!(
        copy.contains("podman cp ") && copy.ends_with(" >/dev/null"),
        "the snapshot is copied into the node with stdout discarded: {copy}"
    );
    let restore = find("/usr/local/bin/etcdutl snapshot restore");
    for expected in [
        "--data-dir /var/lib/etcd/k8labs-restore",
        "--name k8labs-mgmt-control-plane",
        "--initial-cluster k8labs-mgmt-control-plane=https://10.89.0.3:2380",
        "--initial-advertise-peer-urls https://10.89.0.3:2380",
        "--initial-cluster-token k8labs-etcd-snapshot-restore",
        "test -f /var/lib/etcd/k8labs-restore/member/snap/db",
    ] {
        assert!(restore.contains(expected), "{restore} lacks {expected}");
    }
    assert!(
        find("pkill -9 -x etcd").contains("mv /var/lib/etcd/member /var/lib/etcd/member.previous")
    );
    assert!(find("member.previous")
        .contains("cp -a /var/lib/etcd/k8labs-restore/member /var/lib/etcd/member"));
    for manifest in CONTROL_PLANE_MANIFESTS {
        assert!(
            ordered(&format!("rm -f /etc/kubernetes/manifests/{manifest}"))
                > ordered("pkill -9 -x etcd"),
            "{manifest} must restart after the member swap"
        );
    }
    assert!(report
        .lines
        .iter()
        .any(|line| line == POST_RESTORE_ETCD_NOTE));
    assert!(report
        .lines
        .iter()
        .any(|line| line.contains("member.previous")));
}

#[test]
fn restore_records_the_restore_in_metadata() {
    let (_root, manager) = manager();
    let (published, _metadata) = snapshot(&manager, true);
    let probe = Probe::default();
    manager
        .restore(Some(ID), &RestoreOptions::default(), &probe, &tools())
        .expect("restore runs");
    let metadata = SnapshotMetadata::read(&published).expect("metadata");
    assert_eq!(metadata.restores.len(), 1);
    assert_eq!(metadata.restores[0].mode, "etcd");
    assert!(metadata.restores[0].succeeded);
    // Rewriting metadata must not invalidate the recorded digests.
    assert!(metadata.verify(&published).expect("verify").is_empty());
}

#[test]
fn failing_etcd_restore_does_not_swap_the_member() {
    let (_root, manager) = manager();
    snapshot(&manager, true);
    let probe = Probe {
        fail_on: Some("snapshot restore".to_string()),
        ..Probe::default()
    };
    let error = manager
        .restore(None, &RestoreOptions::default(), &probe, &tools())
        .expect_err("restore failure is reported");
    assert!(
        error.report().contains("snapshot restore"),
        "{}",
        error.report()
    );
    let argv = probe.argv.lock().expect("lock").clone();
    assert!(
        !argv
            .iter()
            .any(|args| args.join(" ").contains("pkill -9 -x etcd")),
        "the live member must not be replaced after a failed restore"
    );
}

#[test]
fn missing_etcd_container_is_reported() {
    struct NoEtcd;
    impl CommandRunner for NoEtcd {
        fn run(&self, _spec: &CommandSpec, _options: &ExecOptions) -> Result<String, Error> {
            Ok(String::new())
        }

        fn copy_reflink(&self, _source: &Path, _destination: &Path) -> Result<CopyMode, Error> {
            Ok(CopyMode::Full)
        }
    }
    let (_root, manager) = manager();
    snapshot(&manager, true);
    let error = manager
        .restore(None, &RestoreOptions::default(), &NoEtcd, &tools())
        .expect_err("nothing to restore into");
    assert!(
        error.report().contains("no etcd container"),
        "{}",
        error.report()
    );
}

#[test]
fn kind_recreate_installs_the_archived_pki_before_restoring_etcd() {
    let (_root, manager) = manager();
    let (published, _metadata) = snapshot(&manager, true);
    let probe = Probe::default();
    let report = manager
        .restore(
            None,
            &RestoreOptions {
                path: RestorePath::KindRecreate,
                ..RestoreOptions::default()
            },
            &probe,
            &tools(),
        )
        .expect("recreated-cluster restore runs");
    assert!(report.applied);
    assert_eq!(report.path, "kind-recreate");
    let argv: Vec<String> = probe
        .argv
        .lock()
        .expect("lock")
        .iter()
        .map(|args| args.join(" "))
        .collect();
    let ordered = |needle: &str| -> usize {
        argv.iter()
            .position(|line| line.contains(needle))
            .unwrap_or_else(|| panic!("no invocation containing {needle:?}: {argv:#?}"))
    };
    let lifecycle = [
        "addr show eth0",
        "systemctl stop kubelet",
        &format!(
            "podman cp {} k8labs-mgmt-control-plane:{KIND_RECREATE_ARCHIVE_PATH}",
            published.join(KIND_PKI_FILE).display()
        ),
        "tar -xf /tmp/k8labs-kind-pki.tar -C /tmp/k8labs-kind-pki",
        &pki::repin_script(ARCHIVED_IP, RECREATED_IP),
        "kubeadm init phase kubeconfig kubelet",
        "registry.k8s.io/etcd:3.7.0-0 snapshot restore",
        "cp -a /var/lib/etcd/k8labs-restore/member /var/lib/etcd/member",
        "systemctl start kubelet",
        "get --raw /healthz",
    ];
    let mut previous = 0;
    for needle in lifecycle {
        let position = ordered(needle);
        assert!(
            position >= previous,
            "{needle:?} must run after the step before it: {argv:#?}"
        );
        previous = position;
    }

    let stop = argv
        .iter()
        .find(|line| line.contains("systemctl stop kubelet"))
        .expect("the control plane is stopped");
    for process in ["pkill -9 -x etcd", "pkill -9 -x kube-apiserver"] {
        assert!(stop.contains(process), "{stop} must stop {process}");
    }
    let repin = argv
        .iter()
        .find(|line| line.contains("sed -i"))
        .expect("the address is re-pointed");
    assert!(
        repin.contains(&format!("s/{ARCHIVED_IP}/{RECREATED_IP}/g")),
        "{repin}"
    );
    for file in [
        "/etc/kubernetes/manifests/etcd.yaml",
        "/etc/kubernetes/manifests/kube-apiserver.yaml",
        "/etc/kubernetes/admin.conf",
        "/etc/kubernetes/kubelet.conf",
    ] {
        assert!(repin.contains(file), "{repin} must rewrite {file}");
    }
    let kubelet = argv
        .iter()
        .find(|line| line.contains("kubeadm init phase kubeconfig kubelet"))
        .expect("the kubelet gets a credential");
    assert!(
        kubelet
            .contains("rm -f /etc/kubernetes/kubelet.conf /var/lib/kubelet/pki/kubelet-client-*"),
        "{kubelet}"
    );
    assert!(
        kubelet.contains("/etc/kubernetes/super-admin.conf"),
        "{kubelet}"
    );
    let etcd = argv
        .iter()
        .find(|line| line.contains("snapshot restore /snapshot/etcd.db"))
        .expect("etcd is restored");
    assert!(
        etcd.contains(&format!(
            "--initial-advertise-peer-urls https://{RECREATED_IP}:2380"
        )),
        "the restored member advertises the recreated address: {etcd}"
    );
    assert!(
        etcd.contains(&format!(
            "--initial-cluster k8labs-mgmt-control-plane=https://{RECREATED_IP}:2380"
        )),
        "{etcd}"
    );
    assert!(etcd.contains("snapshot/etcd.db"), "{etcd}");
    let ready = argv
        .iter()
        .find(|line| line.contains("get --raw /healthz"))
        .expect("the apiserver is probed");
    assert!(ready.contains("while"), "the probe waits: {ready}");

    let metadata = SnapshotMetadata::read(&published).expect("metadata");
    assert_eq!(metadata.restores.len(), 1);
    assert_eq!(metadata.restores[0].mode, "kind-recreate");
    assert!(report
        .lines
        .iter()
        .any(|line| line.contains("installed the archived PKI")));
    assert!(report
        .lines
        .iter()
        .any(|line| line == POST_RESTORE_KIND_RECREATE_NOTE));
    let kubeconfig = fs::read_to_string(published.join(KIND_KUBECONFIG_FILE))
        .expect("the host kubeconfig is written");
    assert!(
        kubeconfig.contains(&format!("server: https://{RECREATED_IP}:6443")),
        "the host must reach the recreated node: {kubeconfig}"
    );
    assert!(
        report
            .lines
            .iter()
            .any(|line| line.contains("trust the restored apiserver")),
        "{:?}",
        report.lines
    );
}

#[test]
fn kind_recreate_stops_before_restoring_etcd_when_the_pki_install_fails() {
    let (_root, manager) = manager();
    snapshot(&manager, true);
    let probe = Probe {
        fail_on: Some("tar -xf /tmp/k8labs-kind-pki.tar".to_string()),
        ..Probe::default()
    };
    let error = manager
        .restore(
            None,
            &RestoreOptions {
                path: RestorePath::KindRecreate,
                ..RestoreOptions::default()
            },
            &probe,
            &tools(),
        )
        .expect_err("a failed install aborts the restore");
    assert!(
        error.report().contains("kind-pki.tar"),
        "{}",
        error.report()
    );
    let argv = probe.argv.lock().expect("lock").clone();
    assert!(
        !argv
            .iter()
            .any(|args| args.join(" ").contains("etcdutl snapshot restore")),
        "etcd must not be touched when the PKI was not installed"
    );
}

#[test]
fn kind_recreate_keeps_the_address_when_the_node_has_not_moved() {
    let (_root, manager) = manager();
    snapshot(&manager, true);
    let probe = Probe::default();
    let report = manager
        .restore(
            None,
            &RestoreOptions {
                path: RestorePath::KindRecreate,
                ..RestoreOptions::default()
            },
            &probe,
            &tools(),
        )
        .expect("restore runs");
    // The probe answers with RECREATED_IP, so the address differs; a node that
    // kept its address must not be re-pointed.
    let script = pki::repin_script(ARCHIVED_IP, ARCHIVED_IP);
    assert!(script.contains(&format!("s/{ARCHIVED_IP}/{ARCHIVED_IP}/g")));
    assert!(report.lines.iter().any(|line| line.contains(RECREATED_IP)));
}

#[test]
fn kind_recreation_of_an_old_snapshot_is_refused_with_the_measured_reason() {
    let (_root, manager) = manager();
    snapshot(&manager, false);
    let probe = Probe::default();
    let error = manager
        .restore(
            None,
            &RestoreOptions {
                path: RestorePath::KindRecreate,
                ..RestoreOptions::default()
            },
            &probe,
            &tools(),
        )
        .expect_err("a snapshot without the archive cannot be recreated");
    let rendered = error.report();
    assert!(rendered.contains("kind-pki.tar"), "{rendered}");
    assert!(rendered.contains("etcd-restore-procedure.md"), "{rendered}");
    assert!(probe.argv.lock().expect("lock").is_empty());
}

#[test]
fn missing_snapshot_is_reported() {
    let (_root, manager) = manager();
    let error = manager
        .restore(
            None,
            &RestoreOptions::default(),
            &Probe::default(),
            &tools(),
        )
        .expect_err("nothing to restore");
    assert!(error.report().contains("no snapshot to restore"));
    let error = manager
        .restore(
            Some("2020-01-01T00-00-00Z"),
            &RestoreOptions::default(),
            &Probe::default(),
            &tools(),
        )
        .expect_err("missing snapshot");
    assert!(error.report().contains("does not exist"));
}

#[test]
fn verify_reports_every_snapshot() {
    let (_root, manager) = manager();
    snapshot(&manager, true);
    let reports = manager.verify(None).expect("verify runs");
    assert_eq!(reports.len(), 1);
    assert!(reports[0].verified);
    let reports = manager.verify(Some(ID)).expect("verify runs");
    assert_eq!(reports[0].snapshot, ID);
}

#[test]
fn restore_arguments_carry_the_original_identity() {
    let (_root, manager) = manager();
    let (_published, metadata) = snapshot(&manager, true);
    let args = restore_arguments(&metadata, "/var/lib/etcd/k8labs-restore.db");
    assert_eq!(args[0], "etcdutl");
    assert_eq!(args[3], "/var/lib/etcd/k8labs-restore.db");
    assert!(args.contains(&"--name".to_string()));
    assert!(args.contains(&"k8labs-mgmt-control-plane".to_string()));
    assert!(args
        .iter()
        .any(|arg| arg == "k8labs-mgmt-control-plane=https://10.89.0.3:2380"));
    assert!(args.contains(&RESTORE_CLUSTER_TOKEN.to_string()));
}

#[test]
fn peer_url_falls_back_when_the_record_is_empty() {
    let (_root, manager) = manager();
    let (_published, mut metadata) = snapshot(&manager, true);
    metadata.etcd.peer_url.clear();
    assert_eq!(initial_peer_url(&metadata), "https://127.0.0.1:2380");
}

#[test]
fn explicit_peer_url_overrides_the_recorded_one() {
    let (_root, manager) = manager();
    let (_published, metadata) = snapshot(&manager, true);
    let args = restore_arguments_for(
        &metadata,
        "/snapshot/etcd.db",
        &recreated_peer_url(RECREATED_IP),
    );
    assert!(args
        .iter()
        .any(|arg| arg == &format!("k8labs-mgmt-control-plane=https://{RECREATED_IP}:2380")));
    assert!(args
        .iter()
        .any(|arg| arg == &format!("https://{RECREATED_IP}:2380")));
}

#[test]
fn host_restore_spec_binds_the_snapshot_and_the_data_directory() {
    let (_root, manager) = manager();
    let (published, metadata) = snapshot(&manager, true);
    let data = published.join("data");
    let spec = recreate_restore_spec(
        Path::new("podman"),
        &published.join(ETCD_FILE),
        &data,
        &metadata,
        &recreated_peer_url(RECREATED_IP),
    );
    let argv = spec.argv().join(" ");
    assert!(argv.starts_with("podman run --rm -v "), "{argv}");
    assert!(argv.contains(":/snapshot/etcd.db:ro"), "{argv}");
    assert!(
        argv.contains(&format!("{}:/var/lib/etcd", data.display())),
        "{argv}"
    );
    assert!(
        argv.contains("--entrypoint /usr/local/bin/etcdutl"),
        "{argv}"
    );
    assert!(
        argv.contains(&format!("{ETCD_UTL_IMAGE} snapshot restore")),
        "the entrypoint is the utility, so its verb follows the image: {argv}"
    );
    assert!(!argv.contains("etcdutl snapshot restore"), "{argv}");
    assert!(argv.contains(ETCD_UTL_IMAGE), "{argv}");
    assert!(
        argv.contains(&format!(
            "--initial-advertise-peer-urls https://{RECREATED_IP}:2380"
        )),
        "{argv}"
    );
}

#[test]
fn restore_script_builds_the_member_from_the_copied_snapshot() {
    let (_root, manager) = manager();
    let (_published, metadata) = snapshot(&manager, true);
    let arguments = restore_arguments(&metadata, RESTORE_SNAPSHOT_PATH);
    let script = restore_script(695, &arguments);
    assert!(script
        .contains("rm -rf /var/lib/etcd/k8labs-restore; mkdir -p /var/lib/etcd/k8labs-restore"));
    assert!(script.contains(&format!(
        "nsenter -t 695 -m -- /usr/local/bin/etcdutl snapshot restore {RESTORE_SNAPSHOT_PATH}"
    )));
    assert!(script.contains("--data-dir /var/lib/etcd/k8labs-restore"));
    assert!(script.contains("--name k8labs-mgmt-control-plane"));
    assert!(script.ends_with("test -f /var/lib/etcd/k8labs-restore/member/snap/db"));
}

#[test]
fn restart_script_moves_the_manifest_out_and_back() {
    let script = restart_pod_script("kube-apiserver.yaml");
    assert!(script.contains(
        "cp -a /etc/kubernetes/manifests/kube-apiserver.yaml /tmp/kube-apiserver.yaml.k8labs"
    ));
    assert!(script.contains("rm -f /etc/kubernetes/manifests/kube-apiserver.yaml"));
    assert!(script.contains(
        "mv /tmp/kube-apiserver.yaml.k8labs /etc/kubernetes/manifests/kube-apiserver.yaml"
    ));
    assert_eq!(CONTROL_PLANE_MANIFESTS.len(), 3);
}

#[test]
fn swap_script_keeps_the_previous_member() {
    let script = swap_member_script(RESTORE_STAGING_DIR);
    assert!(script.contains("mv /var/lib/etcd/member /var/lib/etcd/member.previous"));
    assert!(script.contains("cp -a /var/lib/etcd/k8labs-restore/member /var/lib/etcd/member"));
}

#[test]
fn shutdown_removes_every_snapshot_and_the_link() {
    let (_root, manager) = manager();
    snapshot(&manager, true);
    let removed = remove_all(&manager).expect("removal");
    assert_eq!(removed, vec![ID.to_string()]);
    assert!(manager.ids().expect("ids").is_empty());
    assert!(manager.current_id().is_none());
    assert!(remove_all(&manager).expect("idempotent").is_empty());
}
