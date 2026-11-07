//! Progress for the lifecycle's waits and phases.
//!
//! `cluster up`, `cluster down`, and `cluster restore` spend most of their time
//! waiting: for the Kind node to report `Ready`, for the workload `Cluster` to
//! become `Available`, and for every workload node to reach `Ready`. Each of
//! those is a spinner, and each phase around them is one timed event, so an
//! operator learns where the run is instead of watching a silent terminal.
//!
//! The [`Phase`] helper pairs the two halves the rest of the lifecycle needs:
//! a spinner on the human sink and one `operation_start`/`operation_end` pair on
//! the JSON stream. The [`NodeWaiter`] trait is the seam the waits take, so a
//! caller that wants no progress passes [`SilentWaiter`] and a caller that wants
//! it passes [`ProgressWaiter`]; neither the waits nor their tests depend on a
//! particular renderer.

use std::fmt;
use std::time::Duration;

use crate::progress::{json, ProgressTracker, Reporter, Span};

/// A phase of the lifecycle an operator can watch.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Phase {
    /// Inputs, cache verification, and `/dev/kvm`.
    Inputs,
    /// The workload network.
    Network,
    /// The HostAgent install and start.
    Agent,
    /// The Kind management plane creation.
    Kind,
    /// The Cluster API bootstrap.
    Bootstrap,
    /// The workload manifests and addons.
    Workload,
    /// Waiting for the workload `Cluster` to report `Available`.
    ClusterWait,
    /// Waiting for every workload node to reach `Ready`.
    NodeWait,
    /// The snapshot capture.
    Snapshot,
    /// The restore of a snapshot.
    Restore,
    /// The deletion of the workload cluster.
    WorkloadDelete,
    /// The deletion of the Kind management plane.
    KindDelete,
    /// Retention pruning of old snapshots.
    Prune,
}

impl Phase {
    /// Every phase, in the order a fresh `cluster up` runs them.
    pub const ALL: [Self; 13] = [
        Self::Inputs,
        Self::Network,
        Self::Agent,
        Self::Kind,
        Self::Bootstrap,
        Self::Workload,
        Self::ClusterWait,
        Self::NodeWait,
        Self::Snapshot,
        Self::Restore,
        Self::WorkloadDelete,
        Self::KindDelete,
        Self::Prune,
    ];

    /// The stable, lower-case name used on both sinks.
    #[must_use]
    pub fn name(self) -> &'static str {
        match self {
            Self::Inputs => "inputs",
            Self::Network => "network",
            Self::Agent => "agent",
            Self::Kind => "kind",
            Self::Bootstrap => "bootstrap",
            Self::Workload => "workload",
            Self::ClusterWait => "cluster wait",
            Self::NodeWait => "node wait",
            Self::Snapshot => "snapshot",
            Self::Restore => "restore",
            Self::WorkloadDelete => "workload delete",
            Self::KindDelete => "kind delete",
            Self::Prune => "prune",
        }
    }

    /// The subsystem an event about this phase belongs to.
    #[must_use]
    pub fn subsystem(self) -> &'static str {
        match self {
            Self::Network => "network",
            Self::Agent => "agent",
            Self::Snapshot => "snapshot",
            Self::Restore => "restore",
            Self::Prune => "snapshot",
            _ => "cluster",
        }
    }

    /// The JSON operation this phase reports as.
    #[must_use]
    pub fn operation(self) -> json::Operation {
        json::Operation::new(self.subsystem()).step(self.name())
    }

    /// Start the phase: a spinner on the human sink and a `start` event.
    #[must_use]
    pub fn start(self, progress: &Reporter) -> PhaseProgress {
        let tracker = progress.start_spinner(self.name());
        if !progress.is_quiet() {
            progress.event(&json::JsonEvent::start(self.operation()).with_origin("k8labs"));
        }
        PhaseProgress {
            phase: self,
            tracker,
            reporter: progress.clone(),
            span: Span::start(self.operation().name()),
        }
    }
}

impl fmt::Display for Phase {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(self.name())
    }
}

/// One running phase of the lifecycle.
#[derive(Debug)]
pub struct PhaseProgress {
    phase: Phase,
    tracker: ProgressTracker,
    reporter: Reporter,
    span: Span,
}

