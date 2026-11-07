//! Structured execution of external tools.
//!
//! Every host mutation the CLI performs goes through a builder in
//! [`builders`], which renders an exact argument vector. The renderers are pure
//! functions (`args()`), so the command line a phase would run is unit-testable
//! without the tool being installed. [`execute`] then runs a rendered
//! [`CommandSpec`] with:
//!
//! - **separate capture** of stdout and stderr, so a caller can feed one
//!   command's stdout into the next command's stdin;
//! - a **timeout** that kills the process group, so a shell wrapper cannot
//!   leave children behind;
//! - **environment injection** on top of the inherited environment;
//! - **stdin** supplied from a string or from a previous invocation's stdout;
//! - **secret redaction** applied to the debug log line and to the message of
//!   every error the module produces, including captured stderr.
//!
//! Failure is always typed: a missing binary, an I/O error, a timeout, and a
//! non-zero exit are distinct [`ExecError`] variants, and the last one keeps
//! the exit code so callers can match on it instead of parsing text.
//!
//! ```no_run
//! use k8labs_core::exec::{execute, ExecOptions};
//!
//! # async fn example() -> Result<(), k8labs_core::Error> {
//! let result = execute("echo", ["hello"], &ExecOptions::new()).await?;
//! assert_eq!(result.stdout.trim(), "hello");
//! # Ok(())
//! # }
//! ```

pub mod builders;

#[cfg(test)]
mod tests;

use std::collections::BTreeMap;
use std::ffi::{OsStr, OsString};
use std::path::Path;
use std::process::{Output, Stdio};
use std::sync::atomic::{AtomicU32, Ordering};
use std::time::{Duration, Instant};

use thiserror::Error;
use tokio::process::Command;
use tracing::{debug, warn};

/// Placeholder that replaces a redacted secret in logs and error messages.
pub const REDACTED: &str = "<redacted>";

/// File name every invocation appends its stderr to, under `K8LABS_LOG_DIR`.
///
/// A process killed by the deadline has its `wait_with_output` cancelled, so
/// tokio may discard the bytes it had already buffered. Recording stderr in a
/// file lets the timeout error still report what the tool printed, and
/// guarantees that stream can never be smuggled into a status line.
pub const STDERR_LOG: &str = "stderr.log";

/// Counter making each invocation's stderr log file unique within a process.
static INVOCATIONS: AtomicU32 = AtomicU32::new(0);

/// Program used to run a [`CommandSpec`]. Defaults to direct execution.
pub const SHELL: &str = "/bin/sh";

/// Prefix prepended to the command line when it runs under [`SHELL`].
///
/// `exec` keeps the process identity the caller waits for, which lets the
/// timeout kill land on the tool instead of on a wrapper.
pub const SHELL_LAUNCH: &str = "-c 'exec \"$@\"' k8labs";

/// A fully rendered command: the program, its arguments, and the secrets that
/// must never be logged.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub struct CommandSpec {
    /// The executable to run.
    pub program: OsString,
    /// The arguments, in the order they are passed.
    pub args: Vec<OsString>,
    /// Values that must be redacted from logs and error messages.
    pub secrets: Vec<String>,
}

impl CommandSpec {
    /// Build a spec from a program and its arguments.
    #[must_use]
    pub fn new(program: impl Into<OsString>, args: impl IntoIterator<Item = OsString>) -> Self {
        Self {
            program: program.into(),
            args: args.into_iter().collect(),
            secrets: Vec::new(),
        }
    }

    /// Register additional values that must be redacted.
    #[must_use]
    pub fn with_secrets(mut self, secrets: impl IntoIterator<Item = String>) -> Self {
        for secret in secrets {
            self.add_secret(secret);
        }
        self
    }

    /// Register one value that must be redacted; empty values are ignored.
    pub fn add_secret(&mut self, secret: impl Into<String>) {
        let secret = secret.into();
        if !secret.is_empty() && !self.secrets.contains(&secret) {
            self.secrets.push(secret);
        }
    }

