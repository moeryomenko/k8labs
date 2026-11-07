//! Retention: the configuration knobs, the `--keep` override, and the real
//! store this host wrote.
//!
//! The live-store test copies `~/.local/state/k8labs` into a temporary
//! directory and runs against the copy, so the layout, the journals, and the
//! digests are exactly the ones a real `cluster down` produced; nothing in the
//! live state is touched.

use std::fs;
use std::path::{Path, PathBuf};

use super::*;
use crate::config::{Config, RetentionConfig};
use crate::snapshot::list;
use crate::snapshot::list::fixtures::publish_snapshot;
use crate::snapshot::overlay::fixtures::qcow2_v3;
use crate::snapshot::prune::KeepReason;
use crate::snapshot::SnapshotManager;

/// The live store this host wrote, when it exists.
fn live_store() -> Option<PathBuf> {
    let home = std::env::var_os("HOME")?;
    let root = Path::new(&home).join(".local/state/k8labs/snapshots");
    root.join("k8labs").is_dir().then_some(root)
}

/// Copy a directory tree into `destination`.
fn copy_tree(source: &Path, destination: &Path) {
    fs::create_dir_all(destination).expect("destination");
    for entry in fs::read_dir(source).expect("source") {
        let entry = entry.expect("entry");
        let target = destination.join(entry.file_name());
        let file_type = entry.file_type().expect("file type");
        if file_type.is_symlink() {
            let link = fs::read_link(entry.path()).expect("link target");
            std::os::unix::fs::symlink(link, &target).expect("symlink");
        } else if file_type.is_dir() {
            copy_tree(&entry.path(), &target);
        } else {
            fs::copy(entry.path(), &target).expect("file");
        }
    }
}

/// A configuration with the given `snapshots` block.
fn config_with(block: &str) -> Config {
    let source = format!(
        "schema_version: 1\n\
         default_cluster: k8labs\n\
         clusters:\n\
         \x20 k8labs:\n\
         \x20   kubernetes_version: v1.37.0\n\
         \x20   control_plane:\n\
         \x20     cpu: 2\n\
         \x20     ram: 2048\n\
         \x20     disk: 20480\n\
         {block}"
    );
    Config::from_yaml_str(&source).expect("config parses")
}

#[test]
fn the_default_policy_matches_a_build_without_the_block() {
    let policy = crate::config::SnapshotsConfig::default().policy();
    assert_eq!(policy.keep, 3);
    assert!(policy.auto_prune);
    assert_eq!(policy.on_down, OnDown::Snapshot);
}

#[test]
fn the_configured_policy_reads_every_knob() {
    let config = config_with(
        "snapshots:\n\
         \x20 retention:\n\
         \x20   keep: 5\n\
         \x20 auto_prune: false\n\
         \x20 on_down: skip\n",
    );
    let policy = config.snapshots.policy();
    assert_eq!(policy.keep, 5);
    assert!(!policy.auto_prune);
    assert_eq!(policy.on_down, OnDown::Skip);
    assert!(!policy.on_down.snapshots());
    assert_eq!(policy.on_down.display(), "skip");
}

#[test]
fn a_zero_configured_keep_is_rejected() {
    let source = "schema_version: 1\n\
         default_cluster: k8labs\n\
         snapshots:\n\
         \x20 retention:\n\
         \x20   keep: 0\n\
         clusters:\n\
         \x20 k8labs:\n\
         \x20   kubernetes_version: v1.37.0\n\
         \x20   control_plane:\n\
         \x20     cpu: 2\n\
         \x20     ram: 2048\n\
         \x20     disk: 20480\n";
    let error = Config::from_yaml_str(source).expect_err("keep 0 is refused");
    assert!(
        error
            .problems()
            .iter()
            .any(|problem| problem.contains("snapshots.retention.keep")),
        "{:?}",
        error.problems()
    );
}

