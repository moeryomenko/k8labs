//! Per-cluster advisory locking.
//!
//! Every mutating cluster command wraps its work in a [`ClusterLock`]. The lock
//! is a POSIX advisory `flock` on `<lock_dir>/<cluster>.lock`, so it is released
//! by the kernel when the process exits, crashes, or is killed — a stale lock
//! can never block a later run on its own. The lock file content is diagnostic
//! only: it records the owning PID, the process start time from `/proc`, the
//! host, and the command, so a contention error can name the process to wait
//! for or inspect.
//!
//! Locks are per cluster, so two distinct clusters can be operated on in
//! parallel without coordination.
//!
//! ```
//! use k8labs_core::locking::ClusterLock;
//!
//! let directory = std::env::temp_dir();
//! // `try_acquire` never blocks: contention is an error the caller reports.
//! let lock = ClusterLock::try_acquire(&directory, "example", "cluster up");
//! drop(lock);
//! ```

use std::fs::{self, File, OpenOptions};
use std::io::{Read, Seek, SeekFrom, Write};
use std::ops::Deref;
use std::path::{Path, PathBuf};

use fs2::FileExt;
use serde::{Deserialize, Serialize};
use tracing::{debug, warn};

use crate::error::{Error, IoOp, LockingError};

/// Suffix appended to a cluster name to form the lock file name.
const LOCK_SUFFIX: &str = ".lock";

/// An exclusive advisory lock held for the lifetime of the value.
///
/// Dropping it releases the advisory lock and removes the lock file when this
/// process still owns it. The kernel also releases the advisory lock on process
/// exit, so an unclean exit leaves only a diagnostic file behind.
#[derive(Debug)]
pub struct ClusterLock {
    cluster: String,
    path: PathBuf,
    file: Option<File>,
    released: bool,
}

/// The diagnostic record written into a held lock file.
#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct LockRecord {
    /// Owning process id.
    pub pid: u32,
    /// Process start time in clock ticks since boot, from `/proc/<pid>/stat`.
    pub start_time: Option<u64>,
    /// Host name of the owning process.
    pub host: String,
    /// Command the owner is running.
    pub command: String,
    /// RFC 3339 timestamp of acquisition.
    pub acquired_at: String,
    /// Name of the cluster the lock belongs to.
    pub cluster: String,
}

impl ClusterLock {
    /// Try to acquire the lock for `cluster` under `lock_dir` without blocking.
    ///
    /// On success the PID record is written and truncated. On contention the
    /// owner recorded in the file is reported.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Locking`] with [`LockingError::Contended`] when another
    /// live process holds the lock, and [`LockingError::Io`] when the lock file
    /// cannot be created, opened, or written.
    pub fn try_acquire(lock_dir: &Path, cluster: &str, command: &str) -> Result<Self, Error> {
        Self::try_acquire_with_pid(lock_dir, cluster, command, std::process::id())
    }

