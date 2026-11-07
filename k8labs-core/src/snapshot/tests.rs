//! Store-level tests: timestamp ordering, the atomic `current` replacement,
//! listing, deletion rules, and digest comparison.
//!
//! The timestamp cases are stated in UTC; the expected strings are what
//! `date -u` prints for the same instants.

use std::fs;

use super::*;

#[test]
fn timestamp_ids_sort_chronologically() {
    let ids: Vec<String> = [
        1_767_325_445_u64,
        1_767_325_446,
        1_767_325_500,
        1_769_000_000,
    ]
    .iter()
    .map(|seconds| format_timestamp(*seconds).expect("timestamp"))
    .collect();
    assert_eq!(
        ids,
        vec![
            "2026-01-02T03-44-05Z",
            "2026-01-02T03-44-06Z",
            "2026-01-02T03-45-00Z",
            "2026-01-21T12-53-20Z",
        ]
    );
    let mut shuffled = ids.clone();
    shuffled.reverse();
    shuffled.sort();
    assert_eq!(shuffled, ids, "lexicographic order is chronological order");
}

#[test]
fn timestamp_ids_sort_across_years_and_boundaries() {
    let mut ids = Vec::new();
    for seconds in [
        1_767_225_599_u64, // 2025-12-31T23-59-59Z
        1_767_225_600,     // 2026-01-01T00-00-00Z
        1_767_312_000,     // 2026-01-02T00-00-00Z
        1_767_365_999,     // 2026-01-02T23-59-59Z
        1_767_366_000,     // 2026-01-03T00-00-00Z
    ] {
        ids.push(format_timestamp(seconds).expect("timestamp"));
    }
    assert_eq!(
        ids,
        vec![
            "2025-12-31T23-59-59Z",
            "2026-01-01T00-00-00Z",
            "2026-01-02T00-00-00Z",
            "2026-01-02T14-59-59Z",
            "2026-01-02T15-00-00Z",
        ]
    );
    let mut expected = ids.clone();
    expected.sort();
    assert_eq!(expected, ids);
}

#[test]
fn timestamps_handle_leap_days() {
    assert_eq!(
        format_timestamp(1_709_164_800).expect("2024-02-29"),
        "2024-02-29T00-00-00Z"
    );
    assert_eq!(format_timestamp(0).expect("epoch"), "1970-01-01T00-00-00Z");
}

#[test]
fn snapshot_ids_are_validated() {
    for valid in [
        "2026-01-02T03-04-05Z",
        "2025-12-31T23-59-59Z",
        format_timestamp(1_700_000_000).expect("now").as_str(),
    ] {
        assert!(is_snapshot_id(valid), "{valid} must be valid");
    }
    for invalid in [
        "",
        "2026-01-02-03-04-05Z",
        "2026-13-02T03-04-05Z",
        "2026-00-02T03-04-05Z",
        "2026-01-00T03-04-05Z",
        "2026-01-02T03:04:05Z",
        "2026-01-02T03-04-05",
        "2026-01-02T03-04-05+01",
        "../escape",
    ] {
        assert!(!is_snapshot_id(invalid), "{invalid} must be invalid");
    }
}

#[test]
fn layout_is_exactly_the_planned_shape() {
    let layout = SnapshotLayout::new(Path::new("/state"), "k8labs");
    assert_eq!(layout.cluster_dir, Path::new("/state/k8labs"));
    assert_eq!(layout.snapshots, Path::new("/state/k8labs/snapshots"));
    assert_eq!(layout.staging, Path::new("/state/k8labs/staging"));
    assert_eq!(layout.current, Path::new("/state/k8labs/current"));
    assert_eq!(layout.overlay, Path::new("/state/k8labs/overlay"));
    assert_eq!(
        layout.snapshot_dir("2026-01-02T03-04-05Z"),
        Path::new("/state/k8labs/snapshots/2026-01-02T03-04-05Z")
    );
}

#[test]
fn current_link_is_replaced_atomically() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    let first = "2026-01-02T03-04-05Z";
    let second = "2026-01-02T03-04-06Z";
    for id in [first, second] {
        fs::create_dir_all(layout.staging_dir(id)).expect("staging");
    }
    publish(&layout, first, &layout.staging_dir(first)).expect("first published");
    assert_eq!(manager.current_id().as_deref(), Some(first));
    let link_before = fs::symlink_metadata(&layout.current).expect("link");
    publish(&layout, second, &layout.staging_dir(second)).expect("second published");
    let link_after = fs::symlink_metadata(&layout.current).expect("link");
    assert_eq!(manager.current_id().as_deref(), Some(second));
    assert!(!layout.staging_dir(second).exists(), "staging is moved");
    assert!(
        !fs::symlink_metadata(layout.current_temporary()).is_ok(),
        "no temporary link remains"
    );
    // The symlink is replaced by rename, so its inode changes; a reader that
    // resolved the old target keeps a valid path to the old snapshot.
    use std::os::unix::fs::MetadataExt as _;
    assert_ne!(link_before.ino(), link_after.ino());
    assert!(layout.snapshot_dir(first).is_dir());
}

