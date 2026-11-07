//! The operation journal written next to every snapshot.
//!
//! `journal.json` answers one question: *can this directory be trusted?* It is
//! created when a snapshot starts, rewritten after every step so a reader can
//! see how far the operation got, and marked complete as the last write before
//! the directory is published. A directory without a complete journal is either
//! still being built or was abandoned by a crash, and the next run deletes it.
//!
//! The journal is written after the step it describes, so the step in
//! [`SnapshotJournal::last_completed`] is known to have finished and
//! [`SnapshotJournal::current`] is the step that may have been interrupted.

use std::collections::BTreeMap;
use std::path::Path;

use serde::{Deserialize, Serialize};

use super::{write_synced, JOURNAL_FILE};
use crate::error::{Error, IoOp};

/// Phase a journal is in.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum JournalPhase {
    /// The snapshot is being built; the directory is not usable yet.
    Running,
    /// Every step finished and the directory is about to be published.
    Complete,
    /// The operation failed; the directory is to be discarded.
    Failed,
}

impl JournalPhase {
    /// Lower-case name used in reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Running => "running",
            Self::Complete => "complete",
            Self::Failed => "failed",
        }
    }
}

/// One step of the snapshot pipeline.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum JournalStep {
    /// The staging directory exists and the journal names the operation.
    Intent,
    /// `etcdctl snapshot save` wrote `etcd.db`.
    Etcd,
    /// The Kind configuration was captured.
    KindConfig,
    /// The Cluster API objects were captured.
    CapiState,
    /// `k8labs snapshot restore` reports which archive a restore would install.
    KindPki,
    /// Every VM disk was copied.
    VmDisks,
    /// Every file was hashed into `metadata.json`.
    Metadata,
    /// The directory was flushed and `metadata.json` is durable.
    Sync,
    /// The journal was marked complete; publication is the only step left.
    Completed,
}

impl JournalStep {
    /// Lower-case name used in reports.
    #[must_use]
    pub fn display(self) -> &'static str {
        match self {
            Self::Intent => "intent",
            Self::Etcd => "etcd",
            Self::KindConfig => "kind-config",
            Self::CapiState => "capi-state",
            Self::KindPki => "kind-pki",
            Self::VmDisks => "vm-disks",
            Self::Metadata => "metadata",
            Self::Sync => "sync",
            Self::Completed => "completed",
        }
    }

    /// Every step in execution order.
    #[must_use]
    pub fn all() -> &'static [JournalStep] {
        &[
            Self::Intent,
            Self::Etcd,
            Self::KindConfig,
            Self::CapiState,
            Self::KindPki,
            Self::VmDisks,
            Self::Metadata,
            Self::Sync,
            Self::Completed,
        ]
    }
}

/// The `journal.json` document.
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
#[serde(deny_unknown_fields)]
pub struct SnapshotJournal {
    /// Document version of the journal itself.
    pub schema_version: u32,
    /// Snapshot id the journal belongs to.
    pub snapshot: String,
    /// Cluster the snapshot belongs to.
    pub cluster: String,
    /// Process id that started the operation.
    pub pid: u32,
    /// Started time, in Unix seconds.
    pub started_at: u64,
    /// Last update time, in Unix seconds.
    pub updated_at: u64,
    /// Current phase.
    pub phase: JournalPhase,
    /// The last step written to disk as finished.
    pub last_completed: JournalStep,
    /// The step that was running when the journal was last written.
    pub current: JournalStep,
    /// Per-step completion times, in Unix seconds.
    #[serde(default)]
    pub steps: BTreeMap<String, u64>,
    /// Failure description, set when the phase is failed.
    #[serde(default)]
    pub error: Option<String>,
}

/// Version of the journal document this build writes.
pub const JOURNAL_SCHEMA_VERSION: u32 = 1;

impl SnapshotJournal {
    /// A journal for a snapshot that is about to start.
    #[must_use]
    pub fn begin(cluster: &str, snapshot: &str, started_at: u64) -> Self {
        Self {
            schema_version: JOURNAL_SCHEMA_VERSION,
            snapshot: snapshot.to_string(),
            cluster: cluster.to_string(),
            pid: std::process::id(),
            started_at,
            updated_at: started_at,
            phase: JournalPhase::Running,
            last_completed: JournalStep::Intent,
            current: JournalStep::Etcd,
            steps: BTreeMap::new(),
            error: None,
        }
    }

    /// Record `step` as completed at `now` and point at the next step.
    ///
    /// Marking [`JournalStep::Completed`] also moves the phase to
    /// [`JournalPhase::Complete`]: that is the commit point of the snapshot.
    pub fn complete_step(&mut self, step: JournalStep, next: JournalStep, now: u64) {
        self.steps.insert(step.display().to_string(), now);
        self.last_completed = step;
        self.current = next;
        self.updated_at = now;
        if step == JournalStep::Completed {
            self.phase = JournalPhase::Complete;
        }
    }

    /// Record a failure.
    pub fn fail(&mut self, error: impl Into<String>, now: u64) {
        self.phase = JournalPhase::Failed;
        self.error = Some(error.into());
        self.updated_at = now;
    }

    /// The snapshot finished every step and may be published.
    #[must_use]
    pub fn is_complete(&self) -> bool {
        self.phase == JournalPhase::Complete && self.last_completed == JournalStep::Completed
    }