impl PhaseProgress {
    /// The phase being reported.
    #[must_use]
    pub fn phase(&self) -> Phase {
        self.phase
    }

    /// The bar the phase renders on.
    #[must_use]
    pub fn tracker(&self) -> &ProgressTracker {
        &self.tracker
    }

    /// Note what the phase is doing, without ending it.
    pub fn step(&self, message: &str) {
        self.tracker.set_message(message);
    }

    /// End the phase successfully, logging its duration.
    pub fn end(self, message: &str) -> Duration {
        self.tracker.set_message(message);
        let elapsed = self.span.end();
        if !self.reporter.is_quiet() {
            self.reporter.event(
                &json::JsonEvent::end(self.phase.operation(), elapsed, message)
                    .with_origin("k8labs"),
            );
        }
        elapsed
    }

    /// End the phase as failed, keeping the error text on the stream.
    pub fn fail(self, message: &str) -> Duration {
        self.tracker.set_message(message);
        if !self.reporter.is_quiet() {
            self.reporter.event(
                &json::JsonEvent::error(self.phase.operation(), message).with_origin("k8labs"),
            );
        }
        self.span.end()
    }
}

/// Reports that a wait is running and when it ends.
///
/// The two waits of the lifecycle — the workload `Cluster` and its nodes — take
/// this trait instead of a [`Reporter`], so the wait code has one call shape and
/// the tests can assert the order of the calls without a renderer.
pub trait NodeWaiter {
    /// The wait for `what` started; `timeout` is its budget.
    fn waiting(&self, what: &str, timeout: Duration);

    /// One poll of the wait completed.
    fn poll(&self, what: &str, attempt: u64, detail: &str);

    /// The wait finished.
    fn done(&self, what: &str, duration: Duration);
}

/// A waiter that reports nothing.
#[derive(Debug, Clone, Copy, Default, PartialEq, Eq)]
pub struct SilentWaiter;

impl NodeWaiter for SilentWaiter {
    fn waiting(&self, _what: &str, _timeout: Duration) {}
    fn poll(&self, _what: &str, _attempt: u64, _detail: &str) {}
    fn done(&self, _what: &str, _duration: Duration) {}
}

/// A waiter that renders through a [`Reporter`].
///
/// Each poll is one spinner frame, and each `done` is one timed
/// `operation_end` event carrying the wait's duration, so a consumer sees how
/// long the nodes took without a separate timestamp stream.
#[derive(Debug)]
pub struct ProgressWaiter {
    reporter: Reporter,
    tracker: ProgressTracker,
    attempts: std::cell::Cell<u64>,
    operation: json::Operation,
}

impl ProgressWaiter {
    /// A waiter rendering through `reporter` under `what`.
    #[must_use]
    pub fn new(reporter: &Reporter, what: &str) -> Self {
        let operation = json::Operation::new("cluster").step(what);
        Self {
            reporter: reporter.clone(),
            tracker: reporter.start_spinner(what),
            attempts: std::cell::Cell::new(0),
            operation,
        }
    }

    /// The tracker the waiter renders on.
    #[must_use]
    pub fn tracker(&self) -> &ProgressTracker {
        &self.tracker
    }

    /// How many polls were reported.
    #[must_use]
    pub fn attempts(&self) -> u64 {
        self.attempts.get()
    }
}

impl NodeWaiter for ProgressWaiter {
    fn waiting(&self, what: &str, timeout: Duration) {
        self.tracker.set_message(&format!(
            "waiting for {what} (up to {})",
            crate::progress::render_duration(timeout)
        ));
    }

    fn poll(&self, what: &str, attempt: u64, detail: &str) {
        self.attempts.set(attempt);
        if !self.reporter.is_quiet() {
            self.reporter.event(
                &json::JsonEvent::progress(self.operation.clone(), what, attempt, None)
                    .with_message(detail),
            );
        }
        self.tracker
            .set_message(&format!("waiting for {what} (poll {attempt}): {detail}"));
    }

