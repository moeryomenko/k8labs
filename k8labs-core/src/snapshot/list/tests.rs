//! Listing: creation times, sizes, ages, trust, and the `current` link.
//!
//! The fixtures write a real snapshot tree — `journal.json`, `metadata.json`,
//! and the files the metadata records — because the entry is exactly what those
//! documents say, and a fabricated entry would not prove that.

use std::fs;
use std::path::Path;

use super::fixtures::publish_snapshot;
use super::*;
use crate::snapshot::journal::{JournalStep, SnapshotJournal};
use crate::snapshot::{SnapshotManager, ETCD_FILE};

#[test]
fn timestamps_round_trip_through_ids() {
    for seconds in [0_u64, 1_767_325_445, 1_709_164_800, 1_800_000_000] {
        let id = format_timestamp(seconds).expect("timestamp");
        assert_eq!(timestamp_from_id(&id), Some(seconds), "{id}");
    }
    assert_eq!(timestamp_from_id("not-an-id"), None);
}

#[test]
fn ages_render_with_two_significant_units() {
    assert_eq!(render_age(0), "0s");
    assert_eq!(render_age(59), "59s");
    assert_eq!(render_age(90), "1m 30s");
    assert_eq!(render_age(3_600), "1h 0m");
    assert_eq!(render_age(4 * 86_400 + 5 * 3_600), "4d 5h");
}

#[test]
fn sizes_render_with_binary_units() {
    assert_eq!(render_size(999), "999 B");
    assert_eq!(render_size(1_536), "1.5 KiB");
    assert_eq!(render_size(3 * 1024 * 1024), "3.0 MiB");
}

#[test]
fn entries_are_newest_first_with_age_and_size() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let older = 1_767_325_445;
    let newer = 1_767_325_500;
    publish_snapshot(
        &manager,
        &format_timestamp(older).expect("id"),
        older,
        &["md-0"],
    );
    publish_snapshot(
        &manager,
        &format_timestamp(newer).expect("id"),
        newer,
        &["md-0", "md-1"],
    );
    let (entries, overlays, current) = load(&manager, None, newer + 120).expect("store read");
    assert_eq!(entries.len(), 2);
    assert_eq!(entries[0].created_at, newer, "newest first");
    assert_eq!(entries[0].age_seconds, 120);
    assert_eq!(entries[0].age(), "2m 0s");
    assert!(entries[0].size_bytes > entries[1].size_bytes);
    assert!(entries.iter().all(ListEntry::trusted));
    assert!(overlays.references.is_empty());
    assert_eq!(current.id(), Some(entries[0].id.as_str()));
}

#[test]
fn an_incomplete_journal_makes_the_snapshot_untrusted() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    let id = "2026-01-02T03-04-05Z";
    let directory = layout.snapshot_dir(id);
    fs::create_dir_all(&directory).expect("snapshot");
    let mut journal = SnapshotJournal::begin("k8labs", id, 1_767_325_445);
    journal.complete_step(JournalStep::Etcd, JournalStep::KindConfig, 10);
    journal.write(&directory).expect("journal");
    let (entries, _, _) = load(&manager, None, 1_767_325_445).expect("store read");
    assert_eq!(entries.len(), 1);
    assert!(!entries[0].journal_complete);
    assert!(!entries[0].trusted(), "a running journal is not complete");
    assert!(
        entries[0]
            .problems
            .iter()
            .any(|problem| problem.contains("never completed")),
        "{:?}",
        entries[0].problems
    );
    assert_eq!(entries[0].journal_phase.as_deref(), Some("running"));
}

#[test]
fn a_tampered_digest_makes_the_snapshot_untrusted() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let id = format_timestamp(1_767_325_445).expect("id");
    publish_snapshot(&manager, &id, 1_767_325_445, &[]);
    fs::write(
        manager.layout().snapshot_dir(&id).join(ETCD_FILE),
        b"tampered bytes",
    )
    .expect("tamper");
    let (entries, _, _) = load(&manager, None, 1_767_325_445).expect("store read");
    assert!(!entries[0].trusted());
    assert!(
        entries[0]
            .problems
            .iter()
            .any(|problem| problem.contains("SHA-256")),
        "{:?}",
        entries[0].problems
    );
    assert_eq!(entries[0].status_label(), "complete (untrusted)");
}

#[test]
fn a_missing_link_is_missing_not_dangling() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    manager.ensure_layout().expect("layout");
    assert_eq!(
        resolve_current(&manager).expect("link"),
        CurrentLink::Missing
    );
}

#[test]
fn a_link_to_a_missing_snapshot_is_dangling() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    std::os::unix::fs::symlink(
        Path::new("snapshots").join("2026-01-02T03-04-05Z"),
        &layout.current,
    )
    .expect("link");
    let current = resolve_current(&manager).expect("link");
    assert!(current.is_dangling(), "{current:?}");
    assert!(current.describe().contains("dangling"));
    assert!(current.describe().contains("not published"), "{current:?}");
}

#[test]
fn a_link_that_is_a_directory_is_not_a_link() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    fs::create_dir_all(&layout.current).expect("directory named current");
    let current = resolve_current(&manager).expect("link");
    assert!(matches!(current, CurrentLink::NotALink { .. }));
    assert!(current.is_dangling());
}

#[test]
fn a_link_naming_a_non_snapshot_is_dangling() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    fs::create_dir_all(layout.snapshots.join("scratch")).expect("directory");
    std::os::unix::fs::symlink(Path::new("snapshots").join("scratch"), &layout.current)
        .expect("link");
    let current = resolve_current(&manager).expect("link");
    assert!(matches!(current, CurrentLink::Dangling { .. }));
    assert!(current.describe().contains("not a snapshot id"));
}

#[test]
fn a_resolved_link_reports_its_target() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let id = format_timestamp(1_767_325_445).expect("id");
    publish_snapshot(&manager, &id, 1_767_325_445, &[]);
    let current = resolve_current(&manager).expect("link");
    assert_eq!(current.id(), Some(id.as_str()));
    assert!(!current.is_dangling());
    assert!(current.describe().contains("snapshots/"));
}