#[test]
fn on_down_skip_is_the_same_switch_as_no_snapshot() {
    let policy = RetentionPolicy::configured(3, true, OnDown::Skip);
    assert!(!policy.on_down.snapshots());
    assert_eq!(
        AutoPrune::requested(policy, None),
        None,
        "nothing is pruned without a snapshot"
    );
}

#[test]
fn auto_prune_runs_only_after_a_snapshot() {
    let policy = RetentionPolicy::configured(3, true, OnDown::Snapshot);
    assert_eq!(
        AutoPrune::requested(policy, Some("2026-01-02T03-04-05Z")),
        Some(AutoPrune::Configured)
    );
    assert_eq!(AutoPrune::requested(policy, None), None);
    let disabled = RetentionPolicy::configured(3, false, OnDown::Snapshot);
    assert_eq!(
        AutoPrune::requested(disabled, Some("2026-01-02T03-04-05Z")),
        None
    );
    assert_eq!(AutoPrune::Override(7).keep(policy), 7);
}

#[test]
fn the_keep_override_wins_over_the_configuration() {
    let policy = RetentionPolicy::from(&RetentionConfig {
        keep: 3,
        staging_retention_days: 7,
    });
    assert_eq!(policy.keep, 3);
    assert_eq!(
        policy.with_keep_override(Some(1)).expect("override").keep,
        1
    );
    assert_eq!(
        policy.with_keep_override(None).expect("no override").keep,
        3
    );
    let error = policy.with_keep_override(Some(0)).expect_err("zero");
    assert!(error.report().contains("greater than zero"));
}

/// A store with `count` snapshots, one second apart, oldest first.
fn store(root: &Path, count: u64) -> (SnapshotManager, Vec<String>) {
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

#[test]
fn a_dry_run_reports_the_plan_and_changes_nothing() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 4);
    let policy = RetentionPolicy::configured(1, true, OnDown::Snapshot);

    let report = prune(&manager, &policy, None, true, None).expect("dry run");
    assert!(report.plan.dry_run);
    assert_eq!(report.plan.deleted.len(), 3);
    assert!(report.plan.reclaimable_bytes > 0);
    assert_eq!(report.overlays_scanned, 0);
    assert!(report.current.contains("current"));
    assert!(manager
        .ids()
        .expect("ids")
        .iter()
        .all(|id| manager.layout().snapshot_dir(id).is_dir()));
    assert_eq!(manager.ids().expect("ids").len(), ids.len());
}

#[test]
fn the_prune_command_honours_the_keep_override() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 5);
    let policy = RetentionPolicy::configured(4, true, OnDown::Snapshot);
    // The configuration keeps four; `--keep 2` deletes three anyway.
    let report = prune(&manager, &policy, Some(2), false, None).expect("pruned");
    assert_eq!(report.plan.keep, 2);
    assert_eq!(report.plan.deleted.len(), 3);
    assert_eq!(
        report.plan.deleted_ids(),
        vec![ids[0].clone(), ids[1].clone(), ids[2].clone()]
    );
    assert_eq!(manager.ids().expect("ids").len(), 2);
}

#[test]
fn auto_prune_after_down_keeps_the_configured_count() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 4);
    let policy = RetentionPolicy::configured(2, true, OnDown::Snapshot);
    let auto = AutoPrune::requested(policy, Some(&ids[3])).expect("auto prune");
    let report = run(&manager, &policy, auto, None, Some(&ids[3])).expect("pruned");
    assert_eq!(report.snapshot.as_deref(), Some(ids[3].as_str()));
    assert_eq!(
        report.plan.deleted_ids(),
        vec![ids[0].clone(), ids[1].clone()]
    );
    assert_eq!(manager.ids().expect("ids").len(), 2);
}

