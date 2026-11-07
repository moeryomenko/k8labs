//! A real published snapshot writer for the tests.
//!
//! A snapshot written here has a real journal, real metadata, and real digests,
//! so "trusted" means to a test exactly what it means to retention.

use std::fs;
use std::path::Path;

use crate::snapshot::create::vm_file_name;
use crate::snapshot::journal::{JournalStep, SnapshotJournal};
use crate::snapshot::metadata::{
    EtcdSnapshot, KindClusterIdentity, MetadataPaths, RestorePathMode, SnapshotMetadata,
    SnapshotStatus, SNAPSHOT_SCHEMA_VERSION,
};
use crate::snapshot::{
    publish, CopyMode, DiskCopy, SnapshotManager, CAPI_STATE_FILE, ETCD_FILE, KIND_CONFIG_FILE,
};

/// Write one published snapshot with a real journal and metadata.
///
/// The order mirrors the production pipeline: the metadata is written while the
/// journal is still running, the journal is then marked complete, and the
/// digests are re-recorded so the completed journal's own digest matches.
pub(crate) fn publish_snapshot(
    manager: &SnapshotManager,
    id: &str,
    created_at: u64,
    disks: &[&str],
) {
    let layout = manager.ensure_layout().expect("layout");
    let staging = layout.staging_dir(id);
    fs::create_dir_all(&staging).expect("staging");
    fs::write(staging.join(ETCD_FILE), format!("etcd for {id}")).expect("etcd");
    fs::write(staging.join(KIND_CONFIG_FILE), b"kind: Cluster\n").expect("kind config");
    fs::write(staging.join(CAPI_STATE_FILE), b"items: []\n").expect("capi state");
    let mut journal = SnapshotJournal::begin(manager.cluster(), id, created_at);
    journal.write(&staging).expect("journal");

    let mut vm_disks = Vec::new();
    for machine in disks {
        let file = vm_file_name(machine);
        fs::write(staging.join(&file), format!("disk {machine}")).expect("disk");
        vm_disks.push(DiskCopy {
            machine: (*machine).to_string(),
            source: format!("/host/vms/{machine}-root.qcow2"),
            file: file.clone(),
            copy_mode: CopyMode::Reflink,
            size: fs::metadata(staging.join(&file)).expect("metadata").len(),
            sha256: "0".repeat(64),
        });
    }
    let mut files = record_files(&staging, &vm_disks);
    let config_sha = files[1].sha256.clone();

    let mut metadata = SnapshotMetadata {
        schema_version: SNAPSHOT_SCHEMA_VERSION,
        id: id.to_string(),
        cluster: manager.cluster().to_string(),
        kind_cluster: "k8labs-mgmt".to_string(),
        created_at,
        status: SnapshotStatus::Complete,
        tool_version: "0.1.0".to_string(),
        paths: MetadataPaths::default(),
        etcd: EtcdSnapshot {
            file: ETCD_FILE.to_string(),
            member: "k8labs-mgmt-control-plane".to_string(),
            peer_url: "https://10.89.0.3:2380".to_string(),
            endpoint: "https://127.0.0.1:2379".to_string(),
            revision: 100,
            keys: 10,
            size: 12,
            server_version: "3.7.0".to_string(),
        },
        kind: KindClusterIdentity {
            name: "k8labs-mgmt".to_string(),
            node: "k8labs-mgmt-control-plane".to_string(),
            config_file: KIND_CONFIG_FILE.to_string(),
            config_sha256: config_sha,
        },
        kind_pki: None,
        restore_path: RestorePathMode::Etcd,
        files,
        vm_disks,
        dependencies: Vec::new(),
        restores: Vec::new(),
        note: None,
    };
    metadata.write(&staging).expect("metadata");

    for (index, step) in JournalStep::all().iter().enumerate() {
        journal.complete_step(*step, JournalStep::Completed, created_at + index as u64);
    }
    journal.write(&staging).expect("journal completed");

    files = record_files(&staging, &metadata.vm_disks);
    metadata.files = files;
    metadata.write(&staging).expect("metadata");
    publish(&layout, id, &staging).expect("published");
}

/// Every file a snapshot records, with its digest as it is on disk now.
fn record_files(staging: &Path, disks: &[DiskCopy]) -> Vec<crate::snapshot::SnapshotFile> {
    let mut names = vec![ETCD_FILE, KIND_CONFIG_FILE, CAPI_STATE_FILE];
    names.extend(disks.iter().map(|disk| disk.file.as_str()));
    names.push(crate::snapshot::JOURNAL_FILE);
    names
        .iter()
        .map(|name| crate::snapshot::SnapshotFile::record(staging, name).expect("recorded"))
        .collect()
}
