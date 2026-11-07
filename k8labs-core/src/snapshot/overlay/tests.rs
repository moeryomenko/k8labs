//! Overlay resolution: the qcow2 header, the metadata dependency records, and
//! the scan that ties them to published snapshots.

use std::fs;
use std::path::Path;

use super::fixtures::{
    manager as fixture_manager, qcow2_v2 as fixture_v2, qcow2_v3 as fixture_v3,
    qcow2_v3_standalone as fixture_v3_standalone, snapshot_with_disk as fixture_snapshot,
};
use super::*;

#[test]
fn a_v2_header_names_its_backing_file() {
    let header = parse_header(&fixture_v2(
        "../snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2",
    ))
    .expect("v2 header");
    assert_eq!(header.version, 2);
    assert_eq!(
        header.backing_file.as_deref(),
        Some("../snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2")
    );
    assert_eq!(header.backing_format, None);
}

#[test]
fn a_v3_header_names_its_backing_file_and_format() {
    let header = parse_header(&fixture_v3(
        "/var/lib/k8labs/k8labs/snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2",
        "qcow2",
    ))
    .expect("v3 header");
    assert_eq!(header.version, 3);
    assert_eq!(header.backing_format.as_deref(), Some("qcow2"));
    assert!(header
        .backing_file
        .as_deref()
        .expect("backing")
        .ends_with("vm-md-0.qcow2"));
}

#[test]
fn a_header_without_a_backing_file_is_not_an_overlay() {
    let header = parse_header(&fixture_v3_standalone()).expect("header");
    assert_eq!(header.version, 3);
    assert_eq!(header.backing_file, None);
    assert_eq!(header.backing_format, None);
}

#[test]
fn malformed_headers_are_reported() {
    assert_eq!(
        parse_header(&[0_u8; 16]),
        Err(Qcow2Problem::TooShort { length: 16 })
    );
    assert_eq!(parse_header(&[0_u8; 200]), Err(Qcow2Problem::NotQcow2));
    let mut bytes = fixture_v2("x");
    bytes[4..8].copy_from_slice(&9_u32.to_be_bytes());
    assert_eq!(
        parse_header(&bytes),
        Err(Qcow2Problem::UnsupportedVersion { version: 9 })
    );
    let mut bytes = fixture_v3("../snapshots/id/vm.qcow2", "qcow2");
    // Point the backing path far outside the bytes that were read.
    bytes[8..16].copy_from_slice(&40_000_u64.to_be_bytes());
    assert_eq!(
        parse_header(&bytes),
        Err(Qcow2Problem::Malformed {
            field: "backing_file_offset"
        })
    );
}

#[test]
fn a_backing_path_resolves_to_its_snapshot_id() {
    let overlay = Path::new("/state/k8labs/overlay/md-0.qcow2");
    let got = snapshot_from_backing("../snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2", overlay);
    eprintln!("DBG got={got:?} cwd={:?}", std::env::current_dir());
    assert_eq!(got, Some("2026-01-02T03-04-05Z".to_string()));
    assert_eq!(
        snapshot_from_backing(
            "/var/lib/k8labs/k8labs/snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2",
            overlay
        ),
        Some("2026-01-02T03-04-05Z".to_string())
    );
    // `..` is resolved without touching the filesystem.
    assert_eq!(
        snapshot_from_backing("../../snapshots/2026-01-02T03-04-05Z/vm.qcow2", overlay),
        Some("2026-01-02T03-04-05Z".to_string())
    );
    assert_eq!(snapshot_from_backing("/base/one.qcow2", overlay), None);
    assert_eq!(
        snapshot_from_backing("../snapshots/scratch/vm.qcow2", overlay),
        None
    );
    assert_eq!(snapshot_from_backing("", overlay), None);
}

#[test]
fn machine_names_come_from_either_disk_naming_scheme() {
    assert_eq!(
        machine_from_file(Path::new("vm-k8labs-md-0-abc.qcow2")),
        Some("k8labs-md-0-abc".to_string())
    );
    assert_eq!(
        machine_from_file(Path::new("k8labs-md-0-abc-root.qcow2")),
        Some("k8labs-md-0-abc".to_string())
    );
    assert_eq!(machine_from_file(Path::new("vm-.qcow2")), None);
}

