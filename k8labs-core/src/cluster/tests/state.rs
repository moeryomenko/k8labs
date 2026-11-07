//! State detection and the fresh-versus-restore decision.
//!
//! Every branch is exercised without a host: [`Facts`] and a [`FakeProbe`] stand
//! in for the observations, and [`decide`] is a pure function over them.

use super::*;

use crate::cluster::state::{
    decide, detect, expected_nodes, DownAction, DownFacts, Facts, LifecycleAction, RestoreRequest,
    SnapshotAvailability,
};
use crate::cluster::{ClusterPaths, ClusterTools, DownOptions, UpOptions};
use crate::config::Config;

/// A probe that answers from a fixed [`Facts`] value and records the calls.
struct FakeProbe {
    facts: Facts,
    calls: std::cell::RefCell<Vec<&'static str>>,
    failing: Option<&'static str>,
}

impl FakeProbe {
    fn new(facts: Facts) -> Self {
        Self {
            facts,
            calls: std::cell::RefCell::new(Vec::new()),
            failing: None,
        }
    }

    fn failing(mut self, call: &'static str) -> Self {
        self.failing = Some(call);
        self
    }

    fn record(&self, call: &'static str) -> Result<(), Error> {
        self.calls.borrow_mut().push(call);
        if self.failing == Some(call) {
            return Err(Error::Exec(crate::exec::ExecError::Spawn {
                program: "kubectl".to_string(),
                reason: "not installed".to_string(),
            }));
        }
        Ok(())
    }
}

impl ClusterProbe for FakeProbe {
    fn kind_present(&self) -> Result<bool, Error> {
        self.record("kind")?;
        Ok(self.facts.kind_present)
    }

    fn api_reachable(&self) -> Result<bool, Error> {
        self.record("api")?;
        Ok(self.facts.api_reachable)
    }

    fn capi_ready(&self) -> Result<bool, Error> {
        self.record("capi")?;
        Ok(self.facts.capi_ready)
    }

    fn workload_applied(&self) -> Result<bool, Error> {
        self.record("workload")?;
        Ok(self.facts.workload_applied)
    }

    fn ready_nodes(&self) -> Result<(usize, usize), Error> {
        self.record("nodes")?;
        Ok((self.facts.nodes_ready, self.facts.nodes_expected))
    }
}

fn complete() -> Facts {
    Facts {
        kind_present: true,
        api_reachable: true,
        capi_ready: true,
        workload_applied: true,
        nodes_ready: 2,
        nodes_expected: 2,
    }
}

fn restorable(id: &str) -> SnapshotAvailability {
    SnapshotAvailability::Restorable {
        id: id.to_string(),
        reason: "verified".to_string(),
    }
}

fn unusable(id: &str) -> SnapshotAvailability {
    SnapshotAvailability::Unusable {
        id: id.to_string(),
        reason: "no PKI".to_string(),
    }
}

fn fresh_options() -> UpOptions {
    UpOptions::default()
}

fn manager_cluster() -> Config {
    Config::from_yaml_str(
        "\
schema_version: 1
default_cluster: k8labs
clusters:
  k8labs:
    kubernetes_version: v1.37.0
    control_plane:
      cpu: 2
      ram: 2048
      disk: 20480
    workers:
      - name: md-0
        class: default-worker
        replicas: 2
        machine:
          cpu: 2
          ram: 4096
          disk: 40960
",
    )
    .expect("configuration")
}