    /// The program followed by every argument, as displayable strings.
    #[must_use]
    pub fn argv(&self) -> Vec<String> {
        std::iter::once(self.program.clone())
            .chain(self.args.iter().cloned())
            .map(|value| value.to_string_lossy().into_owned())
            .collect()
    }

    /// Shell-quoted command line with every registered secret redacted.
    #[must_use]
    pub fn redacted(&self) -> String {
        redact_str(&self.command_line(), &self.secrets)
    }

    /// The rendered command line, without redaction.
    ///
    /// Only use this when the spec has no secrets.
    #[must_use]
    pub fn command_line(&self) -> String {
        render_owned(&self.argv())
    }
}

/// How an invocation's standard input is supplied.
#[derive(Debug, Clone, PartialEq, Eq, Default)]
pub enum Stdin {
    /// Attached to the parent's (empty) standard input.
    #[default]
    Null,
    /// Written to the child, then closed.
    Text(String),
    /// Read from a file and fed to the child.
    File(std::path::PathBuf),
}

impl Stdin {
    /// Whether stdin carries data the child can read.
    #[must_use]
    pub fn is_supplied(&self) -> bool {
        !matches!(self, Self::Null)
    }
}

/// One completed invocation.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ExecResult {
    /// The program that ran.
    pub program: OsString,
    /// The arguments it ran with.
    pub args: Vec<OsString>,
    /// Captured standard output.
    pub stdout: String,
    /// Captured standard error.
    pub stderr: String,
    /// Exit status, or `None` when a signal terminated the process.
    pub code: Option<i32>,
    /// Wall-clock time from spawn to reap.
    pub elapsed: Duration,
}

impl ExecResult {
    /// The invocation succeeded, i.e. it exited with status zero.
    #[must_use]
    pub fn success(&self) -> bool {
        self.code == Some(0)
    }

    /// Standard output with trailing whitespace removed.
    #[must_use]
    pub fn stdout_trimmed(&self) -> &str {
        self.stdout.trim_end()
    }

    /// Standard error with trailing whitespace removed.
    #[must_use]
    pub fn stderr_trimmed(&self) -> &str {
        self.stderr.trim_end()
    }

    /// The captured streams, standard output first, for error reporting.
    #[must_use]
    pub fn captured(&self) -> String {
        let mut captured = String::new();
        for (name, stream) in [("stdout", &self.stdout), ("stderr", &self.stderr)] {
            let trimmed = stream.trim();
            if !trimmed.is_empty() {
                captured.push_str(&format!("\n  {name}:\n"));
                for line in trimmed.lines() {
                    captured.push_str("    ");
                    captured.push_str(line);
                    captured.push('\n');
                }
            }
        }
        captured
    }
}

/// Per-invocation knobs: deadline, environment, stdin, and redaction.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct ExecOptions {
    /// Kill the invocation when it runs longer than this.
    pub timeout: Option<Duration>,
    /// Variables set on top of the inherited environment.
    pub env: BTreeMap<OsString, OsString>,
    /// Data written to the child's standard input.
    pub stdin: Stdin,
    /// Values redacted from logs and error messages.
    pub secrets: Vec<String>,
}

impl ExecOptions {
    /// Options with no deadline, no extra environment, and no stdin.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Kill the invocation after `timeout`.
    #[must_use]
    pub fn with_timeout(mut self, timeout: Duration) -> Self {
        self.timeout = Some(timeout);
        self
    }

    /// Set one environment variable for the child.
    #[must_use]
    pub fn with_env(mut self, key: impl Into<OsString>, value: impl Into<OsString>) -> Self {
        self.env.insert(key.into(), value.into());
        self
    }

    /// Write `text` to the child's standard input.
    #[must_use]
    pub fn with_stdin(mut self, text: impl Into<String>) -> Self {
        self.stdin = Stdin::Text(text.into());
        self
    }

