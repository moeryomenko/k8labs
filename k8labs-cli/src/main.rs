//! `k8labs` command-line interface.
//!
//! Startup order is fixed so diagnostics are always available:
//!
//! 1. parse the arguments with clap;
//! 2. install the tracing subscriber from `--verbose`/`--quiet`/`--json`;
//! 3. install the shared progress reporter from the same flags;
//! 4. load and validate `k8labs.yaml` when the command needs it;
//! 5. dispatch the command on the async runtime, timing the whole run;
//! 6. print any error exactly once and exit non-zero.
//!
//! Progress is a separate channel from logging: bars and spinners go to stderr
//! in human mode, `--json` turns them into one JSON object per line on stdout,
//! and `--quiet` silences them completely so a machine consumer never sees a
//! carriage return in its stream.
//!
//! Exit codes: `0` success, `1` failure, `2` invalid command line (clap).

mod agent;
mod cache;
mod cli;
mod cluster;
mod dispatch;
mod image;
mod network;
mod progress;
mod snapshot;

use std::process::ExitCode;

use clap::Parser;
use k8labs_core::logging::{self, LoggingOptions};

fn main() -> ExitCode {
    let cli = cli::Cli::parse();
    let options = LoggingOptions::new(cli.quiet, cli.verbose, cli.json);

    match logging::init(options) {
        Ok(()) => {}
        Err(error) => {
            eprintln!("error: {}", error.report());
            return ExitCode::from(1);
        }
    }
    // The process-wide reporter is installed before anything runs, so a
    // subsystem that is handed no reporter of its own still respects the flags.
    let reporter = progress::install(cli.quiet, cli.json);
    let mut timer = progress::start(cli.command.leaf().path());

    let runtime = match tokio::runtime::Builder::new_current_thread()
        .enable_all()
        .build()
    {
        Ok(runtime) => runtime,
        Err(error) => {
            eprintln!("error: failed to start the async runtime: {error}");
            return ExitCode::from(1);
        }
    };
    let outcome = runtime.block_on(dispatch::run_async(&cli));
    // A half-drawn bar must not swallow the error that follows it.
    reporter.finish_line();
    timer.finish();
    match outcome {
        Ok(()) => ExitCode::SUCCESS,
        Err(error) => {
            report(&error);
            ExitCode::from(1)
        }
    }
}

/// Print one operator-facing error block on stderr.
fn report(error: &k8labs_core::Error) {
    eprintln!("error: {}", error.report());
    if matches!(error, k8labs_core::Error::NotImplemented { .. }) {
        eprintln!("run `k8labs --help` to see the implemented commands");
    }
}
