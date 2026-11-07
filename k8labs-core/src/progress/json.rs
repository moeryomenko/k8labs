//! The structured event `--json` prints: one JSON object per line.
//!
//! The schema is fixed here so a consumer can depend on it, and so a change to
//! it is a change to this file alone:
//!
//! ```json
//! {"schema":"k8labs.progress","schema_version":1,"event":"operation_start",
//!  "operation":"cache download","origin":"k8labs","phase":"start",
//!  "progress":{"position":0,"total":3}}
//! ```
//!
//! Every line is one complete object terminated by a newline; there is no
//! envelope and no indentation, which is what makes the stream parseable
//! line-by-line. Fields whose value does not apply are omitted rather than
//! written as `null`, so a consumer can test for presence.
//!
//! - `event` — one of `operation_start`, `operation_progress`,
//!   `operation_end`, or `operation_error`;
//! - `operation` — the subsystem and step, for example `cache download`;
//! - `phase` — `start`, `progress`, `complete`, or `error`;
//! - `item` — the artifact, image, file, or node the line is about;
//! - `progress` — the position within the operation and its total, when known;
//! - `duration_ms` — how long an `operation_end` took;
//! - `outcome` — `ok` or `error` on an `operation_end`;
//! - `message` — the operator-facing text of the step.

use serde::{Deserialize, Serialize};

/// Identifier of the event schema, stable across versions.
pub const SCHEMA: &str = "k8labs.progress";
/// Version of the event schema; bumped when a field changes meaning.
pub const SCHEMA_VERSION: u32 = 1;

/// What a line reports.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum EventKind {
    /// A long operation began.
    OperationStart,
    /// One step, item, or poll of an operation.
    OperationProgress,
    /// The operation finished successfully.
    OperationEnd,
    /// The operation failed.
    OperationError,
}

impl EventKind {
    /// The stable wire name of this kind.
    #[must_use]
    pub fn as_str(self) -> &'static str {
        match self {
            Self::OperationStart => "operation_start",
            Self::OperationProgress => "operation_progress",
            Self::OperationEnd => "operation_end",
            Self::OperationError => "operation_error",
        }
    }
}

/// Where one line sits in its operation.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Phase {
    /// The operation started.
    Start,
    /// A step of the operation happened.
    Progress,
    /// One item finished.
    Complete,
    /// The operation failed.
    Error,
}

impl Phase {
    /// The stable wire name of this phase.
    #[must_use]
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Start => "start",
            Self::Progress => "progress",
            Self::Complete => "complete",
            Self::Error => "error",
        }
    }
}

/// How an operation ended.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Outcome {
    /// The operation completed.
    Ok,
    /// The operation failed.
    Error,
}

impl Outcome {
    /// The stable wire name of this outcome.
    #[must_use]
    pub fn as_str(self) -> &'static str {
        match self {
            Self::Ok => "ok",
            Self::Error => "error",
        }
    }
}

/// The subsystem and step an event belongs to.
///
/// The pair is rendered back as `<subsystem> <step>` in `operation`, so
/// `cache download` and `cluster wait` never collide.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct Operation {
    subsystem: String,
    step: Option<String>,
}

impl Operation {
    /// An operation named by its subsystem alone.
    #[must_use]
    pub fn new(subsystem: impl Into<String>) -> Self {
        Self {
            subsystem: subsystem.into(),
            step: None,
        }
    }

    /// The same operation with its step named, e.g. `cache`/`download`.
    #[must_use]
    pub fn step(mut self, step: impl Into<String>) -> Self {
        self.step = Some(step.into());
        self
    }

    /// The subsystem alone.
    #[must_use]
    pub fn subsystem(&self) -> &str {
        &self.subsystem
    }

    /// The step, when one is named.
    #[must_use]
    pub fn step_name(&self) -> Option<&str> {
        self.step.as_deref()
    }

    /// The dotted-with-spaces operation name.
    #[must_use]
    pub fn name(&self) -> String {
        match &self.step {
            Some(step) => format!("{} {step}", self.subsystem),
            None => self.subsystem.clone(),
        }
    }
}

/// The position of a step within its operation.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
pub struct Progress {
    /// Steps completed, zero-based at the start.
    pub position: u64,
    /// Steps in total, when the count is known.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub total: Option<u64>,
}

