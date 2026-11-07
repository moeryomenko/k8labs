//! Pruning: the N-most-recent rule and every safety clause around it.
//!
//! The tests build the fixture through [`super::super::list::tests`]'s writer,
//! so a snapshot here is a real snapshot directory with a real journal and real
//! digests: "trusted" means the same thing to the test as it does to prune.

use std::fs;

use super::*;
use crate::snapshot::create::vm_file_name;
use crate::snapshot::list;
use crate::snapshot::list::fixtures::publish_snapshot;
use crate::snapshot::overlay::fixtures::{qcow2_v2, qcow2_v3};
use crate::snapshot::overlay::{self, OverlayScan};
use crate::snapshot::SnapshotManager;

/// A store with `count` complete snapshots, oldest first, one second apart.
fn store(root: &std::path::Path, count: u64) -> (SnapshotManager, Vec<String>) {
    let manager = SnapshotManager::new(root, "k8labs");
    manager.ensure_layout().expect("layout");
    let mut ids = Vec::new();
    for index in 0..count {
        let created_at = 1_767_325_445 + index * 60;
        let id = crate::snapshot::format_timestamp(created_at).expect("id");
        publish_snapshot(&manager, &id, created_at, &["md-0"]);
        ids.push(id);
    }
    (manager, ids)
}

/// Plan against the store as it is on disk.
fn plan_now(
    manager: &SnapshotManager,
    keep: usize,
    dry_run: bool,
) -> (PrunePlan, Vec<list::ListEntry>, OverlayScan) {
    let (entries, overlays, _) = list::load(manager, None, 1_767_325_500).expect("store");
    let current = manager.current_id();
    let plan = plan(&entries, &overlays, current.as_deref(), keep, dry_run).expect("plan");
    (plan, entries, overlays)
}

#[test]
fn test_retention_policy_keeps_the_n_most_recent() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 5);
    // The `current` link names the newest, so it is protected anyway; move it
    // to the oldest so the test proves the *count* rule on its own.
    let layout = manager.layout();
    fs::remove_file(&layout.current).expect("remove link");
    std::os::unix::fs::symlink(
        std::path::Path::new("snapshots").join(&ids[0]),
        &layout.current,
    )
    .expect("link");

    let (plan, ..) = plan_now(&manager, 3, false);
    assert_eq!(plan.keep, 3);
    // The window is the three newest; only the fourth, which is neither recent
    // nor `current`, is deleted. `current` is the oldest and survives by its
    // own clause.
    assert_eq!(
        plan.deleted_ids(),
        vec![ids[1].clone()],
        "only the snapshot past the window is deleted"
    );
    let mut recent: Vec<&str> = plan
        .kept_with(KeepReason::Recent)
        .iter()
        .map(|entry| entry.id.as_str())
        .collect();
    recent.sort();
    assert_eq!(
        recent,
        vec![ids[2].as_str(), ids[3].as_str(), ids[4].as_str()]
    );
    let current = plan.kept_with(KeepReason::Current);
    assert_eq!(
        current.first().map(|entry| entry.id.as_str()),
        Some(ids[0].as_str())
    );
}

#[test]
fn test_prune_executes_and_reclaims_the_bytes() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 4);
    let layout = manager.layout();
    fs::remove_file(&layout.current).expect("remove link");
    std::os::unix::fs::symlink(
        std::path::Path::new("snapshots").join(&ids[3]),
        &layout.current,
    )
    .expect("link");

    let mut plan = plan_now(&manager, 1, false).0;
    let expected_bytes = plan.reclaimable_bytes;
    assert!(expected_bytes > 0);
    blockers(&mut plan, None, &OverlayScan::default());
    let applied = apply(&manager, plan).expect("pruned");

    assert_eq!(
        applied.deleted_ids(),
        vec![ids[0].clone(), ids[1].clone(), ids[2].clone()]
    );
    for entry in &applied.deleted {
        assert!(
            !layout.snapshot_dir(&entry.id).is_dir(),
            "{} must be gone",
            entry.id
        );
    }
    assert!(layout.snapshot_dir(&ids[3]).is_dir());
    assert_eq!(manager.current_id().as_deref(), Some(ids[3].as_str()));

    // The bytes are really gone from the store, not just from the plan.
    let remaining: u64 = manager
        .ids()
        .expect("ids")
        .iter()
        .map(|id| footprint(&manager, id).expect("footprint"))
        .sum();
    let before: u64 = applied
        .deleted
        .iter()
        .map(|entry| entry.size_bytes)
        .sum::<u64>()
        + manager
            .ids()
            .expect("ids")
            .iter()
            .map(|id| footprint(&manager, id).expect("footprint"))
            .sum::<u64>();
    assert!(before > remaining);
    assert_eq!(before - remaining, expected_bytes);
}