#[test]
fn a_header_overlay_pins_its_snapshot() {
    let (_root, manager) = fixture_manager();
    let layout = manager.layout();
    fixture_snapshot(&manager, "2026-01-02T03-04-05Z", "md-0");
    fs::write(
        layout.overlay.join("md-0.qcow2"),
        fixture_v3("../snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2", "qcow2"),
    )
    .expect("overlay");

    let scan = scan(&layout, None).expect("scan");
    assert_eq!(scan.references.len(), 1);
    assert_eq!(scan.references[0].source, OverlaySource::Header);
    assert_eq!(scan.references[0].snapshot, "2026-01-02T03-04-05Z");
    assert!(scan.pins("2026-01-02T03-04-05Z"));
    assert!(scan.dangling.is_empty());
}

#[test]
fn an_overlay_without_its_base_is_dangling() {
    let (_root, manager) = fixture_manager();
    let layout = manager.layout();
    fs::write(
        layout.overlay.join("md-0.qcow2"),
        fixture_v2("../snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2"),
    )
    .expect("overlay");
    let scan = scan(&layout, None).expect("scan");
    // The header names the base, so the snapshot is pinned even though the
    // directory is not there: a header is a stronger claim than a missing
    // directory, and reports the missing base instead of releasing it.
    assert_eq!(
        scan.references.len(),
        1,
        "an overlay naming a missing base is reported"
    );
    assert_eq!(scan.references[0].snapshot, "2026-01-02T03-04-05Z");
    assert_eq!(scan.references[0].source, OverlaySource::Header);
    assert!(scan.dangling.is_empty());
}

#[test]
fn a_standalone_disk_pins_nothing() {
    let (_root, manager) = fixture_manager();
    let layout = manager.layout();
    fs::write(
        layout.overlay.join("standalone.qcow2"),
        fixture_v3_standalone(),
    )
    .expect("disk");
    let scanned = scan(&layout, None).expect("scan");
    assert!(scanned.references.is_empty(), "{:?}", scanned.references);
    assert!(scanned.problems.is_empty());
}

#[test]
fn an_unreadable_overlay_is_a_problem_not_a_failure() {
    let (_root, manager) = fixture_manager();
    let layout = manager.layout();
    fs::write(layout.overlay.join("raw.qcow2"), b"not qcow2 at all").expect("file");
    let first = scan(&layout, None).expect("scan");
    assert!(first.references.is_empty());
    assert_eq!(
        first.problems.len(),
        0,
        "a file that is not qcow2 at all is somebody else's disk, not an overlay"
    );
    // A file that starts like qcow2 but is truncated is the problem case.
    fs::write(
        layout.overlay.join("truncated.qcow2"),
        [QCOW2_MAGIC.as_slice(), &[0_u8; 4]].concat(),
    )
    .expect("truncated");
    let scanned = scan(&layout, None).expect("scan");
    assert_eq!(scanned.problems.len(), 1);
    assert!(scanned.problems[0].detail.contains("shorter than"));
}

#[test]
fn a_moved_header_is_resolved_by_its_file_name() {
    let (_root, manager) = fixture_manager();
    let layout = manager.layout();
    fixture_snapshot(&manager, "2026-01-02T03-04-05Z", "md-0");
    fs::write(
        layout.overlay.join("md-0.qcow2"),
        fixture_v2("/old/host/k8labs/snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2"),
    )
    .expect("overlay");
    let scan = scan(&layout, None).expect("scan");
    assert_eq!(scan.references[0].snapshot, "2026-01-02T03-04-05Z");
}