    fn done(&self, what: &str, duration: Duration) {
        if !self.reporter.is_quiet() {
            self.reporter.event(
                &json::JsonEvent::end(
                    self.operation.clone(),
                    duration,
                    &format!(
                        "{what} ready after {}",
                        crate::progress::render_duration(duration)
                    ),
                )
                .with_item(what),
            );
        }
        self.tracker.set_message(&format!(
            "{what} ready after {}",
            crate::progress::render_duration(duration)
        ));
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{Arc, Mutex};

    fn json_reporter() -> (Arc<Mutex<Vec<json::JsonEvent>>>, Reporter) {
        let collected = Arc::new(Mutex::new(Vec::new()));
        let sink = {
            let collected = collected.clone();
            move |event: &json::JsonEvent| collected.lock().expect("lock").push(event.clone())
        };
        (collected, Reporter::json(sink))
    }

    #[test]
    fn every_phase_has_a_stable_name() {
        let names: Vec<&str> = Phase::ALL.iter().map(|phase| phase.name()).collect();
        assert_eq!(names.len(), 13);
        assert!(names.contains(&"node wait"));
        assert_eq!(Phase::NodeWait.operation().name(), "cluster node wait");
        assert_eq!(Phase::Snapshot.operation().name(), "snapshot snapshot");
        assert_eq!(Phase::NodeWait.subsystem(), "cluster");
        assert_eq!(Phase::Restore.subsystem(), "restore");
        assert_eq!(Phase::Inputs.to_string(), "inputs");
    }

    #[test]
    fn phase_emits_start_and_end_events() {
        let (collected, reporter) = json_reporter();
        let phase = Phase::Workload.start(&reporter);
        phase.step("applying capi/cluster.yaml");
        phase.end("workload manifests applied");
        let collected = collected.lock().expect("lock").clone();
        let start = collected
            .iter()
            .find(|event| event.event == "operation_start")
            .expect("the phase starts");
        assert_eq!(
            start.operation, "workload",
            "the tracker reports under the phase name; the end event carries the \
             subsystem-qualified operation"
        );
        let end = collected
            .iter()
            .find(|event| event.event == "operation_end")
            .expect("the phase ends");
        assert_eq!(end.outcome.as_deref(), Some("ok"));
        assert_eq!(
            end.operation, "cluster workload",
            "the end event is qualified by its subsystem"
        );
        assert!(end.duration_ms.is_some());
    }

    #[test]
    fn failed_phase_reports_the_error_kind() {
        let (collected, reporter) = json_reporter();
        Phase::Kind.start(&reporter).fail("kind create failed");
        let collected = collected.lock().expect("lock").clone();
        let error = collected
            .iter()
            .find(|event| event.event == "operation_error")
            .expect("the failure is reported");
        assert_eq!(error.message.as_deref(), Some("kind create failed"));
    }

    #[test]
    fn progress_waiter_counts_polls_and_ends() {
        let (collected, reporter) = json_reporter();
        let waiter = ProgressWaiter::new(&reporter, "node wait");
        waiter.waiting("node wait", Duration::from_secs(600));
        waiter.poll("node wait", 1, "0/2 Ready");
        waiter.poll("node wait", 2, "2/2 Ready");
        waiter.done("node wait", Duration::from_secs(42));
        assert_eq!(waiter.attempts(), 2);
        let collected = collected.lock().expect("lock").clone();
        let first = collected.first().expect("the wait reports");
        assert_eq!(first.operation, "node wait");
        let polls: Vec<&json::JsonEvent> = collected
            .iter()
            .filter(|event| event.event == "operation_progress")
            .collect();
        assert_eq!(polls.len(), 2, "one event per poll: {collected:?}");
        assert_eq!(polls[1].item.as_deref(), Some("node wait"));
        assert_eq!(collected.last().expect("end").event, "operation_end");
    }

    #[test]
    fn the_silent_waiter_accepts_every_call() {
        let waiter = SilentWaiter;
        waiter.waiting("cluster wait", Duration::from_secs(1));
        waiter.poll("cluster wait", 1, "pending");
        waiter.done("cluster wait", Duration::from_millis(5));
    }

    #[test]
    fn a_quiet_phase_renders_nothing() {
        let quiet = Reporter::quiet();
        let phase = Phase::NodeWait.start(&quiet);
        assert!(phase.tracker().is_silent());
        phase.end("done");
    }
}