/// One line of the `--json` stream.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct JsonEvent {
    /// The schema identifier, always [`SCHEMA`].
    pub schema: String,
    /// The schema version, always [`SCHEMA_VERSION`].
    pub schema_version: u32,
    /// What the line reports.
    pub event: String,
    /// The operation, rendered as `<subsystem> <step>`.
    pub operation: String,
    /// The executable the line came from.
    pub origin: String,
    /// Where the line sits in its operation.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub phase: Option<String>,
    /// The artifact, image, file, or node the line is about.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub item: Option<String>,
    /// The position within the operation.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub progress: Option<Progress>,
    /// How long the operation took, in milliseconds.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub duration_ms: Option<u64>,
    /// How the operation ended.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub outcome: Option<String>,
    /// The operator-facing text of the step.
    #[serde(skip_serializing_if = "Option::is_none")]
    pub message: Option<String>,
}

impl JsonEvent {
    /// One event of `kind` about `operation`.
    #[must_use]
    pub fn new(kind: EventKind, operation: Operation) -> Self {
        Self {
            schema: SCHEMA.to_string(),
            schema_version: SCHEMA_VERSION,
            event: kind.as_str().to_string(),
            operation: operation.name(),
            origin: "k8labs".to_string(),
            phase: None,
            item: None,
            progress: None,
            duration_ms: None,
            outcome: None,
            message: None,
        }
    }

    /// The same event attributed to `origin`.
    #[must_use]
    pub fn with_origin(mut self, origin: impl Into<String>) -> Self {
        self.origin = origin.into();
        self
    }

    /// The same event at `phase`.
    #[must_use]
    pub fn with_phase(mut self, phase: Phase) -> Self {
        self.phase = Some(phase.as_str().to_string());
        self
    }

    /// The same event about `item`.
    #[must_use]
    pub fn with_item(mut self, item: impl Into<String>) -> Self {
        self.item = Some(item.into());
        self
    }

    /// The same event carrying `position` of `total` steps.
    #[must_use]
    pub fn with_counters(mut self, position: u64, total: Option<u64>) -> Self {
        self.progress = Some(Progress { position, total });
        self
    }

    /// The same event with its operation's duration.
    #[must_use]
    pub fn with_duration(mut self, elapsed: std::time::Duration) -> Self {
        self.duration_ms = Some(u64::try_from(elapsed.as_millis()).unwrap_or(u64::MAX));
        self
    }

    /// The same event with its outcome.
    #[must_use]
    pub fn with_outcome(mut self, outcome: Outcome) -> Self {
        // The kind follows the outcome so a consumer can switch on one field.
        self.event = match outcome {
            Outcome::Ok => EventKind::OperationEnd,
            Outcome::Error => EventKind::OperationError,
        }
        .as_str()
        .to_string();
        self.outcome = Some(outcome.as_str().to_string());
        self
    }

    /// The same event with a message.
    #[must_use]
    pub fn with_message(mut self, message: impl Into<String>) -> Self {
        self.message = Some(message.into());
        self
    }

    /// Render the line, without its trailing newline.
    ///
    /// # Errors
    ///
    /// Returns [`crate::Error::Cluster`] when the event cannot be serialised,
    /// which cannot happen for this shape but keeps the signature honest.
    pub fn render(&self) -> Result<String, crate::Error> {
        serde_json::to_string(self).map_err(|error| {
            crate::Error::Cluster(format!("failed to render a JSON event: {error}"))
        })
    }

    /// Parse one line back into an event.
    ///
    /// # Errors
    ///
    /// Returns [`crate::Error::Cluster`] when the line is not a valid event.
    pub fn parse(line: &str) -> Result<Self, crate::Error> {
        serde_json::from_str(line)
            .map_err(|error| crate::Error::Cluster(format!("invalid JSON event: {error}")))
    }
}

/// The opinionated constructors the subsystems share.
impl JsonEvent {
    /// The `operation_start` line for `operation`.
    #[must_use]
    pub fn start(operation: Operation) -> Self {
        Self::new(EventKind::OperationStart, operation).with_phase(Phase::Start)
    }

    /// The `operation_progress` line for `item` of `operation`.
    #[must_use]
    pub fn progress(operation: Operation, item: &str, position: u64, total: Option<u64>) -> Self {
        Self::new(EventKind::OperationProgress, operation)
            .with_phase(Phase::Complete)
            .with_item(item)
            .with_counters(position, total)
    }