    /// Feed the child standard input from a file.
    #[must_use]
    pub fn with_stdin_file(mut self, path: impl Into<std::path::PathBuf>) -> Self {
        self.stdin = Stdin::File(path.into());
        self
    }

    /// Register one value that must be redacted from logs and errors.
    #[must_use]
    pub fn with_secret(mut self, secret: impl Into<String>) -> Self {
        let secret = secret.into();
        if !secret.is_empty() && !self.secrets.contains(&secret) {
            self.secrets.push(secret);
        }
        self
    }

    /// Attach a spec to these options, merging its secrets.
    #[must_use]
    pub fn into_spec(self, spec: CommandSpec) -> Self {
        let mut merged = self;
        for secret in spec.secrets {
            if !merged.secrets.contains(&secret) {
                merged.secrets.push(secret);
            }
        }
        merged
    }

    /// Redact every registered secret from `text`.
    #[must_use]
    pub fn redact(&self, text: &str) -> String {
        redact_str(text, &self.secrets)
    }
}

/// Failure of one invocation.
#[derive(Debug, Error, Clone)]
pub enum ExecError {
    /// The program could not be spawned: not installed, not executable, or a
    /// stdin file that cannot be read.
    #[error("failed to run `{program}`: {reason}")]
    Spawn {
        /// The program that was requested.
        program: String,
        /// The underlying reason, rendered as text.
        reason: String,
    },

    /// The invocation exceeded its deadline and was killed.
    #[error("`{command}` timed out after {timeout_secs}s and was killed")]
    Timeout {
        /// The redacted command line.
        command: String,
        /// The deadline that expired, in seconds.
        timeout_secs: u64,
        /// How long the invocation actually ran.
        elapsed: Duration,
        /// Output captured before the kill.
        captured: String,
    },

    /// The invocation ran and exited non-zero, or was killed by a signal.
    #[error("`{command}` failed with {status}{captured}")]
    Exit {
        /// The redacted command line.
        command: String,
        /// `exit code 7` or `signal 9`.
        status: String,
        /// The preserved exit code, `None` when a signal terminated the run.
        code: Option<i32>,
        /// Standard output and standard error, redacted, each on its own block.
        captured: String,
    },

    /// Reading the child's output failed.
    #[error("failed to read output of `{command}`: {reason}")]
    Io {
        /// The redacted command line.
        command: String,
        /// The underlying reason, rendered as text.
        reason: String,
    },
}

impl ExecError {
    /// The exit code of the failed invocation, when it exited normally.
    #[must_use]
    pub fn exit_code(&self) -> Option<i32> {
        match self {
            Self::Exit { code, .. } => *code,
            Self::Spawn { .. } | Self::Timeout { .. } | Self::Io { .. } => None,
        }
    }

    /// Whether the failure may succeed when retried: a missing binary is
    /// permanent, a timeout or a non-zero exit may be transient.
    #[must_use]
    pub fn is_transient(&self) -> bool {
        !matches!(self, Self::Spawn { .. })
    }
}

/// Run a program with arguments and capture its output.
///
/// # Errors
///
/// Returns [`ExecError::Spawn`] when the program cannot start,
/// [`ExecError::Timeout`] when the deadline expires,
/// [`ExecError::Io`] when its output cannot be read, and
/// [`ExecError::Exit`] when it exits non-zero. Secrets are redacted from every
/// message the module produces.
pub async fn execute<I, S>(
    program: impl AsRef<OsStr>,
    args: I,
    options: &ExecOptions,
) -> Result<ExecResult, ExecError>
where
    I: IntoIterator<Item = S>,
    S: Into<OsString>,
{
    execute_spec(
        &CommandSpec::new(program.as_ref(), args.into_iter().map(Into::into)),
        options,
    )
    .await
}

