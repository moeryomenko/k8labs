//! The shared progress reporter for one CLI invocation.
//!
//! The global flags decide once how progress is rendered, and every subsystem
//! asks this module for the reporter instead of deciding for itself:
//!
//! - `--quiet` — nothing is rendered anywhere;
//! - `--json` — one JSON object per line on standard output, so a consumer can
//!   parse the stream without seeing a bar;
//! - otherwise — bars and spinners on standard error, and only when stderr is a
//!   terminal.
//!
//! The reporter is installed once in `main`, and [`reporter`] hands out clones
//! of the handle, so a step deep in a subsystem cannot accidentally start
//! drawing over machine-readable output.

use std::io::IsTerminal as _;
use std::sync::OnceLock;

use k8labs_core::progress::Reporter;

mod timing;

pub use timing::start;

/// The reporter the process was started with.
static REPORTER: OnceLock<Reporter> = OnceLock::new();

/// Install the process-wide reporter from the global flags and return it.
///
/// A second call keeps the first reporter and returns a handle to it, so the
/// value cannot be replaced halfway through a run.
#[must_use]
pub fn install(quiet: bool, json: bool) -> Reporter {
    REPORTER
        .get_or_init(|| reporter_for(quiet, json, std::io::stderr().is_terminal()))
        .clone()
}

/// A handle on the installed reporter.
///
/// Before [`install`] runs — which only happens in tests that call a subsystem
/// directly — the answer follows the standard streams: a reporter when stderr is
/// a terminal, and a quiet one otherwise.
#[must_use]
pub fn reporter() -> Reporter {
    REPORTER
        .get_or_init(|| {
            let interactive = std::io::stderr().is_terminal();
            reporter_for(!interactive, false, interactive)
        })
        .clone()
}

/// The reporter `--quiet`, `--json`, and the destination describe.
///
/// `--quiet` wins over `--json`: a quiet run reports nothing on either stream.
#[must_use]
pub fn reporter_for(quiet: bool, json: bool, interactive: bool) -> Reporter {
    if quiet {
        return Reporter::quiet();
    }
    if json {
        return Reporter::json(write_event);
    }
    Reporter::human(std::io::stderr(), interactive)
}

/// Write one event as one line of JSON on standard output.
///
/// The line is written and the handle dropped before anything else runs, so an
/// interleaved write cannot split an object in half.
fn write_event(event: &k8labs_core::progress::json::JsonEvent) {
    use std::io::Write as _;

    let rendered = match serde_json::to_string(event) {
        Ok(rendered) => rendered,
        Err(error) => {
            tracing::warn!(%error, "failed to render a JSON progress event");
            return;
        }
    };
    let mut stdout = std::io::stdout().lock();
    if let Err(error) = writeln!(stdout, "{rendered}") {
        tracing::warn!(%error, "failed to write a JSON progress event");
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn quiet_wins_over_json() {
        assert!(reporter_for(true, true, true).is_quiet());
        assert!(reporter_for(true, false, true).is_quiet());
    }

    #[test]
    fn json_selects_the_event_stream() {
        assert!(reporter_for(false, true, true).is_json());
        assert!(reporter_for(false, true, false).is_json());
    }

    #[test]
    fn human_mode_follows_the_destination() {
        let quiet_sink = reporter_for(false, false, false);
        assert!(!quiet_sink.is_quiet());
        assert!(!quiet_sink.is_json());
    }

    #[test]
    fn install_keeps_the_first_reporter() {
        let installed = install(false, false);
        assert!(!installed.is_quiet());
        // A later call with different flags must not replace the handle.
        let again = install(true, true);
        assert_eq!(again.is_quiet(), installed.is_quiet());
        assert_eq!(again.is_json(), installed.is_json());
    }

    #[test]
    fn reporter_is_a_clone_of_the_installed_handle() {
        let installed = install(false, false);
        let shared = reporter();
        assert_eq!(shared.is_quiet(), installed.is_quiet());
        assert_eq!(shared.is_json(), installed.is_json());
    }

    #[test]
    fn verbosity_maps_to_silence() {
        assert!(reporter_for(true, false, true).is_quiet());
        assert!(!reporter_for(false, false, true).is_quiet());
    }
}