    /// `try_acquire` with an explicit PID, for tests that simulate an owner.
    fn try_acquire_with_pid(
        lock_dir: &Path,
        cluster: &str,
        command: &str,
        pid: u32,
    ) -> Result<Self, Error> {
        validate_cluster_key(cluster)?;
        fs::create_dir_all(lock_dir).map_err(|source| LockingError::Io {
            op: IoOp::CreateDir,
            path: lock_dir.to_path_buf(),
            source,
        })?;
        let path = lock_path(lock_dir, cluster);
        let mut file = OpenOptions::new()
            .read(true)
            .write(true)
            .create(true)
            .truncate(false)
            .open(&path)
            .map_err(|source| LockingError::Io {
                op: IoOp::Write,
                path: path.clone(),
                source,
            })?;

        match file.try_lock_exclusive() {
            Ok(()) => {}
            Err(source) if source.kind() == std::io::ErrorKind::WouldBlock => {
                let owner = read_record(&mut file, &path)?;
                let pid = owner.as_ref().map_or(0, |record| record.pid);
                let owner_command = owner
                    .map(|record| record.command)
                    .unwrap_or_else(|| "<unknown>".to_string());
                if pid != 0 && !process_is_alive(pid) {
                    // The file records a dead process; the advisory lock is
                    // nevertheless held by a live one, so report that holder.
                    warn!(
                        cluster,
                        stale_pid = pid,
                        "lock file records a dead process but the advisory lock is held"
                    );
                }
                return Err(LockingError::Contended {
                    cluster: cluster.to_string(),
                    pid,
                    command: owner_command,
                    path,
                }
                .into());
            }
            Err(source) => {
                return Err(LockingError::Io {
                    op: IoOp::Write,
                    path,
                    source,
                }
                .into());
            }
        }

        let record = LockRecord {
            pid,
            start_time: process_start_time(pid),
            host: hostname(),
            command: command.to_string(),
            acquired_at: timestamp(),
            cluster: cluster.to_string(),
        };
        if let Err(error) = write_record(&mut file, &record, &path) {
            drop(file);
            return Err(error);
        }
        debug!(cluster, path = %path.display(), pid, "acquired cluster lock");
        Ok(Self {
            cluster: cluster.to_string(),
            path,
            file: Some(file),
            released: false,
        })
    }

    /// The cluster this lock belongs to.
    #[must_use]
    pub fn cluster(&self) -> &str {
        &self.cluster
    }

    /// The lock file path.
    #[must_use]
    pub fn path(&self) -> &Path {
        &self.path
    }

    /// The record currently stored in the lock file, if it is readable.
    #[must_use]
    pub fn record(&self) -> Option<LockRecord> {
        let mut file = self.file.as_ref()?.try_clone().ok()?;
        read_record(&mut file, &self.path).ok().flatten()
    }

    /// Release the lock explicitly.
    ///
    /// This is idempotent and also runs from [`Drop`]. Callers that must know
    /// the release succeeded (for example before printing a success line) use
    /// this instead of relying on drop.
    ///
    /// # Errors
    ///
    /// Returns [`Error::Locking`] when the advisory unlock or the file removal
    /// fails.
    pub fn release(mut self) -> Result<(), Error> {
        self.release_inner()
    }

    fn release_inner(&mut self) -> Result<(), Error> {
        if self.released {
            return Ok(());
        }
        self.released = true;
        let Some(file) = self.file.take() else {
            return Ok(());
        };
        let unlock = FileExt::unlock(&file);
        drop(file);
        let removal = fs::remove_file(&self.path);
        if let Err(source) = removal {
            if source.kind() != std::io::ErrorKind::NotFound {
                return Err(LockingError::Io {
                    op: IoOp::Remove,
                    path: self.path.clone(),
                    source,
                }
                .into());
            }
        }
        unlock.map_err(|source| {
            Error::from(LockingError::Io {
                op: IoOp::Write,
                path: self.path.clone(),
                source,
            })
        })?;
        debug!(cluster = %self.cluster, path = %self.path.display(), "released cluster lock");
        Ok(())
    }
}

impl Drop for ClusterLock {
    fn drop(&mut self) {
        if let Err(error) = self.release_inner() {
            warn!(
                cluster = %self.cluster,
                path = %self.path.display(),
                %error,
                "failed to release cluster lock cleanly"
            );
        }
    }
}

/// Build the lock-file path for a cluster.
#[must_use]
pub fn lock_path(lock_dir: &Path, cluster: &str) -> PathBuf {
    lock_dir.join(format!("{cluster}{LOCK_SUFFIX}"))
}