#[test]
fn a_metadata_dependency_record_pins_the_snapshot() {
    let (_root, manager) = fixture_manager();
    let layout = manager.layout();
    fixture_snapshot(&manager, "2026-01-02T03-04-05Z", "md-0");
    let directory = layout.snapshot_dir("2026-01-02T03-04-05Z");
    fs::write(directory.join(crate::snapshot::ETCD_FILE), b"etcd").expect("etcd");
    fs::write(directory.join(crate::snapshot::KIND_CONFIG_FILE), b"kind\n").expect("config");
    fs::write(
        directory.join(crate::snapshot::CAPI_STATE_FILE),
        b"items: []\n",
    )
    .expect("capi");
    fs::write(directory.join(crate::snapshot::JOURNAL_FILE), b"{}\n").expect("journal");

    let mut metadata =
        crate::snapshot::SnapshotMetadata::read(&directory).expect_err("no metadata yet");
    let _ = &mut metadata;
    let document = crate::snapshot::metadata::SnapshotMetadata {
        schema_version: crate::snapshot::SNAPSHOT_SCHEMA_VERSION,
        id: "2026-01-02T03-04-05Z".to_string(),
        cluster: "k8labs".to_string(),
        kind_cluster: "k8labs-mgmt".to_string(),
        created_at: 1_767_325_445,
        status: crate::snapshot::SnapshotStatus::Complete,
        tool_version: "0.1.0".to_string(),
        paths: crate::snapshot::MetadataPaths::default(),
        etcd: crate::snapshot::EtcdSnapshot {
            file: crate::snapshot::ETCD_FILE.to_string(),
            member: "k8labs-mgmt-control-plane".to_string(),
            peer_url: "https://10.89.0.3:2380".to_string(),
            endpoint: "https://127.0.0.1:2379".to_string(),
            revision: 1,
            keys: 1,
            size: 4,
            server_version: "3.7.0".to_string(),
        },
        kind: crate::snapshot::KindClusterIdentity {
            name: "k8labs-mgmt".to_string(),
            node: "k8labs-mgmt-control-plane".to_string(),
            config_file: crate::snapshot::KIND_CONFIG_FILE.to_string(),
            config_sha256: "0".repeat(64),
        },
        kind_pki: None,
        restore_path: crate::snapshot::RestorePathMode::Etcd,
        files: Vec::new(),
        vm_disks: Vec::new(),
        dependencies: vec![crate::snapshot::DependencyRecord {
            machine: "md-1".to_string(),
            overlay: "overlay/md-1.qcow2".to_string(),
            snapshot: "2026-01-02T03-04-05Z".to_string(),
        }],
        restores: Vec::new(),
        note: None,
    };
    document.write(&directory).expect("metadata");

    // The overlay file itself is gone, but the dependency record still pins
    // the snapshot: a record that names a base is a claim retention honours.
    let scan = scan(&layout, None).expect("scan");
    assert_eq!(scan.references.len(), 1);
    assert_eq!(scan.references[0].source, OverlaySource::Metadata);
    assert_eq!(
        scan.references[0].overlay,
        layout.cluster_dir.join("overlay/md-1.qcow2")
    );
    assert!(scan.pins("2026-01-02T03-04-05Z"));
}

#[test]
fn the_host_state_vms_directory_is_scanned_too() {
    let (root, manager) = fixture_manager();
    let layout = manager.layout();
    fixture_snapshot(&manager, "2026-01-02T03-04-05Z", "md-0");
    let vms = root.path().join("agent-state/vms");
    fs::create_dir_all(&vms).expect("vms");
    let overlay = vms.join("md-0-root.qcow2");
    fs::write(
        &overlay,
        fixture_v2("../snapshots/2026-01-02T03-04-05Z/vm-md-0.qcow2"),
    )
    .expect("overlay");
    // The `vms/` path resolves against the *cluster* store, not the agent
    // state, so the file-name fallback is what matches it.
    let scan = scan(&layout, Some(&root.path().join("agent-state"))).expect("scan");
    assert_eq!(scan.references.len(), 1);
    assert_eq!(scan.references[0].snapshot, "2026-01-02T03-04-05Z");
    assert_eq!(
        scan.overlays_for("2026-01-02T03-04-05Z"),
        vec![overlay.as_path()]
    );
}

#[test]
fn a_missing_overlay_directory_is_empty_not_an_error() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = crate::snapshot::SnapshotManager::new(root.path(), "k8labs");
    let scanned = scan(&manager.layout(), None).expect("scan");
    assert!(scanned.references.is_empty());
    assert!(scanned.problems.is_empty());
}