#[test]
fn test_prune_dry_run_deletes_nothing() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 4);
    let before: Vec<(String, bool)> = ids
        .iter()
        .map(|id| (id.clone(), manager.layout().snapshot_dir(id).is_dir()))
        .collect();
    let (plan, entries, overlays) = plan_now(&manager, 1, true);
    assert!(plan.dry_run);
    let expected: u64 = plan.deleted.iter().map(|entry| entry.size_bytes).sum();
    assert_eq!(plan.reclaimable_bytes, expected);
    // The bytes the plan reports are exactly the sizes of the entries it
    // lists for deletion, taken from the listing rather than from the plan.
    let from_listing: u64 = plan
        .deleted_ids()
        .iter()
        .map(|id| {
            entries
                .iter()
                .find(|entry| &entry.id == id)
                .expect("deleted entry is listed")
                .size_bytes
        })
        .sum();
    assert_eq!(plan.reclaimable_bytes, from_listing);
    let mut expected_ids: Vec<String> = ids.iter().take(3).cloned().collect();
    expected_ids.sort();
    assert_eq!(plan.deleted_ids(), expected_ids, "all but the newest");
    assert!(plan.reclaimable_bytes > 0);

    let applied = apply(&manager, plan).expect("dry run");
    assert_eq!(applied.reclaimable_bytes, expected);
    assert!(applied.dry_run);
    for (id, existed) in before {
        assert_eq!(
            manager.layout().snapshot_dir(&id).is_dir(),
            existed,
            "a dry run must not remove {id}"
        );
    }
    assert_eq!(manager.ids().expect("ids").len(), ids.len());
    let _ = overlays;
}

#[test]
fn test_retention_never_deletes_the_current_snapshot() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 4);
    let layout = manager.layout();
    // Point `current` at the oldest snapshot on purpose.
    fs::remove_file(&layout.current).expect("remove link");
    std::os::unix::fs::symlink(
        std::path::Path::new("snapshots").join(&ids[0]),
        &layout.current,
    )
    .expect("link");

    let mut plan = plan_now(&manager, 1, false).0;
    blockers(&mut plan, None, &OverlayScan::default());
    let applied = apply(&manager, plan).expect("pruned");
    assert!(
        !applied.deleted_ids().contains(&ids[0]),
        "current survives: {:?}",
        applied.deleted_ids()
    );
    assert!(layout.snapshot_dir(&ids[0]).is_dir());
    assert_eq!(manager.current_id().as_deref(), Some(ids[0].as_str()));
    assert!(applied
        .notes
        .iter()
        .any(|note| note.contains("current restore point")));
}

#[test]
fn a_snapshot_current_names_is_never_deleted_even_by_hand() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 2);
    let error = manager.delete(&ids[1]).expect_err("current is protected");
    assert!(
        error.report().contains("current restore point"),
        "{}",
        error.report()
    );
    assert!(manager.layout().snapshot_dir(&ids[1]).is_dir());
    assert_eq!(manager.ids().expect("ids").len(), 2);
}