fn manager() -> ClusterManager {
    let config = manager_cluster();
    let paths = ClusterPaths {
        config_dir: std::path::PathBuf::from("."),
        kind_config: std::path::PathBuf::from("kind.yaml"),
        lock_file: std::path::PathBuf::from("versions.lock.yaml"),
        cache_root: std::path::PathBuf::from("cache"),
        manifest: std::path::PathBuf::from("capi/cluster.yaml"),
        addons_dir: std::path::PathBuf::from("capi/addons"),
        addon_output: std::path::PathBuf::from("build/capi-addons"),
        require_manifest_cluster_name: false,
        workload_kubeconfig: None,
        agent_root: std::path::PathBuf::from("/tmp/agent"),
        snapshot_root: std::path::PathBuf::from("/tmp/snapshots"),
        lock_dir: std::path::PathBuf::from("/tmp/locks"),
        network: crate::config::NetworkConfig::default(),
        base_image: std::path::PathBuf::from("build/base.qcow2"),
        firmware: std::path::PathBuf::from("build/CLOUDHV.fd"),
    };
    ClusterManager::new(config, "k8labs", paths).expect("manager")
}

#[test]
fn test_state_detection_classifies_absent() {
    let probe = FakeProbe::new(Facts::default());
    let facts = detect(&probe).unwrap_or_else(|error| panic!("{}", error.report()));
    assert_eq!(ClusterState::classify(&facts), ClusterState::Absent);
    assert_eq!(
        *probe.calls.borrow(),
        vec!["kind"],
        "an absent Kind cluster is not probed further"
    );
}

#[test]
fn test_state_detection_classifies_kind_up_when_the_api_does_not_answer() {
    let probe = FakeProbe::new(Facts {
        kind_present: true,
        ..Facts::default()
    });
    let facts = detect(&probe).unwrap_or_else(|error| panic!("{}", error.report()));
    assert_eq!(ClusterState::classify(&facts), ClusterState::KindUp);
    assert_eq!(*probe.calls.borrow(), vec!["kind", "api"]);
}

#[test]
fn test_state_detection_classifies_kind_up_when_capi_is_not_bootstrapped() {
    let probe = FakeProbe::new(Facts {
        kind_present: true,
        api_reachable: true,
        capi_ready: false,
        ..Facts::default()
    });
    let facts = detect(&probe).unwrap_or_else(|error| panic!("{}", error.report()));
    assert_eq!(ClusterState::classify(&facts), ClusterState::KindUp);
    assert_eq!(*probe.calls.borrow(), vec!["kind", "api", "capi"]);
}

#[test]
fn test_state_detection_classifies_kind_up_when_the_workload_is_not_applied() {
    let probe = FakeProbe::new(Facts {
        kind_present: true,
        api_reachable: true,
        capi_ready: true,
        workload_applied: false,
        ..Facts::default()
    });
    let facts = detect(&probe).unwrap_or_else(|error| panic!("{}", error.report()));
    assert_eq!(ClusterState::classify(&facts), ClusterState::KindUp);
    assert_eq!(
        *probe.calls.borrow(),
        vec!["kind", "api", "capi", "workload"]
    );
}

#[test]
fn test_state_detection_classifies_workload_up_while_nodes_boot() {
    let probe = FakeProbe::new(Facts {
        nodes_ready: 1,
        nodes_expected: 3,
        ..complete()
    });
    let facts = detect(&probe).unwrap_or_else(|error| panic!("{}", error.report()));
    assert_eq!(ClusterState::classify(&facts), ClusterState::WorkloadUp);
    assert!(!ClusterState::classify(&facts).nodes_ready());
}

#[test]
fn test_state_detection_classifies_complete() {
    let probe = FakeProbe::new(complete());
    let facts = detect(&probe).unwrap_or_else(|error| panic!("{}", error.report()));
    assert_eq!(ClusterState::classify(&facts), ClusterState::Complete);
    assert!(ClusterState::classify(&facts).nodes_ready());
    assert_eq!(
        *probe.calls.borrow(),
        vec!["kind", "api", "capi", "workload", "nodes"]
    );
}

#[test]
fn test_state_detection_zero_expected_nodes_is_not_complete() {
    // A manifest that names no node cannot be "complete": there is nothing that
    // reported Ready.
    let facts = Facts {
        kind_present: true,
        api_reachable: true,
        capi_ready: true,
        workload_applied: true,
        nodes_ready: 0,
        nodes_expected: 0,
    };
    assert_eq!(ClusterState::classify(&facts), ClusterState::WorkloadUp);
}