/// Run an already rendered [`CommandSpec`].
///
/// # Errors
///
/// As [`execute`].
pub async fn execute_spec(
    spec: &CommandSpec,
    options: &ExecOptions,
) -> Result<ExecResult, ExecError> {
    let secrets = merged_secrets(spec, options);
    let program = spec.program.to_string_lossy().into_owned();
    let redacted = spec.redacted();

    let stdin = match &options.stdin {
        Stdin::Null => Stdio::null(),
        Stdin::Text(_) => Stdio::piped(),
        Stdin::File(path) => {
            Stdio::from(std::fs::File::open(path).map_err(|error| ExecError::Spawn {
                program: program.clone(),
                reason: format!("cannot read stdin file {}: {error}", path.display()),
            })?)
        }
    };

    let log_dir = options
        .env
        .get(&OsString::from("K8LABS_LOG_DIR"))
        .map(std::path::PathBuf::from);
    if let Some(directory) = &log_dir {
        std::fs::create_dir_all(directory).map_err(|error| ExecError::Spawn {
            program: program.clone(),
            reason: format!(
                "cannot create log directory {}: {error}",
                directory.display()
            ),
        })?;
    }

    let mut command = Command::new(&spec.program);
    command
        .args(&spec.args)
        .envs(options.env.iter())
        .stdin(stdin)
        .stdout(Stdio::piped());

    let mut log_file = None;
    let stderr = match &log_dir {
        Some(directory) => {
            let sequence = INVOCATIONS.fetch_add(1, Ordering::Relaxed);
            let path = directory.join(format!("{sequence}-{STDERR_LOG}"));
            let file = std::fs::File::create(&path).map_err(|error| ExecError::Spawn {
                program: program.clone(),
                reason: format!("cannot create {}: {error}", path.display()),
            })?;
            log_file = Some(path);
            Stdio::from(file)
        }
        None => Stdio::piped(),
    };
    command.stderr(stderr);
    configure_process_group(&mut command);

    debug!(command = %redacted, "running command");

    let started = Instant::now();
    let mut child = command.spawn().map_err(|error| ExecError::Spawn {
        program: program.clone(),
        reason: error.to_string(),
    })?;

    if let Stdin::Text(text) = &options.stdin {
        if let Some(mut sink) = child.stdin.take() {
            let bytes = text.clone().into_bytes();
            tokio::spawn(async move {
                use tokio::io::AsyncWriteExt;
                let _ = tokio::io::copy(&mut bytes.as_slice(), &mut sink).await;
                let _ = sink.shutdown().await;
            });
        }
    }

    let pid = child.id();
    let outcome = match options.timeout {
        None => child.wait_with_output().await.map(Completion::Finished),
        Some(limit) => {
            let mut waiting = Box::pin(child.wait_with_output());
            match tokio::time::timeout(limit, waiting.as_mut()).await {
                Ok(result) => result.map(Completion::Finished),
                Err(_) => {
                    kill_process_group(pid);
                    match waiting.await {
                        Ok(output) => Ok(Completion::TimedOut(output)),
                        Err(error) => Ok(Completion::TimedOut(Output {
                            status: std::process::ExitStatus::default(),
                            stdout: Vec::new(),
                            stderr: error.to_string().into_bytes(),
                        })),
                    }
                }
            }
        }
    }
    .map_err(|error| ExecError::Io {
        command: redacted.clone(),
        reason: error.to_string(),
    })?;

    let elapsed = started.elapsed();
    let (output, timed_out) = match outcome {
        Completion::Finished(output) => (output, false),
        Completion::TimedOut(output) => (output, true),
    };
    let recorded_stderr = match &log_file {
        Some(path) => std::fs::read(path).unwrap_or_default(),
        None => Vec::new(),
    };
    if timed_out {
        let limit = options.timeout.unwrap_or_default();
        warn!(command = %redacted, timeout = ?limit, elapsed = ?elapsed, "command timed out");
        let captured = captured_streams(&output, &recorded_stderr);
        return Err(ExecError::Timeout {
            command: redacted,
            timeout_secs: limit.as_secs(),
            elapsed,
            captured: redact_str(&captured, &secrets),
        });
    }

    let stdout = redact_str(&String::from_utf8_lossy(&output.stdout), &secrets);
    let stderr = redact_str(
        &String::from_utf8_lossy(if log_file.is_some() {
            &recorded_stderr
        } else {
            &output.stderr
        }),
        &secrets,
    );
    let result = ExecResult {
        program: spec.program.clone(),
        args: spec.args.clone(),
        stdout,
        stderr,
        code: output.status.code(),
        elapsed,
    };
    if result.success() {
        return Ok(result);
    }

    warn!(command = %redacted, status = ?result.code, elapsed = ?elapsed, "command failed");
    Err(ExecError::Exit {
        command: redacted,
        status: match result.code {
            Some(code) => format!("exit code {code}"),
            None => "a signal".to_string(),
        },
        code: result.code,
        captured: result.captured(),
    })
}