#[test]
fn an_overlay_in_the_host_state_pins_its_base() {
    let root = tempfile::tempdir().expect("temp dir");
    let (manager, ids) = store(root.path(), 3);
    let host_state = root.path().join("agent-state");
    let vms = host_state.join("vms");
    fs::create_dir_all(&vms).expect("vms");
    fs::write(
        vms.join("md-0-root.qcow2"),
        qcow2_v3(&format!("../snapshots/{}/vm-md-0.qcow2", ids[0]), "qcow2"),
    )
    .expect("overlay");

    let policy = RetentionPolicy::configured(1, true, OnDown::Snapshot);
    let report = prune(&manager, &policy, None, false, Some(&host_state)).expect("pruned");
    assert_eq!(report.overlays_scanned, 1);
    assert!(
        !report.plan.deleted_ids().contains(&ids[0]),
        "the backing snapshot is pinned: {:?}",
        report.plan.deleted_ids()
    );
    let pinned = report.plan.kept_with(KeepReason::Pinned);
    assert_eq!(pinned.len(), 1);
    assert_eq!(pinned[0].id, ids[0]);
    assert!(manager.layout().snapshot_dir(&ids[0]).is_dir());
}

#[test]
fn a_real_store_is_listed_and_pruned_on_a_copy() {
    let Some(live) = live_store() else {
        // The host has no snapshot store; nothing to prove here.
        return;
    };
    let temp = tempfile::tempdir().expect("temp dir");
    let root = temp.path().join("snapshots");
    copy_tree(&live, &root);
    let manager = SnapshotManager::new(&root, "k8labs");

    // Every snapshot the real store holds is listed with its real size and a
    // real age, and the `current` link still resolves.
    let (entries, overlays, current) =
        list::load(&manager, None, list::unix_now()).expect("store read");
    if entries.is_empty() {
        // The store exists but holds no snapshot: `cluster shutdown` empties
        // it, and an empty store has nothing to list or prune. The
        // interesting case is a populated one.
        return;
    }
    assert!(current.id().is_some(), "the current link resolves");
    for entry in &entries {
        assert!(entry.size_bytes > 0, "{} has a size: {:?}", entry.id, entry);
        assert!(
            entry.created_at > 1_700_000_000,
            "{} has a creation time",
            entry.id
        );
    }
    let loaded = manager.list().expect("list");
    assert_eq!(loaded.len(), entries.len());
    assert!(overlays.references.is_empty(), "the lab has no overlays");

    // Pruning keeps three and never touches `current`. Only a trusted
    // snapshot may be deleted, so the deletion assertions follow the number of
    // trusted entries rather than the number of directories: the lab copy can
    // hold legacy snapshots this build keeps but does not trust.
    let policy = RetentionPolicy::configured(3, true, OnDown::Snapshot);
    let trusted = entries.iter().filter(|entry| entry.trusted()).count();
    let report = prune(&manager, &policy, None, false, None).expect("pruned");
    assert_eq!(report.plan.keep, 3);
    assert!(
        manager.ids().expect("ids").len() <= entries.len(),
        "a prune never adds snapshots"
    );
    if trusted > 3 {
        assert!(
            !report.plan.deleted.is_empty(),
            "a store with more trusted snapshots than the retention must be pruned"
        );
    } else {
        assert!(
            report.plan.deleted.is_empty(),
            "a store within the retention must not be pruned"
        );
    }
    assert_eq!(current.id(), manager.current_id().as_deref());
    assert!(!report
        .plan
        .deleted_ids()
        .contains(&current.id().unwrap().to_string()));

    // The live store is untouched: the copy is a different directory, and the
    // snapshots the prune removed from the copy are still in the live store.
    let live_manager = SnapshotManager::new(&live, "k8labs");
    let live_before = fs::read_dir(live_manager.layout().snapshots)
        .expect("live snapshots")
        .count();
    for id in report.plan.deleted_ids() {
        assert!(
            !manager.layout().snapshot_dir(&id).is_dir(),
            "{id} was removed from the copy"
        );
        assert!(
            live_manager.layout().snapshot_dir(&id).is_dir(),
            "{id} must still exist in the live store"
        );
    }
    assert_eq!(
        fs::read_dir(live_manager.layout().snapshots)
            .expect("live snapshots")
            .count(),
        live_before,
        "the live store is read-only for this test"
    );
}