    /// The `operation_end` line for `operation`, with its duration.
    #[must_use]
    pub fn end(operation: Operation, elapsed: std::time::Duration, message: &str) -> Self {
        Self::new(EventKind::OperationEnd, operation)
            .with_outcome(Outcome::Ok)
            .with_duration(elapsed)
            .with_message(message)
    }

    /// The `operation_error` line for `operation`.
    #[must_use]
    pub fn error(operation: Operation, message: &str) -> Self {
        Self::new(EventKind::OperationError, operation)
            .with_outcome(Outcome::Error)
            .with_phase(Phase::Error)
            .with_message(message)
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::time::Duration;

    #[test]
    fn start_event_has_the_stable_shape() {
        let event = JsonEvent::start(Operation::new("cache").step("download"));
        let rendered = serde_json::to_string(&event).expect("renders");
        assert!(rendered.starts_with('{'), "{rendered}");
        assert!(!rendered.contains('\n'), "{rendered}");
        let value: serde_json::Value = serde_json::from_str(&rendered).expect("parses");
        assert_eq!(value["schema"], SCHEMA);
        assert_eq!(value["schema_version"], SCHEMA_VERSION);
        assert_eq!(value["event"], "operation_start");
        assert_eq!(value["operation"], "cache download");
        assert_eq!(value["phase"], "start");
        assert_eq!(value["origin"], "k8labs");
        assert!(value.get("item").is_none());
    }

    #[test]
    fn progress_event_names_the_item_and_position() {
        let event = JsonEvent::progress(
            Operation::new("snapshot").step("copy"),
            "etcd.db",
            2,
            Some(4),
        );
        let value = serde_json::to_value(&event).expect("renders");
        assert_eq!(value["event"], "operation_progress");
        assert_eq!(value["phase"], "complete");
        assert_eq!(value["item"], "etcd.db");
        assert_eq!(value["progress"]["position"], 2);
        assert_eq!(value["progress"]["total"], 4);
    }

    #[test]
    fn end_event_carries_the_duration_and_outcome() {
        let event = JsonEvent::end(
            Operation::new("cluster").step("wait"),
            Duration::from_millis(1_500),
            "every node is Ready",
        );
        let value = serde_json::to_value(&event).expect("renders");
        assert_eq!(value["event"], "operation_end");
        assert_eq!(value["outcome"], "ok");
        assert_eq!(value["duration_ms"], 1_500);
        assert_eq!(value["message"], "every node is Ready");
    }

    #[test]
    fn error_event_switches_the_kind_and_phase() {
        let event = JsonEvent::error(Operation::new("cache").step("pull"), "registry refused");
        assert_eq!(event.event, "operation_error");
        assert_eq!(event.phase.as_deref(), Some("error"));
        assert_eq!(event.outcome.as_deref(), Some("error"));
        let parsed = JsonEvent::parse(&event.render().expect("renders")).expect("parses");
        assert_eq!(parsed, event);
    }

    #[test]
    fn operation_names_compose_from_the_subsystem_and_step() {
        assert_eq!(Operation::new("cache").name(), "cache");
        assert_eq!(
            Operation::new("cache").step("download").name(),
            "cache download"
        );
        assert_eq!(
            Operation::new("cache").step("download").step_name(),
            Some("download")
        );
        assert_eq!(Operation::new("cache").subsystem(), "cache");
    }

    #[test]
    fn every_enum_name_is_stable() {
        assert_eq!(EventKind::OperationStart.as_str(), "operation_start");
        assert_eq!(EventKind::OperationProgress.as_str(), "operation_progress");
        assert_eq!(EventKind::OperationEnd.as_str(), "operation_end");
        assert_eq!(EventKind::OperationError.as_str(), "operation_error");
        assert_eq!(Phase::Start.as_str(), "start");
        assert_eq!(Phase::Progress.as_str(), "progress");
        assert_eq!(Phase::Complete.as_str(), "complete");
        assert_eq!(Phase::Error.as_str(), "error");
        assert_eq!(Outcome::Ok.as_str(), "ok");
        assert_eq!(Outcome::Error.as_str(), "error");
    }

    #[test]
    fn a_malformed_line_is_rejected() {
        assert!(JsonEvent::parse("not json").is_err());
        assert!(JsonEvent::parse(r#"{"schema":"x"}"#).is_err());
    }
}
