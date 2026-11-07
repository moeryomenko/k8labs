//! Structured logging for the CLI.
//!
//! The initializer maps the user's verbosity flags onto a `tracing` filter and
//! chooses a formatter:
//!
//! - `--quiet` suppresses everything except errors;
//! - the default level is `info`;
//! - `--verbose` selects `debug`, `-v -v` (or `--verbose --verbose`) selects
//!   `trace`;
//! - `--json` renders one JSON object per event, for machine consumption.
//!
//! `RUST_LOG` takes precedence over the flags when it is set and non-empty,
//! which keeps ad-hoc per-target filtering available during development.

use std::io;

use tracing::Level;
use tracing_subscriber::filter::LevelFilter;
use tracing_subscriber::fmt::MakeWriter;
use tracing_subscriber::{fmt, layer::SubscriberExt, util::SubscriberInitExt, EnvFilter};

use crate::error::{Error, LoggingError};

/// Output format selected by `--json`.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum LogFormat {
    /// Human-readable text with timestamps and levels.
    Human,
    /// One JSON object per line.
    Json,
}

/// Verbosity derived from `--quiet`, `--verbose`, and the JSON flag.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum Verbosity {
    /// Errors only.
    Quiet,
    /// Errors and informational progress.
    Normal,
    /// Adds debug detail.
    Debug,
    /// Adds per-operation trace detail.
    Trace,
}

impl Verbosity {
    /// Map the CLI flags onto a verbosity level.
    ///
    /// `--quiet` wins over `--verbose`; repeating `--verbose` raises the level
    /// from debug to trace.
    #[must_use]
    pub fn from_flags(quiet: bool, verbose: u8) -> Self {
        if quiet {
            Self::Quiet
        } else {
            match verbose {
                0 => Self::Normal,
                1 => Self::Debug,
                _ => Self::Trace,
            }
        }
    }

    /// The lowest level this verbosity emits.
    #[must_use]
    pub fn level_filter(self) -> LevelFilter {
        match self {
            Self::Quiet => LevelFilter::ERROR,
            Self::Normal => LevelFilter::INFO,
            Self::Debug => LevelFilter::DEBUG,
            Self::Trace => LevelFilter::TRACE,
        }
    }

    /// The level shown in human-readable level text.
    #[must_use]
    pub fn level(self) -> Level {
        match self.level_filter() {
            LevelFilter::TRACE => Level::TRACE,
            LevelFilter::DEBUG => Level::DEBUG,
            LevelFilter::INFO => Level::INFO,
            _ => Level::ERROR,
        }
    }
}

/// Everything the subscriber needs to be built.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub struct LoggingOptions {
    /// The verbosity selected by the flags.
    pub verbosity: Verbosity,
    /// The output format.
    pub format: LogFormat,
}

impl LoggingOptions {
    /// Options for the given flags.
    #[must_use]
    pub fn new(quiet: bool, verbose: u8, json: bool) -> Self {
        Self {
            verbosity: Verbosity::from_flags(quiet, verbose),
            format: if json {
                LogFormat::Json
            } else {
                LogFormat::Human
            },
        }
    }

    /// Resolve the `EnvFilter` for these options.
    ///
    /// `--json` owns standard output: a log line there would interleave with
    /// the event stream, so `--json` routes the human text subscriber to stderr
    /// as well, and machine consumers read stdout alone.
    ///
    /// `RUST_LOG` wins when set; otherwise every target is filtered at the
    /// verbosity level.
    ///
    /// # Errors
    ///
    /// Returns [`LoggingError::InvalidFilter`] when `RUST_LOG` cannot be parsed.
    pub fn resolve_filter(self) -> Result<EnvFilter, Error> {
        match std::env::var("RUST_LOG") {
            Ok(spec) if !spec.trim().is_empty() => EnvFilter::try_new(&spec).map_err(|error| {
                LoggingError::InvalidFilter {
                    filter: spec,
                    reason: error.to_string(),
                }
                .into()
            }),
            _ => Ok(EnvFilter::default().add_directive(self.verbosity.level_filter().into())),
        }
    }
}

/// Install the global tracing subscriber.
///
/// Call once, first thing in `main`. A second call is a no-op and returns
/// `Ok(())` because the global subscriber can only be set once.
///
/// # Errors
///
/// Returns [`Error::Logging`] when the filter expression cannot be parsed.
pub fn init(options: LoggingOptions) -> Result<(), Error> {
    init_with_writer(options, io::stderr)
}