#[test]
fn publish_failure_leaves_current_untouched() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    let first = "2026-01-02T03-04-05Z";
    fs::create_dir_all(layout.staging_dir(first)).expect("staging");
    publish(&layout, first, &layout.staging_dir(first)).expect("first published");
    let error = publish(
        &layout,
        "2026-01-02T03-04-06Z",
        &layout.staging_dir("missing"),
    )
    .expect_err("missing staging cannot be published");
    assert!(
        error.report().contains("failed to write"),
        "{}",
        error.report()
    );
    assert_eq!(manager.current_id().as_deref(), Some(first));
    assert!(layout.snapshot_dir(first).is_dir());
}

#[test]
fn ids_are_sorted_oldest_first_and_ignore_stray_entries() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    for id in ["2026-01-02T03-04-06Z", "2025-12-31T00-00-00Z"] {
        fs::create_dir_all(layout.snapshot_dir(id)).expect("snapshot");
    }
    fs::write(layout.snapshots.join("notes.txt"), b"x").expect("stray");
    fs::create_dir_all(layout.snapshots.join("not-a-snapshot")).expect("stray dir");
    assert_eq!(
        manager.ids().expect("ids"),
        vec![
            "2025-12-31T00-00-00Z".to_string(),
            "2026-01-02T03-04-06Z".to_string()
        ]
    );
    assert_eq!(
        manager.latest().expect("latest").as_deref(),
        Some("2026-01-02T03-04-06Z")
    );
}

#[test]
fn missing_store_lists_as_empty() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path().join("nothing"), "k8labs");
    assert!(manager.ids().expect("ids").is_empty());
    assert!(manager.list().expect("list").is_empty());
    assert!(manager.latest().expect("latest").is_none());
}

#[test]
fn current_snapshot_cannot_be_deleted() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    let id = "2026-01-02T03-04-05Z";
    fs::create_dir_all(layout.staging_dir(id)).expect("staging");
    publish(&layout, id, &layout.staging_dir(id)).expect("published");
    let error = manager.delete(id).expect_err("current is protected");
    assert!(error.report().contains("current restore point"));
    assert!(layout.snapshot_dir(id).is_dir());
}

#[test]
fn other_snapshots_can_be_deleted() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    for id in ["2026-01-02T03-04-05Z", "2026-01-02T03-04-06Z"] {
        fs::create_dir_all(layout.staging_dir(id)).expect("staging");
        publish(&layout, id, &layout.staging_dir(id)).expect("published");
    }
    manager.delete("2026-01-02T03-04-05Z").expect("delete");
    assert!(!layout.snapshot_dir("2026-01-02T03-04-05Z").exists());
    assert!(layout.snapshot_dir("2026-01-02T03-04-06Z").is_dir());
    let error = manager.delete("2026-01-02T03-04-05Z").expect_err("gone");
    assert!(error.report().contains("does not exist"));
    let error = manager.delete("not-an-id").expect_err("malformed");
    assert!(error.report().contains("not a snapshot id"));
}

#[test]
fn listing_reports_damaged_snapshots_without_failing() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    fs::create_dir_all(layout.snapshot_dir("2026-01-02T03-04-05Z")).expect("snapshot");
    let listed = manager.list().expect("list");
    assert_eq!(listed.len(), 1);
    assert!(
        listed[0]
            .problems
            .iter()
            .any(|problem| problem.contains("journal.json") || problem.contains("metadata.json")),
        "{:?}",
        listed[0].problems
    );
    assert_eq!(listed[0].status, None);
}

#[test]
fn digest_comparison_reports_each_outcome() {
    let directory = tempfile::tempdir().expect("temp dir");
    let path = directory.path().join("file");
    fs::write(&path, b"payload").expect("write");
    let digest = crate::cache::sha256_file(&path).expect("digest");
    assert_eq!(compare_digest(&path, &digest), HashCheck::Match);
    assert_eq!(compare_digest(&path, &"0".repeat(64)), HashCheck::Mismatch);
    assert_eq!(
        compare_digest(&directory.path().join("missing"), &digest),
        HashCheck::Unreadable
    );
}

#[test]
fn written_files_are_flushed_to_disk() {
    let directory = tempfile::tempdir().expect("temp dir");
    let path = directory.path().join("state.json");
    write_synced(&path, b"{\"ok\":true}\n").expect("write");
    assert_eq!(fs::read(&path).expect("read"), b"{\"ok\":true}\n");
    fsync_tree(directory.path()).expect("tree is synced");
    fs::create_dir_all(directory.path().join("nested")).expect("nested");
    fs::write(directory.path().join("nested/file"), b"x").expect("nested file");
    fsync_tree(directory.path()).expect("tree with children is synced");
}

#[test]
fn manager_from_config_expands_the_configured_directory() {
    let config =
        crate::config::Config::from_yaml_str(crate::config::MINIMAL_CONFIG).expect("config parses");
    let manager =
        SnapshotManager::from_config(&config, "k8labs", Path::new("/repo")).expect("manager");
    assert_eq!(manager.cluster(), "k8labs");
    let expected = config.global.snapshot_dir.display().to_string();
    assert!(expected.contains("snapshots"));
    assert!(manager.root().to_string_lossy().contains("k8labs"));
    assert!(manager.layout().cluster_dir.ends_with("k8labs"));
}
