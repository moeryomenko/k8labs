//! Run the external tools a snapshot needs: synchronous adapters over
//! [`crate::exec`].
//!
//! [`crate::exec`] is asynchronous because `cache populate` downloads in
//! parallel; snapshot work is a short, strictly ordered sequence, so it runs on
//! a current-thread runtime created per invocation. Builder specs from
//! [`crate::exec::builders`] render the argument vectors, and the adapters here
//! only supply the program and the options.

use std::ffi::OsString;
use std::path::Path;
use std::time::Duration;

use crate::exec::{execute_with_retry, CommandSpec, ExecError, ExecOptions, RetryOn, RetryPolicy};
use crate::Error;

/// Retry policy for the read-only commands a snapshot runs.
///
/// `snapshot save` and `kubectl get` are safe to repeat; the default policy
/// retries everything except a missing binary, with two attempts so an
/// unreachable apiserver fails in a predictable time.
pub const SNAPSHOT_RETRY: RetryPolicy = RetryPolicy {
    attempts: 2,
    initial_backoff: Duration::from_millis(200),
    max_backoff: Duration::from_secs(2),
    retry_on: RetryOn::Transient,
};

/// Run `spec` to completion on a fresh current-thread runtime.
///
/// A caller that is not already on a runtime gets a new one. A caller that is
/// on one (the CLI dispatches `cluster down` from `run_async`) must not nest:
/// nesting panics with "cannot start a runtime from within a runtime", and
/// `Handle::current().block_on` panics too because it drives the same worker.
/// Such a caller runs the command on a dedicated asynchronous thread instead,
/// so neither the runtime nor the caller's thread is blocked by tokio.
///
/// # Errors
///
/// Returns [`Error::Exec`] when the tool is missing, times out, or exits
/// non-zero.
pub fn run(
    program: &Path,
    args: &[OsString],
    options: &ExecOptions,
    secrets: &[String],
) -> Result<String, Error> {
    let spec = CommandSpec::new(program.as_os_str().to_owned(), args.iter().cloned());
    let mut options = options.clone().into_spec(spec.clone());
    for secret in secrets {
        if !secret.is_empty() && !options.secrets.contains(secret) {
            options.secrets.push(secret.clone());
        }
    }
    let runtime = tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
        .map_err(|error| {
            Error::Exec(ExecError::Spawn {
                program: program.display().to_string(),
                reason: format!("cannot start the async runtime: {error}"),
            })
        })?;
    let run = move || runtime.block_on(execute_with_retry(&spec, &options, &SNAPSHOT_RETRY));

    // Tokio cannot run two runtimes on the same thread: a caller already on a
    // runtime (the CLI dispatches `cluster down` from `run_async`) gets the
    // command run on its own thread, where a current-thread runtime is legal.
    // A caller outside any runtime runs it here.
    if tokio::runtime::Handle::try_current().is_ok() {
        std::thread::scope(|scope| scope.spawn(run).join())
    } else {
        Ok(run())
    }
    // The result travels as `Result<Result<String, Error>, ()>`: the outer
    // error is a panicked worker thread, which carries no frozen error. It is
    // mapped before `?` so nothing that holds a process handle is dropped
    // while it may still be shared with another thread.
    .map_err(|_| Error::Snapshot("the command worker thread panicked".to_string()))?
    .map(|result| result.stdout)
    .map_err(Error::from)
}

/// Run `spec` to completion without capturing its standard output.
///
/// `podman cp` writes the copied bytes to its stdout. The shared runner
/// captures stdout as text and redacts every registered secret from it, which
/// is wrong for binary data and costs memory proportional to the product of
/// the secret and payload sizes. A copy therefore runs through
/// `sh -c '<the same command> >/dev/null'`, so the bytes never reach the
/// runner; the exit status and the diagnostic on standard error are still
/// checked.
///
/// # Errors
///
/// Returns the runner's error when the tool is missing, times out, or exits
/// non-zero.
pub fn run_discarding_stdout(
    runner: &dyn super::create::CommandRunner,
    spec: &CommandSpec,
    options: &ExecOptions,
) -> Result<(), Error> {
    let mut line = shell_line(Path::new(&spec.program), &spec.args);
    line.push_str(" >/dev/null");
    let redirected = CommandSpec::new(
        "sh",
        [
            std::ffi::OsString::from("-c"),
            std::ffi::OsString::from(line),
        ],
    );
    runner.run(&redirected, options).map(|_| ())
}