#[test]
fn test_overlay_safety_pins_the_backing_snapshot() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 4);
    let layout = manager.layout();
    // The oldest snapshot is the one past every window; an overlay uses it as
    // its backing file.
    fs::write(
        layout.overlay.join("md-0.qcow2"),
        qcow2_v3(
            &format!("../snapshots/{}/{}", ids[0], vm_file_name("md-0")),
            "qcow2",
        ),
    )
    .expect("overlay");

    let mut plan = plan_now(&manager, 1, false).0;
    assert!(
        !plan.deleted_ids().contains(&ids[0]),
        "a pinned snapshot is never deleted: {:?}",
        plan.deleted_ids()
    );
    let pinned = plan.kept_with(KeepReason::Pinned);
    assert_eq!(pinned.len(), 1);
    assert_eq!(pinned[0].id, ids[0]);
    assert_eq!(pinned[0].pinned_by.len(), 1);
    assert!(plan.notes.iter().any(|note| note.contains("backing file")));

    blockers(&mut plan, None, &OverlayScan::default());
    apply(&manager, plan).expect("pruned");
    assert!(layout.snapshot_dir(&ids[0]).is_dir(), "the base survives");
}

#[test]
fn an_overlay_delete_of_the_base_is_refused_until_the_overlay_is_gone() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 2);
    let layout = manager.layout();
    fs::remove_file(&layout.current).expect("remove link");
    std::os::unix::fs::symlink(
        std::path::Path::new("snapshots").join(&ids[1]),
        &layout.current,
    )
    .expect("link");
    let overlay = layout.overlay.join("md-0.qcow2");
    fs::write(
        &overlay,
        qcow2_v2(&format!("../snapshots/{}/{}", ids[0], vm_file_name("md-0"))),
    )
    .expect("overlay");

    let error = manager.delete(&ids[0]).expect_err("pinned");
    assert!(
        error.report().contains("backing file"),
        "{}",
        error.report()
    );
    assert!(layout.snapshot_dir(&ids[0]).is_dir());

    // Once the overlay is gone the snapshot is deletable again.
    fs::remove_file(&overlay).expect("remove overlay");
    manager.delete(&ids[0]).expect("deleted");
    assert!(!layout.snapshot_dir(&ids[0]).is_dir());
}

#[test]
fn test_retention_does_not_count_a_damaged_snapshot_as_recent() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 3);
    // Corrupt the newest one: its digest no longer matches.
    fs::write(
        manager
            .layout()
            .snapshot_dir(&ids[2])
            .join(crate::snapshot::ETCD_FILE),
        b"tampered",
    )
    .expect("tamper");

    let (plan, entries, _) = plan_now(&manager, 2, false);
    assert!(!entries[0].trusted(), "the newest entry is the damaged one");
    let mut recent: Vec<&str> = plan
        .kept_with(KeepReason::Recent)
        .iter()
        .map(|entry| entry.id.as_str())
        .collect();
    recent.sort();
    assert_eq!(
        recent,
        vec![ids[0].as_str(), ids[1].as_str()],
        "the two newest complete snapshots are kept, not the damaged one"
    );
    let untrusted = plan.kept_with(KeepReason::Untrusted);
    assert_eq!(untrusted.len(), 1);
    assert_eq!(untrusted[0].id, ids[2]);
    assert!(
        !untrusted[0].problems.is_empty(),
        "the damage is reported, never silent"
    );
    assert!(
        !plan.deleted_ids().contains(&ids[2]),
        "a snapshot that does not verify is kept and reported, not deleted"
    );
    assert!(plan.deleted.is_empty());
}

#[test]
fn an_incomplete_journal_is_reported_and_pinned() {
    let root = tempfile::tempdir().expect("temp dir");
    let manager = SnapshotManager::new(root.path(), "k8labs");
    let layout = manager.ensure_layout().expect("layout");
    let id = "2026-01-02T03-04-05Z";
    fs::create_dir_all(layout.snapshot_dir(id)).expect("snapshot");
    let mut journal = crate::snapshot::journal::SnapshotJournal::begin("k8labs", id, 1_767_325_445);
    journal.complete_step(
        crate::snapshot::journal::JournalStep::Etcd,
        crate::snapshot::journal::JournalStep::KindConfig,
        10,
    );
    journal.write(&layout.snapshot_dir(id)).expect("journal");

    let (plan, ..) = plan_now(&manager, 3, false);
    let untrusted = plan.kept_with(KeepReason::Untrusted);
    assert_eq!(untrusted.len(), 1);
    assert!(untrusted[0]
        .problems
        .iter()
        .any(|problem| problem.contains("never completed")));
    assert!(plan.deleted.is_empty());
}