/// How an invocation ended.
enum Completion {
    /// The process exited on its own.
    Finished(Output),
    /// The deadline expired and the process group was killed.
    TimedOut(Output),
}

/// Send `SIGKILL` to the child's process group.
///
/// `libc::kill` rejects a negative pid, so the group is signalled through the
/// standard `kill(1)` utility: the child was started with
/// `process_group(0)`, making its pid the group id.
#[cfg(unix)]
fn kill_process_group(pid: Option<u32>) {
    if let Some(pid) = pid.and_then(|pid| i32::try_from(pid).ok()) {
        let _ = std::process::Command::new("kill")
            .args(["-KILL", "--", &format!("-{pid}")])
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .status();
    }
}

/// Non-Unix builds rely on tokio's `kill_on_drop` instead of a process group.
#[cfg(not(unix))]
fn kill_process_group(_pid: Option<u32>) {}

/// Render stdout and stderr as two indented blocks for an error message.
fn captured_streams(output: &Output, stderr: &[u8]) -> String {
    let mut captured = String::new();
    for (name, stream) in [("stdout", &output.stdout), ("stderr", &stderr.to_vec())] {
        let text = String::from_utf8_lossy(stream);
        let trimmed = text.trim();
        if !trimmed.is_empty() {
            captured.push_str(&format!("\n  {name}:\n"));
            for line in trimmed.lines() {
                captured.push_str("    ");
                captured.push_str(line);
                captured.push('\n');
            }
        }
    }
    captured
}

/// Configure the child so a timeout also kills anything it spawned.
#[cfg(unix)]
fn configure_process_group(command: &mut Command) {
    command.kill_on_drop(true);
    command.process_group(0);
}

/// Configure the child so it dies with its handle.
#[cfg(not(unix))]
fn configure_process_group(command: &mut Command) {
    command.kill_on_drop(true);
}

/// Union of the spec's and options' secrets, longest first so a value that
/// contains another is replaced before the shorter one.
fn merged_secrets(spec: &CommandSpec, options: &ExecOptions) -> Vec<String> {
    let mut secrets: Vec<String> = spec
        .secrets
        .iter()
        .chain(options.secrets.iter())
        .filter(|secret| !secret.is_empty())
        .cloned()
        .collect();
    secrets.sort_by_key(|secret| std::cmp::Reverse(secret.len()));
    secrets.dedup();
    secrets
}

/// Replace every occurrence of every secret in `text`.
#[must_use]
pub fn redact_str(text: &str, secrets: &[String]) -> String {
    let mut redacted = text.to_string();
    for secret in secrets {
        if !secret.is_empty() {
            redacted = redacted.replace(secret, REDACTED);
        }
    }
    redacted
}