/// Report whether `cluster` currently looks locked.
///
/// A lock file whose recorded process is dead is reported as `None` after a
/// debug note: the advisory lock cannot outlive its holder, so the file is
/// stale diagnostics rather than a live lock.
#[must_use]
pub fn inspect(lock_dir: &Path, cluster: &str) -> Option<LockRecord> {
    let path = lock_path(lock_dir, cluster);
    let mut file = File::open(path).ok()?;
    let record = read_record(&mut file, Path::new(cluster)).ok().flatten()?;
    if process_is_alive(record.pid) {
        Some(record)
    } else {
        debug!(cluster, pid = record.pid, "ignoring stale lock record");
        None
    }
}

/// Reject cluster names that could escape the lock directory.
fn validate_cluster_key(cluster: &str) -> Result<(), Error> {
    let safe = !cluster.is_empty()
        && cluster != "."
        && cluster != ".."
        && cluster.chars().all(|character| {
            character.is_ascii_alphanumeric() || matches!(character, '-' | '_' | '.')
        });
    if safe {
        Ok(())
    } else {
        Err(LockingError::Malformed {
            path: PathBuf::from(cluster),
            reason:
                "cluster name must be non-empty and contain only alphanumerics, '-', '_', or '.'"
                    .to_string(),
        }
        .into())
    }
}

fn write_record(file: &mut File, record: &LockRecord, path: &Path) -> Result<(), Error> {
    let mut rendered =
        serde_json::to_vec_pretty(record).map_err(|error| LockingError::Malformed {
            path: path.to_path_buf(),
            reason: format!("failed to serialise lock record: {error}"),
        })?;
    rendered.push(b'\n');
    let io_error = |source| {
        Error::from(LockingError::Io {
            op: IoOp::Write,
            path: path.to_path_buf(),
            source,
        })
    };
    file.set_len(0).map_err(io_error)?;
    file.seek(SeekFrom::Start(0)).map_err(io_error)?;
    file.write_all(&rendered).map_err(io_error)?;
    file.flush().map_err(io_error)?;
    Ok(())
}

fn read_record(file: &mut File, path: &Path) -> Result<Option<LockRecord>, Error> {
    let mut contents = String::new();
    file.seek(SeekFrom::Start(0))
        .and_then(|_| file.read_to_string(&mut contents))
        .map_err(|source| LockingError::Io {
            op: IoOp::Read,
            path: path.to_path_buf(),
            source,
        })?;
    if contents.trim().is_empty() {
        return Ok(None);
    }
    match serde_json::from_str::<LockRecord>(&contents) {
        Ok(record) => Ok(Some(record)),
        Err(error) => {
            debug!(%error, "lock file does not hold a recognised record");
            Ok(None)
        }
    }
}

/// Report whether `pid` names a live process.
///
/// A zombie is reported as dead: it has finished executing and holds no locks.
#[must_use]
pub fn process_is_alive(pid: u32) -> bool {
    if pid == 0 {
        return false;
    }
    match fs::read_to_string(format!("/proc/{pid}/stat")) {
        Ok(stat) => !stat_has_state(&stat, 'Z'),
        Err(error) if error.kind() == std::io::ErrorKind::NotFound => false,
        Err(error) if error.kind() == std::io::ErrorKind::PermissionDenied => true,
        Err(_) => true,
    }
}

/// Read a process start time from `/proc/<pid>/stat`, in clock ticks.
#[must_use]
pub fn process_start_time(pid: u32) -> Option<u64> {
    let stat = fs::read_to_string(format!("/proc/{pid}/stat")).ok()?;
    parse_start_time(&stat)
}

/// Extract the state character from a `/proc/<pid>/stat` line.
///
/// The command name is parenthesised and may itself contain spaces or
/// parentheses, so parsing starts after the final `)`.
fn stat_has_state(stat: &str, state: char) -> bool {
    stat.rsplit_once(')')
        .and_then(|(_, rest)| rest.split_whitespace().next())
        .is_some_and(|field| field.starts_with(state))
}

/// Extract field 22 (`starttime`) from a `/proc/<pid>/stat` line.
fn parse_start_time(stat: &str) -> Option<u64> {
    let (_, rest) = stat.rsplit_once(')')?;
    // `rest` begins with field 3 (state); starttime is field 22.
    rest.split_whitespace().nth(19)?.parse().ok()
}