/// Quote `program` and `args` so `sh -c` runs exactly them.
fn shell_line(program: &Path, args: &[OsString]) -> String {
    let mut line = String::new();
    for argument in
        std::iter::once(program.as_os_str()).chain(args.iter().map(|arg| arg.as_os_str()))
    {
        if !line.is_empty() {
            line.push(' ');
        }
        line.push_str(&super::etcd::shell_quote(&argument.to_string_lossy()));
    }
    line
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn run_captures_standard_output() {
        let stdout = run(
            Path::new("echo"),
            &[OsString::from("hello")],
            &ExecOptions::new(),
            &[],
        )
        .expect("echo runs");
        assert_eq!(stdout.trim(), "hello");
    }

    #[test]
    fn run_reports_a_non_zero_exit() {
        let error = run(Path::new("false"), &[], &ExecOptions::new(), &[])
            .expect_err("false exits non-zero");
        assert!(matches!(error, Error::Exec(ExecError::Exit { .. })));
    }

    #[test]
    fn run_reports_a_missing_program() {
        let error = run(
            Path::new("k8labs-no-such-tool"),
            &[],
            &ExecOptions::new(),
            &[],
        )
        .expect_err("missing program");
        assert!(matches!(error, Error::Exec(ExecError::Spawn { .. })));
    }

    #[test]
    fn discarding_stdout_redirects_through_the_runner() {
        use std::sync::Mutex;

        struct Capture {
            seen: Mutex<Vec<Vec<String>>>,
        }
        impl crate::snapshot::create::CommandRunner for Capture {
            fn run(&self, spec: &CommandSpec, _options: &ExecOptions) -> Result<String, Error> {
                self.seen.lock().expect("lock").push(spec.argv());
                Ok(String::new())
            }

            fn copy_reflink(
                &self,
                _source: &Path,
                _destination: &Path,
            ) -> Result<super::super::CopyMode, Error> {
                Ok(super::super::CopyMode::Full)
            }
        }
        let capture = Capture {
            seen: Mutex::new(Vec::new()),
        };
        let spec = CommandSpec::new(
            "podman",
            [
                OsString::from("cp"),
                OsString::from("node:/tmp/a b.tar"),
                OsString::from("/tmp/target"),
            ],
        );
        run_discarding_stdout(&capture, &spec, &ExecOptions::new()).expect("runs");
        let seen = capture.seen.lock().expect("lock");
        assert_eq!(
            seen[0],
            vec![
                "sh",
                "-c",
                "podman cp 'node:/tmp/a b.tar' /tmp/target >/dev/null",
            ]
        );
    }

    #[test]
    fn discarding_stdout_reports_failure() {
        let runner = crate::snapshot::create::SystemRunner::new();
        let spec = CommandSpec::new("false", Vec::<OsString>::new());
        let error = run_discarding_stdout(&runner, &spec, &ExecOptions::new())
            .expect_err("false exits non-zero");
        assert!(matches!(error, Error::Exec(ExecError::Exit { .. })));
    }

    #[test]
    fn discarding_stdout_quotes_every_argument() {
        let line = shell_line(
            Path::new("podman"),
            &[
                OsString::from("cp"),
                OsString::from("node:/tmp/a b.tar"),
                OsString::from("/tmp/target"),
            ],
        );
        assert_eq!(line, "podman cp 'node:/tmp/a b.tar' /tmp/target");
    }

    #[test]
    fn run_inside_a_runtime_does_not_panic() {
        let runtime = tokio::runtime::Builder::new_current_thread()
            .enable_all()
            .build()
            .expect("runtime");
        let stdout = runtime.block_on(async {
            run(
                Path::new("echo"),
                &[OsString::from("nested")],
                &ExecOptions::new(),
                &[],
            )
            .expect("echo runs from inside a runtime")
        });
        assert_eq!(stdout.trim(), "nested");
    }
}