/// Redact a command with a caller-supplied secret list.
///
/// This is the free-function form of [`CommandSpec::redacted`], for callers
/// that hold an argv and its secrets without a [`CommandSpec`].
#[must_use]
pub fn redact_command(argv: &[&str], secrets: &[String]) -> String {
    redact_str(&render_owned(&owned(argv)), secrets)
}

fn owned(argv: &[&str]) -> Vec<String> {
    argv.iter()
        .map(|argument| (*argument).to_string())
        .collect()
}

/// Shell-quote an argv into one command line.
#[must_use]
pub fn render_argv(argv: &[&str]) -> String {
    render_owned(&owned(argv))
}

/// Shell-quote owned arguments into one command line.
#[must_use]
pub fn render_owned(argv: &[String]) -> String {
    argv.iter()
        .map(|argument| shell_quote(argument))
        .collect::<Vec<_>>()
        .join(" ")
}

/// Quote one argument so a copy-pasted command line re-parses to the same argv.
#[must_use]
pub fn shell_quote(argument: &str) -> String {
    let safe = !argument.is_empty()
        && argument
            .bytes()
            .all(|byte| byte.is_ascii_alphanumeric() || b"_-./:=@%+".contains(&byte));
    if safe {
        return argument.to_string();
    }
    format!("'{}'", argument.replace('\'', r"'\''"))
}

/// How a retry decides whether to try again.
#[derive(Debug, Clone, Copy, PartialEq, Eq, Default)]
pub enum RetryOn {
    /// Retry every failure except a missing binary.
    #[default]
    Transient,
    /// Retry timeouts and spawn failures, but never a non-zero exit.
    Timeouts,
    /// Retry every failure.
    Any,
}

/// Retry policy with exponential backoff.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RetryPolicy {
    /// Total attempts, including the first; zero behaves like one.
    pub attempts: u32,
    /// Delay after the first failure; doubles after each further failure.
    pub initial_backoff: Duration,
    /// Ceiling for one delay.
    pub max_backoff: Duration,
    /// Which failures are worth another attempt.
    pub retry_on: RetryOn,
}

impl RetryPolicy {
    /// A policy with `attempts` tries and a 1s initial backoff capped at 30s.
    #[must_use]
    pub fn new(attempts: u32) -> Self {
        Self {
            attempts,
            initial_backoff: Duration::from_secs(1),
            max_backoff: Duration::from_secs(30),
            retry_on: RetryOn::Transient,
        }
    }

    /// Replace the exponential delay schedule.
    #[must_use]
    pub fn with_backoff(mut self, initial: Duration, max: Duration) -> Self {
        self.initial_backoff = initial;
        self.max_backoff = max;
        self
    }

    /// Choose which failures are retried.
    #[must_use]
    pub fn retry_on(mut self, retry_on: RetryOn) -> Self {
        self.retry_on = retry_on;
        self
    }

    /// Delay before attempt number `attempt` (1-based: the delay after the
    /// first failure is for `attempt == 2`).
    #[must_use]
    pub fn delay_for(&self, attempt: u32) -> Duration {
        let doublings = attempt.saturating_sub(2).min(16);
        self.initial_backoff
            .saturating_mul(1u32 << doublings)
            .min(self.max_backoff)
    }

    /// Whether `error` is retried under this policy.
    #[must_use]
    pub fn retries(&self, error: &ExecError) -> bool {
        match self.retry_on {
            RetryOn::Transient => error.is_transient(),
            RetryOn::Timeouts => {
                matches!(error, ExecError::Timeout { .. } | ExecError::Spawn { .. })
            }
            RetryOn::Any => true,
        }
    }
}