#[test]
fn test_state_detection_returns_a_probe_failure() {
    let probe = FakeProbe::new(complete()).failing("capi");
    let error = detect(&probe).expect_err("a missing kubectl must fail detection");
    assert!(matches!(error, Error::Exec(_)));
}

#[test]
fn test_expected_nodes_counts_the_control_plane_and_workers() {
    assert_eq!(expected_nodes(&manager()).expect("count"), 3);
}

#[test]
fn test_state_detection_absent_restores_only_when_the_operator_asks() {
    let snapshot = restorable("2026-11-02T21-12-29Z");
    let options = fresh_options();
    assert_eq!(
        decide(
            ClusterState::Absent,
            &snapshot,
            &fresh_options(),
            &RestoreRequest::Fresh
        ),
        LifecycleAction::Fresh
    );
    assert_eq!(
        decide(
            ClusterState::Absent,
            &snapshot,
            &fresh_options(),
            &RestoreRequest::Prompt {
                assume: Some(false)
            }
        ),
        LifecycleAction::Fresh
    );
    assert_eq!(
        decide(
            ClusterState::Absent,
            &snapshot,
            &fresh_options(),
            &RestoreRequest::Prompt { assume: Some(true) }
        ),
        LifecycleAction::Restore {
            snapshot: "2026-11-02T21-12-29Z".to_string()
        }
    );
    let _ = options;
}

#[test]
fn test_state_detection_absent_never_restores_an_unusable_snapshot() {
    for snapshot in [SnapshotAvailability::None, unusable("2026-11-02T21-12-29Z")] {
        for request in [
            RestoreRequest::Fresh,
            RestoreRequest::Prompt { assume: None },
            RestoreRequest::Prompt { assume: Some(true) },
            RestoreRequest::Named("2026-11-02T21-12-29Z".to_string()),
        ] {
            assert_eq!(
                decide(ClusterState::Absent, &snapshot, &fresh_options(), &request),
                LifecycleAction::Fresh,
                "{snapshot:?} with {request:?} must not restore"
            );
        }
    }
}

#[test]
fn test_state_detection_a_named_snapshot_is_honoured_when_it_is_the_classified_one() {
    let snapshot = restorable("2026-11-02T21-12-29Z");
    assert_eq!(
        decide(
            ClusterState::Absent,
            &snapshot,
            &fresh_options(),
            &RestoreRequest::Named("2026-11-02T21-12-29Z".to_string())
        ),
        LifecycleAction::Restore {
            snapshot: "2026-11-02T21-12-29Z".to_string()
        }
    );
    // A name that is not the classified snapshot falls back to a fresh cluster:
    // restoring `current` instead would be the wrong cluster.
    assert_eq!(
        decide(
            ClusterState::Absent,
            &snapshot,
            &fresh_options(),
            &RestoreRequest::Named("2026-11-01T00-00-00Z".to_string())
        ),
        LifecycleAction::Fresh
    );
}

#[test]
fn test_state_detection_complete_is_left_alone() {
    let snapshot = restorable("2026-11-02T21-12-29Z");
    assert_eq!(
        decide(
            ClusterState::Complete,
            &snapshot,
            &fresh_options(),
            &RestoreRequest::Fresh
        ),
        LifecycleAction::None
    );
    // `--force` on a complete cluster recreates it instead of doing nothing.
    assert_eq!(
        decide(
            ClusterState::Complete,
            &snapshot,
            &UpOptions {
                force: true,
                ..UpOptions::default()
            },
            &RestoreRequest::Fresh
        ),
        LifecycleAction::Recreate
    );
    // A restore request needs the Kind cluster to be recreated.
    assert_eq!(
        decide(
            ClusterState::Complete,
            &unusable("2026-11-02T21-12-29Z"),
            &fresh_options(),
            &RestoreRequest::Prompt {
                assume: Some(false)
            }
        ),
        LifecycleAction::Recreate
    );
}

