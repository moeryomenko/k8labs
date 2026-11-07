//! Typed domain errors for the k8labs CLI.
//!
//! Every variant carries the context an operator needs to act on the failure:
//! the file that could not be read, the field that failed validation, or the
//! cluster whose lock is held. The CLI renders these through [`Error::report`],
//! which walks the source chain and prints one actionable block.

use std::fmt;
use std::io;
use std::path::{Path, PathBuf};

use thiserror::Error;

/// Top-level error for every fallible k8labs operation.
#[derive(Debug, Error)]
pub enum Error {
    /// Reading, parsing, or validating the declarative configuration.
    #[error("configuration error: {0}")]
    Config(#[from] ConfigError),

    /// Reading, parsing, or validating the immutable dependency lock.
    #[error("lock file error: {0}")]
    LockFile(#[from] LockFileError),

    /// Acquiring or inspecting a per-cluster advisory lock.
    #[error("lock error: {0}")]
    Locking(#[from] LockingError),

    /// Initializing or configuring the tracing subscriber.
    #[error("logging error: {0}")]
    Logging(#[from] LoggingError),

    /// Running an external tool: spawn, timeout, or non-zero exit.
    #[error("command error: {0}")]
    Exec(#[from] crate::exec::ExecError),

    /// Populating, verifying, or pruning the artifact cache.
    #[error("cache error: {0}")]
    Cache(String),

    /// Bringing the bridge, k8netd, or the HostAgent to the desired state.
    #[error("network error: {0}")]
    Network(String),

    /// Talking to or supervising the HostAgent service.
    #[error("agent error: {0}")]
    Agent(String),

    /// Creating, restoring, or deleting etcd snapshots.
    #[error("snapshot error: {0}")]
    Snapshot(String),

    /// Creating, restoring, or stopping the cluster lifecycle.
    #[error("cluster error: {0}")]
    Cluster(String),

    /// Validating CAPI manifests before they reach the management plane.
    #[error("validation error: {0}")]
    Validation(String),

    /// A general filesystem failure with the operation and path attached.
    #[error("failed to {} {path}", op.display())]
    Io {
        /// The operation that failed, for example `read`.
        op: IoOp,
        /// The path the operation targeted.
        path: PathBuf,
        /// The underlying operating-system error.
        #[source]
        source: io::Error,
    },

    /// A command that is declared in the CLI surface but not implemented yet.
    #[error("`{command}` is not implemented yet; it arrives in a later implementation phase")]
    NotImplemented {
        /// The dotted command path, for example `cluster up`.
        command: String,
    },
}

impl Error {
    /// Build a filesystem error that names both the operation and the path.
    pub fn io(op: IoOp, path: impl Into<PathBuf>, source: io::Error) -> Self {
        Self::Io {
            op,
            path: path.into(),
            source,
        }
    }

    /// Build a configuration error for a file that could not be read.
    pub fn config_io(op: IoOp, path: &Path, source: io::Error) -> Self {
        Self::Config(ConfigError::Io {
            op,
            path: path.to_path_buf(),
            source,
        })
    }

    /// Build the error returned for a declared but unimplemented command.
    pub fn not_implemented(command: impl Into<String>) -> Self {
        Self::NotImplemented {
            command: command.into(),
        }
    }

    /// Render the full error chain as one operator-facing report.
    ///
    /// The first line is the top-level message; each cause follows on its own
    /// indented line. Validation problems are listed individually, so a
    /// misconfigured field is visible without a backtrace.
    pub fn report(&self) -> String {
        let mut rendered = self.to_string();
        match self {
            // Config and lock failures are leaf reports: their problems are the
            // detail, and their own message only repeats the path.
            Self::Config(inner) => {
                append_problems(&mut rendered, inner.problems());
                return rendered;
            }
            Self::LockFile(inner) => {
                append_problems(&mut rendered, inner.problems());
                return rendered;
            }
            _ => {}
        }
        let mut source = std::error::Error::source(self);
        while let Some(cause) = source {
            rendered.push_str("\n  caused by: ");
            rendered.push_str(&cause.to_string());
            source = cause.source();
        }
        rendered
    }
}

fn append_problems(rendered: &mut String, problems: &[String]) {
    for problem in problems {
        rendered.push_str("\n  - ");
        rendered.push_str(problem);
    }
}

fn rendered_problems(problems: &[String]) -> String {
    let mut rendered = String::new();
    append_problems(&mut rendered, problems);
    rendered
}

/// The filesystem operation that failed.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum IoOp {
    /// Opening a file for reading.
    Read,
    /// Writing or creating a file.
    Write,
    /// Creating a directory.
    CreateDir,
    /// Removing a file.
    Remove,
}

impl IoOp {
    /// Lower-case verb used in error messages.
    pub fn display(self) -> &'static str {
        match self {
            Self::Read => "read",
            Self::Write => "write",
            Self::CreateDir => "create directory",
            Self::Remove => "remove",
        }
    }
}

impl fmt::Display for IoOp {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        formatter.write_str(self.display())
    }
}

/// Errors raised while loading `k8labs.yaml`.
#[derive(Debug, Error)]
pub enum ConfigError {
    /// The configuration file could not be read from disk.
    #[error("failed to {} {path}", op.display())]
    Io {
        /// The failing operation.
        op: IoOp,
        /// The configuration path.
        path: PathBuf,
        /// The operating-system error.
        #[source]
        source: io::Error,
    },

    /// The file is not valid YAML, or a field has the wrong YAML type.
    #[error("failed to parse {path}")]
    Yaml {
        /// The configuration path.
        path: PathBuf,
        /// The YAML parser error.
        #[source]
        source: serde_yaml::Error,
    },

    /// The file parsed but its contents violate the schema contract.
    #[error("invalid {path}")]
    Invalid {
        /// The configuration path.
        path: PathBuf,
        /// A list of human-readable validation failures.
        problems: Vec<String>,
    },

    /// A field is missing or has the wrong shape, as reported by serde.
    #[error("invalid {path}")]
    Schema {
        /// The configuration path.
        path: PathBuf,
        /// The serde error naming the offending field.
        #[source]
        source: serde_yaml::Error,
    },

    /// A required top-level key is absent.
    #[error("invalid {path}")]
    MissingField {
        /// The configuration path.
        path: PathBuf,
        /// The missing key, for example `schema_version`.
        field: String,
    },
}

impl ConfigError {
    /// Build an invalid-configuration error from a list of problems.
    pub fn invalid(path: &Path, problems: Vec<String>) -> Self {
        Self::Invalid {
            path: path.to_path_buf(),
            problems,
        }
    }

    /// The individual problems, empty when the failure is not a validation
    /// failure.
    pub fn problems(&self) -> &[String] {
        match self {
            Self::Invalid { problems, .. } => problems,
            _ => &[],
        }
    }

    /// Render this error and its source chain, listing every problem.
    #[must_use]
    pub fn report(&self) -> String {
        let message = match self {
            Self::MissingField { field, .. } => format!("missing required key `{field}`"),
            other => other.to_string(),
        };
        let mut rendered = message + &rendered_problems(self.problems());
        if let Some(source) = std::error::Error::source(self) {
            rendered.push_str("\n  caused by: ");
            rendered.push_str(&source.to_string());
        }
        rendered
    }
}

/// Errors raised while loading `versions.lock.yaml`.
#[derive(Debug, Error)]
pub enum LockFileError {
    /// The lock file could not be read from disk.
    #[error("failed to {} {path}", op.display())]
    Io {
        /// The failing operation.
        op: IoOp,
        /// The lock-file path.
        path: PathBuf,
        /// The operating-system error.
        #[source]
        source: io::Error,
    },

    /// The file is not valid YAML, or a field has the wrong YAML type.
    #[error("failed to parse {path}")]
    Yaml {
        /// The lock-file path.
        path: PathBuf,
        /// The YAML parser error.
        #[source]
        source: serde_yaml::Error,
    },

    /// The file parsed but its contents violate the schema contract.
    #[error("invalid {path}")]
    Invalid {
        /// The lock-file path.
        path: PathBuf,
        /// A list of human-readable validation failures.
        problems: Vec<String>,
    },

    /// A required section or field is missing, as reported by serde.
    #[error("invalid {path}")]
    Schema {
        /// The lock-file path.
        path: PathBuf,
        /// The serde error naming the offending field.
        #[source]
        source: serde_yaml::Error,
    },
}

impl LockFileError {
    /// Build an invalid-lock error from a list of problems.
    pub fn invalid(path: &Path, problems: Vec<String>) -> Self {
        Self::Invalid {
            path: path.to_path_buf(),
            problems,
        }
    }

    /// The individual problems, empty when the failure is not a validation
    /// failure.
    pub fn problems(&self) -> &[String] {
        match self {
            Self::Invalid { problems, .. } => problems,
            _ => &[],
        }
    }

    /// Render this error and its source chain, listing every problem.
    #[must_use]
    pub fn report(&self) -> String {
        let mut rendered = self.to_string() + &rendered_problems(self.problems());
        if let Some(source) = std::error::Error::source(self) {
            rendered.push_str("\n  caused by: ");
            rendered.push_str(&source.to_string());
        }
        rendered
    }
}

/// Errors raised by the per-cluster advisory lock.
#[derive(Debug, Error)]
pub enum LockingError {
    /// Another live process holds the lock.
    #[error(
        "cluster `{cluster}` is locked by pid {pid} ({command}); \
         wait for that operation to finish or remove {path} if the process is gone"
    )]
    Contended {
        /// The cluster name.
        cluster: String,
        /// The owning process id recorded in the lock file.
        pid: u32,
        /// The command recorded in the lock file, when known.
        command: String,
        /// The lock-file path.
        path: PathBuf,
    },