/// Run a spec, retrying transient failures with capped exponential backoff.
///
/// Each attempt re-renders nothing: the same [`CommandSpec`] is re-executed, so
/// callers must pass only idempotent commands (server-side apply, `set`,
/// `status`, snapshot reads).
///
/// # Errors
///
/// Returns the last [`ExecError`] once the policy is exhausted or the failure
/// is not retryable.
pub async fn execute_with_retry(
    spec: &CommandSpec,
    options: &ExecOptions,
    policy: &RetryPolicy,
) -> Result<ExecResult, ExecError> {
    let attempts = policy.attempts.max(1);
    let mut attempt = 1;
    loop {
        match execute_spec(spec, options).await {
            Ok(result) => return Ok(result),
            Err(error) if attempt >= attempts || !policy.retries(&error) => return Err(error),
            Err(error) => {
                let delay = policy.delay_for(attempt + 1);
                warn!(
                    command = %spec.redacted(),
                    attempt,
                    attempts,
                    delay_ms = delay.as_millis(),
                    error = %error,
                    "retrying command"
                );
                tokio::time::sleep(delay).await;
                attempt += 1;
            }
        }
    }
}

/// A recorded invocation, used by tests to assert on what would run.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct RecordedCommand {
    /// The program.
    pub program: String,
    /// Its arguments.
    pub args: Vec<String>,
    /// The redacted command line.
    pub redacted: String,
    /// Standard input supplied to the invocation, when any.
    pub stdin: Option<String>,
}

/// Collects invocations instead of running them.
///
/// This is the mock recorder: builders expose `record`, so a phase can assert
/// the exact sequence its workflow would run, including piped stdin, without
/// installing kubectl, podman, or kind.
#[derive(Debug, Clone, Default, PartialEq, Eq)]
pub struct MockRecorder {
    commands: Vec<RecordedCommand>,
}

impl MockRecorder {
    /// An empty recorder.
    #[must_use]
    pub fn new() -> Self {
        Self::default()
    }

    /// Record one invocation.
    pub fn record(&mut self, spec: &CommandSpec, options: &ExecOptions) {
        let stdin = match &options.stdin {
            Stdin::Null => None,
            Stdin::Text(text) => Some(text.clone()),
            Stdin::File(path) => Some(format!("<file {}>", path.display())),
        };
        self.commands.push(RecordedCommand {
            program: spec.program.to_string_lossy().into_owned(),
            args: spec
                .args
                .iter()
                .map(|arg| arg.to_string_lossy().into_owned())
                .collect(),
            redacted: spec.redacted(),
            stdin,
        });
    }

    /// The invocations recorded so far, in order.
    #[must_use]
    pub fn commands(&self) -> &[RecordedCommand] {
        &self.commands
    }

    /// Only the argument vectors, in order.
    #[must_use]
    pub fn argv(&self) -> Vec<Vec<String>> {
        self.commands
            .iter()
            .map(|command| command.args.clone())
            .collect()
    }

    /// Drop every recorded invocation.
    pub fn clear(&mut self) {
        self.commands.clear();
    }
}

/// Confirm the program for `spec` resolves through `PATH`.
///
/// # Errors
///
/// Returns [`ExecError::Spawn`] when no executable with that name is found.
pub fn ensure_program(spec: &CommandSpec) -> Result<(), ExecError> {
    resolve_program(&spec.program).map(|_| ())
}

/// Confirm the program for `spec` resolves through `PATH`.
///
/// # Errors
///
/// Returns [`ExecError::Spawn`] when no executable with that name is found.
pub fn resolve_program(program: &OsStr) -> Result<std::path::PathBuf, ExecError> {
    let path = Path::new(program);
    if path.components().count() > 1 {
        if path.is_file() {
            return Ok(path.to_path_buf());
        }
    } else if let Some(paths) = std::env::var_os("PATH") {
        for directory in std::env::split_paths(&paths) {
            let candidate = directory.join(program);
            if candidate.is_file() {
                return Ok(candidate);
            }
        }
    }
    Err(ExecError::Spawn {
        program: program.to_string_lossy().into_owned(),
        reason: "no such executable on PATH".to_string(),
    })
}