#[test]
fn test_state_detection_partial_clusters_are_repaired_in_place() {
    let snapshot = restorable("2026-11-02T21-12-29Z");
    assert_eq!(
        decide(
            ClusterState::WorkloadUp,
            &snapshot,
            &fresh_options(),
            &RestoreRequest::Fresh
        ),
        LifecycleAction::Wait
    );
    assert_eq!(
        decide(
            ClusterState::KindUp,
            &snapshot,
            &fresh_options(),
            &RestoreRequest::Fresh
        ),
        LifecycleAction::Apply
    );
}

#[test]
fn test_state_detection_snapshot_classification_refuses_damaged_and_old_snapshots() {
    let damaged = classify_snapshot(
        "2026-11-02T21-12-29Z",
        &["etcd.db: SHA-256 does not match metadata".to_string()],
        true,
    );
    assert!(!damaged.restorable());
    assert!(matches!(
        damaged,
        SnapshotAvailability::Unusable { ref reason, .. } if reason.contains("verification")
    ));
    let old = classify_snapshot("2026-11-02T21-12-29Z", &[], false);
    assert!(!old.restorable());
    assert!(matches!(
        old,
        SnapshotAvailability::Unusable { ref reason, .. } if reason.contains("kind-pki.tar")
    ));
    let good = classify_snapshot("2026-11-02T21-12-29Z", &[], true);
    assert!(good.restorable());
    assert_eq!(good.id(), Some("2026-11-02T21-12-29Z"));
    assert_eq!(SnapshotAvailability::None.id(), None);
}

#[test]
fn test_state_detection_restore_request_follows_the_flags() {
    assert_eq!(
        RestoreRequest::from_options(
            &UpOptions {
                force_fresh: true,
                from_snapshot: Some("2026-11-02T21-12-29Z".to_string()),
                yes: true,
                force: false,
            },
            RestorePrompt::Ask
        ),
        RestoreRequest::Fresh
    );
    assert_eq!(
        RestoreRequest::from_options(
            &UpOptions {
                from_snapshot: Some("2026-11-02T21-12-29Z".to_string()),
                ..UpOptions::default()
            },
            RestorePrompt::Ask
        ),
        RestoreRequest::Named("2026-11-02T21-12-29Z".to_string())
    );
    assert_eq!(
        RestoreRequest::from_options(&UpOptions::default(), RestorePrompt::Assume(true)),
        RestoreRequest::Prompt { assume: Some(true) }
    );
    assert_eq!(
        RestoreRequest::from_options(&UpOptions::default(), RestorePrompt::Ask),
        RestoreRequest::Prompt { assume: None }
    );
}

#[test]
fn test_state_detection_down_decisions() {
    let absent = DownFacts::default();
    assert_eq!(
        decide_down(&absent, &DownOptions::default()),
        DownAction::Nothing
    );
    let present = DownFacts {
        kind_present: true,
        workload_applied: true,
        clone_complete: true,
    };
    assert_eq!(
        decide_down(&present, &DownOptions::default()),
        DownAction::SnapshotAndStop
    );
    assert_eq!(
        decide_down(
            &present,
            &DownOptions {
                management_only: true,
                no_snapshot: false
            }
        ),
        DownAction::SnapshotAndStopManagement
    );
    assert_eq!(
        decide_down(
            &present,
            &DownOptions {
                management_only: false,
                no_snapshot: true
            }
        ),
        DownAction::DeleteWorkloadNoSnapshot
    );
    assert_eq!(
        decide_down(
            &present,
            &DownOptions {
                management_only: true,
                no_snapshot: true
            }
        ),
        DownAction::SnapshotAndStopManagement
    );
    assert_eq!(
        ClusterState::Absent.display(),
        "absent",
        "the report names the state"
    );
    assert_eq!(ClusterState::KindUp.display(), "kind-up");
    assert_eq!(ClusterState::WorkloadUp.display(), "workload-up");
    assert_eq!(ClusterState::Complete.display(), "complete");
    assert_eq!(LifecycleAction::Fresh.display(), "fresh");
    assert_eq!(LifecycleAction::Repair.display(), "repair");
    assert_eq!(LifecycleAction::Apply.display(), "apply");
    assert_eq!(LifecycleAction::Wait.display(), "wait");
    assert_eq!(LifecycleAction::None.display(), "none");
    assert_eq!(LifecycleAction::Recreate.display(), "recreate");
    assert_eq!(
        LifecycleAction::Restore {
            snapshot: "x".to_string()
        }
        .display(),
        "restore"
    );
}