    /// The lock file could not be created, opened, or written.
    #[error("failed to {} {path}", op.display())]
    Io {
        /// The failing operation.
        op: IoOp,
        /// The lock-file path.
        path: PathBuf,
        /// The operating-system error.
        #[source]
        source: io::Error,
    },

    /// The lock file holds data this build cannot interpret.
    #[error("unreadable lock file {path}: {reason}")]
    Malformed {
        /// The lock-file path.
        path: PathBuf,
        /// Why the contents were rejected.
        reason: String,
    },
}

/// Errors raised while initializing structured logging.
#[derive(Debug, Error)]
pub enum LoggingError {
    /// The `RUST_LOG`-style filter expression could not be parsed.
    #[error("invalid log filter {filter:?}: {reason}")]
    InvalidFilter {
        /// The rejected filter expression.
        filter: String,
        /// The parser's complaint.
        reason: String,
    },
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn io_error_names_operation_and_path() {
        let error = Error::io(
            IoOp::Read,
            "/tmp/k8labs.yaml",
            io::Error::new(io::ErrorKind::NotFound, "no such file"),
        );
        assert_eq!(error.to_string(), "failed to read /tmp/k8labs.yaml");
        assert_eq!(
            error.report(),
            "failed to read /tmp/k8labs.yaml\n  caused by: no such file"
        );
    }

    #[test]
    fn not_implemented_names_the_command() {
        let error = Error::not_implemented("cluster up");
        assert_eq!(
            error.to_string(),
            "`cluster up` is not implemented yet; it arrives in a later implementation phase"
        );
    }

    #[test]
    fn config_error_chain_is_reported() {
        let error = Error::from(ConfigError::invalid(
            Path::new("k8labs.yaml"),
            vec!["schema_version must be 1".to_string()],
        ));
        assert!(error
            .report()
            .contains("configuration error: invalid k8labs.yaml"));
    }

    #[test]
    fn logging_error_is_typed() {
        let error = Error::from(LoggingError::InvalidFilter {
            filter: "k8labs=notalevel".to_string(),
            reason: "invalid level".to_string(),
        });
        assert!(error.report().contains("invalid log filter"));
    }
}