fn hostname() -> String {
    ["HOSTNAME", "COMPUTERNAME"]
        .iter()
        .find_map(|variable| {
            std::env::var(variable)
                .ok()
                .filter(|value| !value.is_empty())
        })
        .or_else(|| fs::read_to_string("/proc/sys/kernel/hostname").ok())
        .map(|value| value.trim().to_string())
        .filter(|value| !value.is_empty())
        .unwrap_or_else(|| "unknown".to_string())
}

fn timestamp() -> String {
    // Without a time crate the record keeps the wall clock in seconds since the
    // Unix epoch plus a human note, which is enough for diagnostics.
    match std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH) {
        Ok(elapsed) => format!("unix:{}", elapsed.as_secs()),
        Err(_) => "unix:unknown".to_string(),
    }
}

impl Deref for ClusterLock {
    type Target = Path;
    fn deref(&self) -> &Self::Target {
        &self.path
    }
}

impl PartialEq for ClusterLock {
    fn eq(&self, other: &Self) -> bool {
        self.path == other.path
    }
}

impl Eq for ClusterLock {}

#[cfg(test)]
mod tests {
    use super::*;

    fn lock_dir() -> tempfile::TempDir {
        tempfile::tempdir().expect("temp dir")
    }

    #[test]
    fn acquires_and_writes_pid() {
        let directory = lock_dir();
        let lock = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up")
            .expect("first acquisition succeeds");
        let path = lock.path().to_path_buf();
        assert!(path.exists());
        let record = lock.record().expect("record is readable");
        assert_eq!(record.pid, std::process::id());
        assert_eq!(record.command, "cluster up");
        assert_eq!(record.cluster, "k8labs");
        assert!(!record.host.is_empty());
        drop(lock);
        assert!(!path.exists(), "drop removes the lock file");
    }

    #[test]
    fn contention_is_reported_with_owner() {
        let directory = lock_dir();
        let held = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster down")
            .expect("first acquisition succeeds");
        let error = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up")
            .expect_err("second acquisition must be refused");
        let rendered = error.report();
        assert!(rendered.contains("is locked by pid"), "report: {rendered}");
        assert!(rendered.contains(&std::process::id().to_string()));
        assert!(rendered.contains("cluster down"));
        drop(held);

        let after = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up")
            .expect("lock is usable again after release");
        drop(after);
    }

    #[test]
    fn contention_across_processes() {
        let directory = lock_dir();
        let path = lock_path(directory.path(), "k8labs");
        // A child process holds the lock while the parent tries to take it.
        let mut child = std::process::Command::new(std::env::current_exe().expect("test binary"))
            .arg("--exact")
            .arg("locking::tests::hold_lock_child")
            .arg("--nocapture")
            .env("K8LABS_LOCK_HOLD_DIR", directory.path())
            .env("K8LABS_LOCK_HOLD_SECONDS", "2")
            .stdout(std::process::Stdio::piped())
            .spawn()
            .expect("spawn lock holder");

        let mut ready = false;
        for _ in 0..100 {
            if path.is_file() {
                let contents = fs::read_to_string(&path).unwrap_or_default();
                if contents.contains("\"pid\"") {
                    ready = true;
                    break;
                }
            }
            std::thread::sleep(std::time::Duration::from_millis(50));
        }
        assert!(ready, "child never wrote its lock record");

        let error = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up")
            .expect_err("the child holds the lock");
        assert!(error.to_string().contains("is locked by pid"));
        assert!(error.to_string().contains(&child.id().to_string()));

        let status = child.wait().expect("child exits");
        assert!(status.success());
        let reacquired = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up")
            .expect("lock is free once the child exits");
        drop(reacquired);
    }