/// The tools a probe test builds; only the paths are read.
fn tools() -> ClusterTools {
    ClusterTools::from_config(&manager_cluster())
}

#[test]
fn test_shell_probe_reads_the_kind_cluster_listing() {
    let runner =
        crate::cluster::RecordingRunner::new().with_stdout("get clusters", "other\nk8labs-mgmt\n");
    let probe = ShellProbe {
        runner: &runner,
        tools: tools(),
        namespace: "default".to_string(),
        cluster: "k8labs".to_string(),
        expected_nodes: 3,
        nodes_timeout: std::time::Duration::from_secs(0),
        poll_interval: 1,
    };
    assert!(probe.kind_present().expect("probe runs"));
    let runner = crate::cluster::RecordingRunner::new().with_stdout("get clusters", "other\n");
    let probe = ShellProbe {
        runner: &runner,
        tools: tools(),
        namespace: "default".to_string(),
        cluster: "k8labs".to_string(),
        expected_nodes: 3,
        nodes_timeout: std::time::Duration::from_secs(0),
        poll_interval: 1,
    };
    assert!(!probe.kind_present().expect("probe runs"));
}

#[test]
fn test_shell_probe_reports_a_failed_cluster_info_as_unreachable() {
    let runner =
        crate::cluster::RecordingRunner::new().failing("cluster-info", "connection refused");
    let probe = ShellProbe {
        runner: &runner,
        tools: tools(),
        namespace: "default".to_string(),
        cluster: "k8labs".to_string(),
        expected_nodes: 3,
        nodes_timeout: std::time::Duration::from_secs(0),
        poll_interval: 1,
    };
    assert!(!probe.api_reachable().expect("probe runs"));
    let failing = crate::cluster::RecordingRunner::new().failing("wait --for", "not established");
    let probe = ShellProbe {
        runner: &failing,
        tools: tools(),
        namespace: "default".to_string(),
        cluster: "k8labs".to_string(),
        expected_nodes: 3,
        nodes_timeout: std::time::Duration::from_secs(0),
        poll_interval: 1,
    };
    assert!(!probe.capi_ready().expect("probe runs"));
}

#[test]
fn test_shell_probe_capi_ready_checks_the_crds_and_the_manager() {
    let runner = crate::cluster::RecordingRunner::new();
    let probe = ShellProbe {
        runner: &runner,
        tools: tools(),
        namespace: "default".to_string(),
        cluster: "k8labs".to_string(),
        expected_nodes: 3,
        nodes_timeout: std::time::Duration::from_secs(0),
        poll_interval: 1,
    };
    assert!(probe.capi_ready().expect("probe runs"));
    let commands = runner.commands();
    assert!(
        commands[0].contains(
            "wait --for=condition=Established customresourcedefinition/clusters.cluster.x-k8s.io"
        ),
        "{commands:?}"
    );
    assert!(
        commands[1].contains("wait --for=condition=Available deployment/controller-manager"),
        "{commands:?}"
    );
}
