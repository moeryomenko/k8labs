//! Crash-recovery tests: incomplete staging is removed, complete staging kept,
//! and published snapshots are never touched.

use std::fs;

use crate::snapshot::journal::{JournalPhase, JournalStep, SnapshotJournal};
use crate::snapshot::SnapshotManager;

const ID: &str = "2026-01-02T03-04-05Z";
const NOW: u64 = 1_767_325_445;

fn manager() -> (tempfile::TempDir, SnapshotManager) {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    manager.ensure_layout().expect("layout");
    (root, manager)
}

/// Write a journal into `directory` in `phase`.
fn write_journal(directory: &std::path::Path, phase: JournalPhase, last: JournalStep) {
    fs::create_dir_all(directory).expect("directory");
    let mut journal = SnapshotJournal::begin("k8labs", ID, NOW);
    journal.complete_step(last, JournalStep::Etcd, NOW + 1);
    if phase == JournalPhase::Complete {
        journal.complete_step(JournalStep::Completed, JournalStep::Completed, NOW + 2);
    }
    if phase == JournalPhase::Failed {
        journal.fail("interrupted", NOW + 3);
    }
    journal.write(directory).expect("journal");
    fs::write(directory.join("etcd.db"), b"partial").expect("partial etcd");
}

#[test]
fn running_staging_is_removed() {
    let (_root, manager) = manager();
    let staging = manager.layout().staging_dir(ID);
    write_journal(&staging, JournalPhase::Running, JournalStep::Etcd);
    let report = manager.recover().expect("recovery runs");
    assert_eq!(report.removed.len(), 1);
    assert_eq!(report.removed[0].id, ID);
    assert_eq!(report.removed[0].phase.as_deref(), Some("running"));
    assert!(!report.removed[0].reason.contains("KindConfig"));
    assert!(!staging.exists());
    assert!(report.changed());
}

#[test]
fn failed_staging_is_removed_with_its_reason() {
    let (_root, manager) = manager();
    let staging = manager.layout().staging_dir(ID);
    write_journal(&staging, JournalPhase::Failed, JournalStep::Etcd);
    let report = manager.recover().expect("recovery runs");
    assert_eq!(report.removed.len(), 1);
    assert_eq!(report.removed[0].phase.as_deref(), Some("failed"));
    assert!(report.removed[0].reason.contains("interrupted"));
    assert!(!staging.exists());
}

#[test]
fn staging_without_a_journal_is_removed() {
    let (_root, manager) = manager();
    let staging = manager.layout().staging_dir(ID);
    fs::create_dir_all(&staging).expect("staging");
    fs::write(staging.join("etcd.db"), b"orphan").expect("file");
    let report = manager.recover().expect("recovery runs");
    assert_eq!(report.removed.len(), 1);
    assert!(report.removed[0].phase.is_none());
    assert!(!staging.exists());
}

#[test]
fn corrupt_journal_is_removed() {
    let (_root, manager) = manager();
    let staging = manager.layout().staging_dir(ID);
    fs::create_dir_all(&staging).expect("staging");
    fs::write(staging.join("journal.json"), b"{not json").expect("corrupt");
    let report = manager.recover().expect("recovery runs");
    assert_eq!(report.removed.len(), 1);
    assert!(report.removed[0].reason.contains("invalid journal"));
    assert!(!staging.exists());
}

#[test]
fn complete_staging_is_kept_for_publication() {
    let (_root, manager) = manager();
    let staging = manager.layout().staging_dir(ID);
    write_journal(&staging, JournalPhase::Complete, JournalStep::Completed);
    let report = manager.recover().expect("recovery runs");
    assert!(report.removed.is_empty());
    assert_eq!(report.kept.len(), 1);
    assert!(staging.is_dir(), "a complete tree must survive");
}

#[test]
fn published_snapshots_are_never_touched() {
    let (_root, manager) = manager();
    let published = manager.layout().snapshot_dir(ID);
    write_journal(&published, JournalPhase::Complete, JournalStep::Completed);
    let marker = published.join("metadata.json");
    fs::write(&marker, b"{}").expect("metadata");
    let report = manager.recover().expect("recovery runs");
    assert!(report.removed.is_empty());
    assert!(published.is_dir());
    assert!(marker.is_file());
}

#[test]
fn dangling_current_link_is_repaired() {
    let (_root, manager) = manager();
    let layout = manager.layout();
    std::os::unix::fs::symlink(
        std::path::Path::new("snapshots").join("2020-01-01T00-00-00Z"),
        &layout.current,
    )
    .expect("dangling link");
    let report = manager.recover().expect("recovery runs");
    assert!(report.repaired_current);
    assert!(fs::symlink_metadata(&layout.current).is_err());
}

#[test]
fn valid_current_link_survives() {
    let (_root, manager) = manager();
    let layout = manager.layout();
    let published = layout.snapshot_dir(ID);
    write_journal(&published, JournalPhase::Complete, JournalStep::Completed);
    std::os::unix::fs::symlink(std::path::Path::new("snapshots").join(ID), &layout.current)
        .expect("link");
    let report = manager.recover().expect("recovery runs");
    assert!(!report.repaired_current);
    assert_eq!(manager.current_id().as_deref(), Some(ID));
}

#[test]
fn leftover_temporary_link_is_removed() {
    let (_root, manager) = manager();
    let temporary = manager.layout().current_temporary();
    std::os::unix::fs::symlink("snapshots/x", &temporary).expect("temporary");
    let report = manager.recover().expect("recovery runs");
    assert!(report.removed_temporary);
    assert!(fs::symlink_metadata(&temporary).is_err());
}

#[test]
fn recovery_is_idempotent() {
    let (_root, manager) = manager();
    let staging = manager.layout().staging_dir(ID);
    write_journal(&staging, JournalPhase::Running, JournalStep::Etcd);
    let first = manager.recover().expect("first recovery");
    assert!(first.changed());
    let second = manager.recover().expect("second recovery");
    assert!(!second.changed(), "{second:?}");
}

#[test]
fn non_snapshot_entries_are_left_alone() {
    let (_root, manager) = manager();
    let stray = manager.layout().staging.join("notes.txt");
    fs::write(&stray, b"operator notes").expect("stray");
    let report = manager.recover().expect("recovery runs");
    assert!(report.removed.is_empty());
    assert!(stray.is_file());
}