    /// Write the journal, replacing the previous version atomically.
    ///
    /// The document is written to `journal.json.tmp`, synced, and renamed over
    /// `journal.json`, so a reader never sees a half-written journal.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Snapshot`] when the document does not serialise and
    /// [`Error::Io`] when the write or rename fails.
    pub fn write(&self, directory: &Path) -> Result<(), Error> {
        let path = directory.join(JOURNAL_FILE);
        let temporary = directory.join(format!("{JOURNAL_FILE}.tmp"));
        let mut rendered = serde_json::to_vec_pretty(self)
            .map_err(|error| Error::Snapshot(format!("failed to render journal: {error}")))?;
        rendered.push(b'\n');
        write_synced(&temporary, &rendered)?;
        std::fs::rename(&temporary, &path)
            .map_err(|source| Error::io(IoOp::Write, &path, source))?;
        super::fsync_dir(directory)
    }

    /// Read `journal.json` from a directory.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Io`] when the file is missing or unreadable and
    /// [`Error::Snapshot`] when it is not a journal this build understands.
    pub fn read(directory: &Path) -> Result<Self, Error> {
        let path = directory.join(JOURNAL_FILE);
        let contents = std::fs::read_to_string(&path)
            .map_err(|source| Error::io(IoOp::Read, &path, source))?;
        let journal: Self = serde_json::from_str(&contents).map_err(|error| {
            Error::Snapshot(format!("invalid journal {}: {error}", path.display()))
        })?;
        if journal.schema_version != JOURNAL_SCHEMA_VERSION {
            return Err(Error::Snapshot(format!(
                "journal {} has schema_version {}; this build requires {JOURNAL_SCHEMA_VERSION}",
                path.display(),
                journal.schema_version
            )));
        }
        Ok(journal)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn journal_lifecycle_reaches_complete() {
        let directory = tempfile::tempdir().expect("temp dir");
        let mut journal = SnapshotJournal::begin("k8labs", "2026-01-01T00-00-00Z", 100);
        journal.write(directory.path()).expect("intent written");

        let steps = JournalStep::all();
        for (index, step) in steps.iter().enumerate().skip(1) {
            journal.complete_step(*step, JournalStep::Completed, 100 + index as u64);
            journal.write(directory.path()).expect("step written");
            let read = SnapshotJournal::read(directory.path()).expect("journal readable");
            assert_eq!(read.last_completed, *step);
            let expected = if *step == JournalStep::Completed {
                JournalPhase::Complete
            } else {
                JournalPhase::Running
            };
            assert_eq!(read.phase, expected);
        }

        let read = SnapshotJournal::read(directory.path()).expect("journal readable");
        assert!(read.is_complete());
        assert_eq!(read.phase, JournalPhase::Complete);
        assert_eq!(
            read.steps.len(),
            steps.len() - 1,
            "intent is not a completed step"
        );
        assert!(!directory
            .path()
            .join(format!("{JOURNAL_FILE}.tmp"))
            .exists());
    }

    #[test]
    fn journal_failure_is_recorded() {
        let directory = tempfile::tempdir().expect("temp dir");
        let mut journal = SnapshotJournal::begin("k8labs", "2026-01-01T00-00-00Z", 100);
        journal.complete_step(JournalStep::Etcd, JournalStep::KindConfig, 101);
        journal.fail("etcdctl snapshot save failed", 102);
        journal.write(directory.path()).expect("written");
        let read = SnapshotJournal::read(directory.path()).expect("readable");
        assert_eq!(read.phase, JournalPhase::Failed);
        assert!(!read.is_complete());
        assert_eq!(read.error.as_deref(), Some("etcdctl snapshot save failed"));
        assert_eq!(read.last_completed, JournalStep::Etcd);
        assert_eq!(read.current, JournalStep::KindConfig);
    }

    #[test]
    fn crash_leaves_a_running_journal() {
        let directory = tempfile::tempdir().expect("temp dir");
        let mut journal = SnapshotJournal::begin("k8labs", "2026-01-01T00-00-00Z", 100);
        journal.complete_step(JournalStep::Etcd, JournalStep::KindConfig, 101);
        journal.write(directory.path()).expect("written");
        // The process dies here: no further write happens.
        let recovered = SnapshotJournal::read(directory.path()).expect("readable");
        assert_eq!(recovered.phase, JournalPhase::Running);
        assert!(!recovered.is_complete());
        assert_eq!(recovered.current, JournalStep::KindConfig);
    }

    #[test]
    fn missing_journal_is_an_error() {
        let directory = tempfile::tempdir().expect("temp dir");
        let error = SnapshotJournal::read(directory.path()).expect_err("no journal");
        assert!(
            error.report().contains("journal.json"),
            "{}",
            error.report()
        );
    }

    #[test]
    fn unsupported_schema_is_rejected() {
        let directory = tempfile::tempdir().expect("temp dir");
        let mut journal = SnapshotJournal::begin("k8labs", "2026-01-01T00-00-00Z", 100);
        journal.schema_version = 7;
        std::fs::write(
            directory.path().join(JOURNAL_FILE),
            serde_json::to_vec(&journal).expect("json"),
        )
        .expect("written");
        let error = SnapshotJournal::read(directory.path()).expect_err("schema 7 rejected");
        assert!(error.report().contains("schema_version 7"));
    }

    #[test]
    fn step_and_phase_names_are_stable() {
        assert_eq!(JournalStep::VmDisks.display(), "vm-disks");
        assert_eq!(JournalPhase::Running.display(), "running");
        assert_eq!(JournalStep::all().len(), 9);
        assert_eq!(JournalStep::all()[0], JournalStep::Intent);
        assert_eq!(JournalStep::KindPki.display(), "kind-pki");
        assert_eq!(JournalStep::all()[8], JournalStep::Completed);
    }
}