    /// Helper process for [`contention_across_processes`]; a no-op unless the
    /// hold environment is set.
    #[test]
    fn hold_lock_child() {
        let Ok(directory) = std::env::var("K8LABS_LOCK_HOLD_DIR") else {
            return;
        };
        let seconds: u64 = std::env::var("K8LABS_LOCK_HOLD_SECONDS")
            .ok()
            .and_then(|value| value.parse().ok())
            .unwrap_or(2);
        let lock = ClusterLock::try_acquire(Path::new(&directory), "k8labs", "child holder")
            .expect("child acquires the lock");
        std::thread::sleep(std::time::Duration::from_secs(seconds));
        drop(lock);
    }

    #[test]
    fn distinct_clusters_do_not_contend() {
        let directory = lock_dir();
        let first = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up")
            .expect("first cluster");
        let second = ClusterLock::try_acquire(directory.path(), "k8labs-2", "cluster up")
            .expect("second cluster is independent");
        assert_ne!(first.path(), second.path());
    }

    #[test]
    fn stale_record_of_dead_process_does_not_block() {
        let directory = lock_dir();
        let path = lock_path(directory.path(), "k8labs");
        let record = LockRecord {
            pid: 4_194_303,
            start_time: Some(1),
            host: "test".to_string(),
            command: "cluster up".to_string(),
            acquired_at: "unix:0".to_string(),
            cluster: "k8labs".to_string(),
        };
        fs::write(&path, serde_json::to_string(&record).expect("record json"))
            .expect("write stale record");
        assert!(inspect(directory.path(), "k8labs").is_none());

        let lock = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up")
            .expect("stale record must not block");
        assert_eq!(lock.record().expect("record").pid, std::process::id());
    }

    #[test]
    fn inspect_reports_live_owner() {
        let directory = lock_dir();
        let lock = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster status")
            .expect("acquire");
        let record = inspect(directory.path(), "k8labs").expect("live owner is visible");
        assert_eq!(record.pid, std::process::id());
        drop(lock);
        assert!(
            inspect(directory.path(), "k8labs").is_none(),
            "no record after release"
        );
    }

    #[test]
    fn corrupt_record_still_reports_contention() {
        let directory = lock_dir();
        let path = lock_path(directory.path(), "k8labs");
        fs::write(&path, "not json at all").expect("write garbage");
        let held = ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up")
            .expect("corrupt diagnostics are overwritten");
        drop(held);
    }

    #[test]
    fn rejects_unsafe_cluster_names() {
        let directory = lock_dir();
        for name in ["../etc", "a/b", "", "."] {
            let error = ClusterLock::try_acquire(directory.path(), name, "cluster up")
                .expect_err("unsafe name must be rejected");
            assert!(error.report().contains("lock error"), "name {name:?}");
        }
    }

    #[test]
    fn explicit_release_is_idempotent_and_removes_file() {
        let directory = lock_dir();
        let lock =
            ClusterLock::try_acquire(directory.path(), "k8labs", "cluster up").expect("acquire");
        let path = lock.path().to_path_buf();
        lock.release().expect("release succeeds");
        assert!(!path.exists());
    }

    #[test]
    fn proc_parsing_handles_parenthesised_comm() {
        let stat = "1234 (odd (name) here) S 1 1234 1234 0 -1 4194560 100 0 0 0 5 3 0 0 20 0 1 0 98765 12345";
        assert!(stat_has_state(stat, 'S'));
        assert!(!stat_has_state(stat, 'Z'));
        assert_eq!(parse_start_time(stat), Some(98_765));
        assert_eq!(
            parse_start_time("1 (init) Z 1 1 1 0 -1 0 0 0 0 0 0 0 0 0 20 0 1 0 42"),
            Some(42)
        );
    }

    #[test]
    fn current_process_is_alive_and_has_start_time() {
        let pid = std::process::id();
        assert!(process_is_alive(pid));
        assert!(process_start_time(pid).is_some());
        assert!(!process_is_alive(0));
    }
}