#[test]
fn a_dangling_current_link_blocks_the_run() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, _ids) = store(root.path(), 3);
    let layout = manager.layout();
    fs::remove_file(&layout.current).expect("remove link");
    std::os::unix::fs::symlink(
        std::path::Path::new("snapshots").join("2026-01-01T00-00-00Z"),
        &layout.current,
    )
    .expect("dangling link");

    let (entries, overlays, current) = list::load(&manager, None, 1_767_325_500).expect("store");
    let mut plan = plan(&entries, &overlays, current.id(), 1, false).expect("plan");
    assert!(current.is_dangling());
    blockers(&mut plan, Some(&current.describe()), &overlays);
    assert!(!plan.is_safe());
    assert!(plan
        .blockers
        .iter()
        .any(|blocker| blocker.contains("dangling")));
    let error = apply(&manager, plan).expect_err("blocked");
    assert!(error.report().contains("refusing to prune"));
    assert_eq!(manager.ids().expect("ids").len(), 3, "nothing was deleted");
}

#[test]
fn an_unreadable_overlay_blocks_the_run() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, _ids) = store(root.path(), 3);
    fs::write(
        manager.layout().overlay.join("truncated.qcow2"),
        [crate::snapshot::overlay::QCOW2_MAGIC.as_slice(), &[0_u8; 4]].concat(),
    )
    .expect("truncated");
    let (entries, overlays, current) = list::load(&manager, None, 1_767_325_500).expect("store");
    let mut plan = plan(&entries, &overlays, current.id(), 1, false).expect("plan");
    blockers(&mut plan, None, &overlays);
    assert!(!plan.is_safe());
    assert!(plan
        .blockers
        .iter()
        .any(|blocker| blocker.contains("cannot be read")));
}

#[test]
fn a_zero_keep_is_refused() {
    let entries = Vec::new();
    let error =
        plan(&entries, &OverlayScan::default(), None, 0, false).expect_err("keep zero is refused");
    assert!(error.report().contains("greater than zero"));
    assert!(error.report().contains("snapshot delete"));
}

#[test]
fn keeping_everything_deletes_nothing() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 3);
    let (plan, ..) = plan_now(&manager, 5, false);
    assert!(plan.deleted.is_empty());
    assert!(plan.notes.is_empty());
    assert_eq!(plan.kept.len(), ids.len());
}

#[test]
fn every_snapshot_is_accounted_for_exactly_once() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 5);
    let (entries, overlays, _) = list::load(&manager, None, 1_767_325_500).expect("store");
    let plan = plan(
        &entries,
        &overlays,
        manager.current_id().as_deref(),
        2,
        true,
    )
    .expect("plan");
    let mut accounted: Vec<String> = plan.deleted_ids();
    accounted.extend(plan.kept.iter().map(|entry| entry.id.clone()));
    accounted.sort();
    assert_eq!(accounted, ids, "no snapshot is silently unmentioned");
}

#[test]
fn footprint_includes_files_outside_the_metadata() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 1);
    let kubeconfig = manager.layout().snapshot_dir(&ids[0]).join("kubeconfig");
    fs::write(&kubeconfig, b"apiVersion: v1\n").expect("kubeconfig");
    let directory = manager.layout().snapshot_dir(&ids[0]);
    let total = footprint(&manager, &ids[0]).expect("footprint");
    let without = crate::snapshot::list::footprint(&directory).expect("footprint") - 15;
    fs::remove_file(&kubeconfig).expect("remove kubeconfig");
    assert_eq!(
        footprint(&manager, &ids[0]).expect("footprint"),
        without,
        "the kubeconfig the restore wrote is part of the footprint"
    );
    assert_eq!(total - without, 15);
}

#[test]
fn scanning_an_overlay_listing_is_consistent() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 2);
    let scan = overlay::scan(&manager.layout(), None).expect("scan");
    let (entries, ..) = list::load(&manager, None, 1_767_325_500).expect("store");
    assert_eq!(entries.len(), ids.len());
    assert!(scan.references.is_empty());
}