/// Install the global subscriber writing to `writer`.
///
/// This is the seam used by tests to capture output; the CLI uses
/// [`init`], which writes to stderr so stdout stays machine-readable.
///
/// # Errors
///
/// Returns [`Error::Logging`] when the filter expression cannot be parsed.
pub fn init_with_writer<W>(options: LoggingOptions, writer: W) -> Result<(), Error>
where
    W: for<'writer> MakeWriter<'writer> + Send + Sync + 'static,
{
    let filter = options.resolve_filter()?;
    let registry = tracing_subscriber::registry().with(filter);
    let result = match options.format {
        LogFormat::Human => registry
            .with(
                fmt::layer()
                    .with_writer(writer)
                    .with_target(false)
                    .with_ansi(std::io::IsTerminal::is_terminal(&io::stderr())),
            )
            .try_init(),
        LogFormat::Json => registry
            .with(fmt::layer().json().with_writer(writer).with_target(true))
            .try_init(),
    };
    if result.is_err() {
        tracing::debug!("tracing subscriber was already installed");
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{Arc, Mutex};

    #[derive(Clone, Default)]
    struct Buffer(Arc<Mutex<Vec<u8>>>);

    impl Buffer {
        fn contents(&self) -> String {
            String::from_utf8(self.0.lock().expect("buffer lock").clone())
                .expect("utf-8 log output")
        }
    }

    struct BufferWriter(Buffer);

    impl io::Write for BufferWriter {
        fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
            self.0
                 .0
                .lock()
                .expect("buffer lock")
                .extend_from_slice(bytes);
            Ok(bytes.len())
        }
        fn flush(&mut self) -> io::Result<()> {
            Ok(())
        }
    }

    impl<'writer> MakeWriter<'writer> for Buffer {
        type Writer = BufferWriter;
        fn make_writer(&'writer self) -> Self::Writer {
            BufferWriter(self.clone())
        }
    }

    #[test]
    fn verbosity_mapping_covers_all_flags() {
        assert_eq!(Verbosity::from_flags(true, 0), Verbosity::Quiet);
        assert_eq!(Verbosity::from_flags(true, 3), Verbosity::Quiet);
        assert_eq!(Verbosity::from_flags(false, 0), Verbosity::Normal);
        assert_eq!(Verbosity::from_flags(false, 1), Verbosity::Debug);
        assert_eq!(Verbosity::from_flags(false, 2), Verbosity::Trace);
    }

    #[test]
    fn level_filters_match_verbosity() {
        assert_eq!(Verbosity::Quiet.level_filter(), LevelFilter::ERROR);
        assert_eq!(Verbosity::Normal.level_filter(), LevelFilter::INFO);
        assert_eq!(Verbosity::Debug.level_filter(), LevelFilter::DEBUG);
        assert_eq!(Verbosity::Trace.level_filter(), LevelFilter::TRACE);
        assert_eq!(Verbosity::Trace.level(), Level::TRACE);
        assert_eq!(Verbosity::Quiet.level(), Level::ERROR);
    }

    #[test]
    fn json_flag_selects_json_format() {
        assert_eq!(LoggingOptions::new(false, 0, true).format, LogFormat::Json);
        assert_eq!(
            LoggingOptions::new(false, 0, false).format,
            LogFormat::Human
        );
    }

    #[test]
    fn info_debug_and_trace_levels_render_when_enabled() {
        // A dedicated subscriber exercises the level gates without touching the
        // process-global subscriber.
        let buffer = Buffer::default();
        let filter = EnvFilter::default().add_directive(LevelFilter::TRACE.into());
        let subscriber = tracing_subscriber::registry().with(filter).with(
            fmt::layer()
                .with_writer(buffer.clone())
                .with_target(false)
                .with_ansi(false),
        );
        tracing::subscriber::with_default(subscriber, || {
            tracing::info!(target: "k8labs_test", "info-line");
            tracing::debug!(target: "k8labs_test", "debug-line");
            tracing::trace!(target: "k8labs_test", "trace-line");
        });
        let rendered = buffer.contents();
        assert!(rendered.contains("info-line"), "rendered: {rendered}");
        assert!(rendered.contains("debug-line"), "rendered: {rendered}");
        assert!(rendered.contains("trace-line"), "rendered: {rendered}");
    }

    #[test]
    fn quiet_filter_suppresses_info() {
        let buffer = Buffer::default();
        let filter = EnvFilter::default().add_directive(Verbosity::Quiet.level_filter().into());
        let subscriber = tracing_subscriber::registry().with(filter).with(
            fmt::layer()
                .with_writer(buffer.clone())
                .with_target(false)
                .with_ansi(false),
        );
        tracing::subscriber::with_default(subscriber, || {
            tracing::info!(target: "k8labs_test", "hidden-info");
            tracing::error!(target: "k8labs_test", "visible-error");
        });
        let rendered = buffer.contents();
        assert!(!rendered.contains("hidden-info"), "rendered: {rendered}");
        assert!(rendered.contains("visible-error"), "rendered: {rendered}");
    }

    #[test]
    fn json_format_emits_structured_events() {
        let buffer = Buffer::default();
        let filter = EnvFilter::default().add_directive(LevelFilter::INFO.into());
        let subscriber = tracing_subscriber::registry().with(filter).with(
            fmt::layer()
                .json()
                .with_writer(buffer.clone())
                .with_target(true),
        );
        tracing::subscriber::with_default(subscriber, || {
            tracing::info!(cluster = "k8labs", "event-line");
        });
        let rendered = buffer.contents();
        let event: serde_json::Value =
            serde_json::from_str(rendered.trim()).expect("json event parses");
        assert_eq!(event["level"], "INFO");
        assert_eq!(event["fields"]["message"], "event-line");
        assert_eq!(event["fields"]["cluster"], "k8labs");
        assert_eq!(event["target"], "k8labs_core::logging::tests");
    }
}
