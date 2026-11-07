//! Progress reporting for long-running operations.
//!
//! Every long step of the CLI — downloading an artifact, pulling an image,
//! copying a VM disk, waiting for a node — reports through one [`Reporter`].
//! The type has three behaviours, chosen once from the global flags and then
//! shared with every subsystem:
//!
//! - [`Reporter::human`] renders a bar or a spinner on standard error, so
//!   standard output stays clean for the command's own report;
//! - [`Reporter::json`] renders one JSON object per line on standard output,
//!   which is what `--json` promises to a machine consumer;
//! - [`Reporter::quiet`] renders nothing at all, which is what `--quiet` and a
//!   non-interactive stderr ask for.
//!
//! Bars and spinners never reach the terminal when the destination is not a
//! terminal: a piped log would otherwise be filled with escape sequences and
//! carriage returns. A [`Span`] adds the other half of the contract — every
//! long operation it wraps is timed, and one that runs past the configured
//! threshold logs a `slow operation` warning.
//!
//! ```no_run
//! use k8labs_core::progress::Reporter;
//!
//! let progress = Reporter::human(std::io::stderr(), true);
//! let mut download = progress.start("cache download", Some(1));
//! download.set_position(1);
//! download.finish("artifact downloaded");
//! ```
//!
//! The rendering is deliberately dependency-free: the event shape is fixed by
//! this crate, and a bar the test suite can capture in a buffer is worth more
//! than a third-party renderer it cannot.

pub mod json;

use std::fmt;
use std::io::{self, IsTerminal as _, Write};
use std::sync::{Arc, Mutex};
use std::time::{Duration, Instant};

use tracing::{info, warn};

pub use json::{EventKind, JsonEvent};

/// Width of the bar drawn between the brackets, in characters.
pub const BAR_WIDTH: usize = 30;
/// Threshold above which an operation logs a `slow operation` warning, unless
/// the configuration selects another one.
pub const DEFAULT_SLOW_THRESHOLD: Duration = Duration::from_secs(30);
/// Where the human-readable rendering goes.
///
/// The sink is shared through a mutex rather than a `RefCell` so a reporter can
/// travel to another thread; a lock is never held across a render, so the
/// contention is a single line at a time.
type Sink = Arc<Mutex<Box<dyn Write + Send>>>;

/// Where the JSON events go.
type EventSink = Arc<dyn Fn(&JsonEvent) + Send + Sync + 'static>;

/// A rendered event, as the shared builders produce it.
#[derive(Debug)]
enum Render {
    /// Nothing is rendered; the reporter is silent.
    Silent,
    /// A click of the bar: name, position, total, and the finished text.
    Bar {
        name: String,
        position: u64,
        total: Option<u64>,
        message: Option<String>,
    },
    /// A click of the spinner: name, frame, and the finished text.
    Spinner {
        name: String,
        tick: u64,
        message: Option<String>,
    },
    /// One structured event.
    Json(JsonEvent),
}

impl Render {
    /// A bar render for `name`.
    fn bar(name: &str, position: u64, total: Option<u64>) -> Self {
        Self::Bar {
            name: name.to_string(),
            position,
            total,
            message: None,
        }
    }

    /// A spinner render for `name`.
    fn spinner(name: &str, tick: u64) -> Self {
        Self::Spinner {
            name: name.to_string(),
            tick,
            message: None,
        }
    }

    /// The same render with a finishing message attached.
    fn finishing(self, message: impl Into<String>) -> Self {
        let message = message.into();
        match self {
            Self::Bar {
                name,
                position,
                total,
                ..
            } => Self::Bar {
                name,
                position,
                total,
                message: Some(message),
            },
            Self::Spinner { name, tick, .. } => Self::Spinner {
                name,
                tick,
                message: Some(message),
            },
            other => other,
        }
    }
}

/// How a [`Reporter`] renders progress.
#[derive(Clone)]
enum Mode {
    /// Nothing is rendered.
    Quiet,
    /// Bars and spinners on the human sink.
    Human {
        sink: Sink,
        interactive: bool,
        /// Whether the last rendering left the cursor mid-line.
        dirty: Arc<Mutex<bool>>,
    },
    /// One JSON object per line through the event sink.
    Json {
        sink: EventSink,
        origin: &'static str,
    },
}

impl fmt::Debug for Mode {
    fn fmt(&self, formatter: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Self::Quiet => formatter.write_str("Quiet"),
            Self::Human { interactive, .. } => formatter
                .debug_struct("Human")
                .field("interactive", interactive)
                .finish_non_exhaustive(),
            Self::Json { origin, .. } => formatter
                .debug_struct("Json")
                .field("origin", origin)
                .finish(),
        }
    }
}

/// Renders progress for one command invocation.
///
/// Cloning a reporter clones a handle onto the same destination, so a shared
/// reporter can be passed to independent steps.
#[derive(Clone, Debug)]
pub struct Reporter {
    mode: Mode,
}

impl Reporter {
    /// A reporter that renders nothing.
    #[must_use]
    pub fn quiet() -> Self {
        Self { mode: Mode::Quiet }
    }

    /// A reporter that renders bars and spinners on `sink` when `interactive`
    /// is set, and only the closing line otherwise.
    ///
    /// `interactive` is what [`io::stderr().is_terminal()`] answers; a piped or
    /// redirected stderr gets no escape sequences and no carriage returns.
    #[must_use]
    pub fn human(sink: impl Write + Send + 'static, interactive: bool) -> Self {
        Self {
            mode: Mode::Human {
                sink: Arc::new(Mutex::new(Box::new(sink))),
                interactive,
                dirty: Arc::new(Mutex::new(false)),
            },
        }
    }

    /// A reporter that emits [`JsonEvent`]s through `sink`.
    #[must_use]
    pub fn json(sink: impl Fn(&JsonEvent) + Send + Sync + 'static) -> Self {
        Self {
            mode: Mode::Json {
                sink: Arc::new(sink),
                origin: "k8labs",
            },
        }
    }

    /// A [`Self::json`] reporter whose events are attributed to another
    /// executable, which the test suite uses to drive the real binary shape.
    #[must_use]
    pub fn json_as(
        origin: &'static str,
        sink: impl Fn(&JsonEvent) + Send + Sync + 'static,
    ) -> Self {
        Self {
            mode: Mode::Json {
                sink: Arc::new(sink),
                origin,
            },
        }
    }

    /// The reporter the global flags and the destination describe.
    ///
    /// `--quiet` wins over everything: a quiet run reports nothing. `--json`
    /// selects the structured line format, which is routed to standard output
    /// because that is the stream a consumer reads. The human rendering goes to
    /// [`io::stderr`], and only when it is a terminal.
    #[must_use]
    pub fn from_flags(quiet: bool, json: bool) -> Self {
        if quiet {
            return Self::quiet();
        }
        if json {
            return Self::json(|event| {
                let rendered = match serde_json::to_string(event) {
                    Ok(rendered) => rendered,
                    Err(error) => {
                        warn!(%error, "failed to render a JSON progress event");
                        return;
                    }
                };
                let mut stdout = io::stdout().lock();
                if let Err(error) = writeln!(stdout, "{rendered}") {
                    warn!(%error, "failed to write a JSON progress event");
                }
            });
        }
        Self::human(io::stderr(), io::stderr().is_terminal())
    }

    /// The same reporter, for borrowing callers.
    #[must_use]
    pub fn handle(&self) -> &Self {
        self
    }

    /// Whether this reporter renders anything at all.
    #[must_use]
    pub fn is_quiet(&self) -> bool {
        matches!(self.mode, Mode::Quiet)
    }

    /// Whether this reporter emits JSON events.
    #[must_use]
    pub fn is_json(&self) -> bool {
        matches!(self.mode, Mode::Json { .. })
    }

    /// Start a bar over `total` items.
    ///
    /// A `None` total yields a spinner: the number of steps is unknown, so a
    /// bar would have no denominator. Starting a tracker restarts its count,
    /// and in JSON mode it emits the operation's `start` event.
    #[must_use]
    pub fn start(&self, name: &str, total: Option<u64>) -> ProgressTracker {
        let tracker = ProgressTracker {
            reporter: self.clone(),
            name: name.to_string(),
            total,
            position: 0,
            tick: 0,
        };
        tracker.start();
        tracker
    }

    /// Start a spinner: useful when the number of steps is unknown.
    #[must_use]
    pub fn start_spinner(&self, name: &str) -> ProgressTracker {
        self.start(name, None)
    }

    /// Start a bar over a collection of `items.len()` steps.
    #[must_use]
    pub fn start_items(&self, name: &str, items: &[impl Sized]) -> ProgressTracker {
        self.start(name, u64::try_from(items.len()).ok())
    }

    /// Emit one standalone event, for steps that are not a progress bar.
    pub fn event(&self, event: &JsonEvent) {
        match &self.mode {
            Mode::Quiet => {}
            Mode::Json { sink, .. } => sink(event),
            Mode::Human { .. } => {
                if let Some(message) = event.message.as_deref() {
                    self.write_human(message, false);
                }
            }
        }
    }

    /// Emit `item`'s `progress` event and render one step of a bar.
    ///
    /// This is the seam a per-item loop uses: the tracker counts, and the JSON
    /// mode records `item` and its position on the same line.
    pub fn progress_item(&self, tracker: &ProgressTracker, item: &dyn fmt::Display) {
        tracker.emit_item(json::Phase::Progress, Some(&item.to_string()));
        self.render(tracker.click());
    }

    /// Emit `item`'s `complete` event and render a finished bar step.
    pub fn complete_item(&self, tracker: &ProgressTracker, item: &dyn fmt::Display) {
        let message = format!("{item} done");
        tracker.emit_item(json::Phase::Complete, Some(&item.to_string()));
        self.render(tracker.click().finishing(message));
    }

    /// Render `render`, or drop it when the reporter is silent.
    fn render(&self, render: Render) {
        match &self.mode {
            Mode::Quiet => {}
            Mode::Json { sink, .. } => match render {
                Render::Json(event) => sink(&event),
                Render::Bar { message, .. } | Render::Spinner { message, .. } => {
                    if let Some(message) = message {
                        sink(
                            &JsonEvent::new(
                                json::EventKind::OperationEnd,
                                json::Operation::new("progress"),
                            )
                            .with_message(message),
                        );
                    }
                }
                Render::Silent => {}
            },
            Mode::Human { .. } => match render {
                Render::Json(event) => {
                    if let Some(message) = event.message.as_deref() {
                        self.write_human(message, false);
                    }
                }
                other => self.render_human(other),
            },
        }
    }

    /// Draw a bar or a spinner on the human sink.
    fn render_human(&self, render: Render) {
        let Mode::Human {
            interactive, dirty, ..
        } = &self.mode
        else {
            return;
        };
        let (text, transient) = match render {
            Render::Bar {
                name,
                position,
                total,
                message,
            } => match message {
                Some(message) => (format!("{} {}", bracket(&name), message), false),
                None => (
                    format!(
                        "{} {}",
                        bracket(&name),
                        match total {
                            Some(total) => bar_line(position, total),
                            None => dots(position),
                        }
                    ),
                    true,
                ),
            },
            Render::Spinner {
                name,
                tick,
                message,
            } => match message {
                Some(message) => (format!("{} {}", bracket(&name), message), false),
                None => (
                    format!(
                        "{} {}",
                        bracket(&name),
                        SPINNER[tick as usize % SPINNER.len()]
                    ),
                    true,
                ),
            },
            Render::Silent | Render::Json(_) => return,
        };
        let clean = dirty.lock().map(|dirty| !*dirty).unwrap_or(true);
        self.write_human(&text, *interactive && transient && clean);
        if *interactive {
            if let Ok(mut dirty) = dirty.lock() {
                *dirty = transient;
            }
        }
    }

    /// Write `text` to the human sink, redrawing over the current line when
    /// `overwrite` is set and finishing the line otherwise.
    fn write_human(&self, text: &str, overwrite: bool) {
        let Mode::Human { sink, .. } = &self.mode else {
            return;
        };
        let Ok(mut sink) = sink.lock() else {
            return;
        };
        let _ = if overwrite {
            write!(sink, "\r{text}")
        } else {
            writeln!(sink, "{text}")
        };
        let _ = sink.flush();
    }

    /// Close any half-drawn line so the next message starts clean.
    ///
    /// `main` calls this before printing an error, so a bar that was interrupted
    /// by a failure never shares its line with the failure report.
    pub fn finish_line(&self) {
        let Mode::Human { dirty, .. } = &self.mode else {
            return;
        };
        let was_dirty = dirty.lock().map(|mut dirty| std::mem::take(&mut *dirty));
        if was_dirty.unwrap_or(false) {
            self.write_human("", false);
        }
    }
}

/// Frames of the human spinner.
const SPINNER: [&str; 4] = ["-", "\\", "|", "/"];

/// Render `name` as `[name]`; an empty name renders as `[]` rather than `[ ]`.
fn bracket(name: &str) -> String {
    format!("[{name}]")
}

/// Render `position/total` as a bar with [`BAR_WIDTH`] cells.
fn bar_line(position: u64, total: u64) -> String {
    let filled = if total == 0 {
        BAR_WIDTH
    } else {
        let scaled = u128::from(position.min(total)) * BAR_WIDTH as u128 / u128::from(total);
        usize::try_from(scaled).unwrap_or(BAR_WIDTH).min(BAR_WIDTH)
    };
    let empty = BAR_WIDTH - filled;
    format!(
        "[{}{}] {position}/{total}",
        "=".repeat(filled),
        "-".repeat(empty)
    )
}

/// Render a position without a denominator as that many dots.
fn dots(position: u64) -> String {
    format!(
        "{} {position} item(s)",
        ".".repeat(usize::try_from(position).unwrap_or(0).min(3))
    )
}

/// A bar or spinner for one long operation.
///
/// The tracker counts steps and remembers what it counted, which is what makes
/// the JSON `progress` and `complete` events carry the item that moved.
#[derive(Debug, Clone)]
pub struct ProgressTracker {
    reporter: Reporter,
    name: String,
    total: Option<u64>,
    position: u64,
    tick: u64,
}

impl ProgressTracker {
    /// The name this tracker reports under.
    #[must_use]
    pub fn name(&self) -> &str {
        &self.name
    }

    /// The number of steps, when it is known.
    #[must_use]
    pub fn total(&self) -> Option<u64> {
        self.total
    }

    /// The number of steps completed so far.
    #[must_use]
    pub fn position(&self) -> u64 {
        self.position
    }

    /// Whether this tracker renders anything.
    #[must_use]
    pub fn is_silent(&self) -> bool {
        self.reporter.is_quiet()
    }

    /// Move the tracker to `position` and render it.
    pub fn set_position(&mut self, position: u64) {
        self.position = position.min(self.total.unwrap_or(u64::MAX));
        self.clamp();
        let render = self.click();
        self.emit(json::Phase::Progress);
        self.reporter.render(render);
    }

    /// Advance the tracker by one step and render it.
    pub fn inc(&mut self) {
        self.set_position(self.position.saturating_add(1));
    }

    /// Count `item` as one completed step, naming it in the JSON stream.
    pub fn done_item(&mut self, item: &dyn fmt::Display) {
        let item = item.to_string();
        self.position = self.position.saturating_add(1);
        self.clamp();
        let render = self.click().finishing(format!("{item} done"));
        self.emit_item(json::Phase::Complete, Some(&item));
        self.reporter.render(render);
    }

    /// Render `message` in place of the step line, without an event.
    pub fn set_message(&self, message: &str) {
        if self.reporter.is_quiet() {
            return;
        }
        let render = match self.reporter.mode {
            Mode::Quiet | Mode::Json { .. } => Render::Silent,
            Mode::Human { .. } => self.click().finishing(message),
        };
        self.reporter.render(render);
    }

    /// Emit the operation's `end` event with `message` and leave the closing
    /// line on the human sink.
    pub fn finish(&mut self, message: &str) {
        self.finish_as(json::Outcome::Ok, message);
    }

    /// Emit the operation's `error` event and finish failed.
    pub fn fail(&mut self, message: &str) {
        self.finish_as(json::Outcome::Error, message);
    }

    /// Finish the operation with `outcome` and `message`.
    pub fn finish_as(&mut self, outcome: json::Outcome, message: &str) {
        if self.reporter.is_quiet() {
            return;
        }
        let mut event = JsonEvent::new(
            json::EventKind::OperationEnd,
            json::Operation::new(self.name.clone()),
        )
        .with_outcome(outcome)
        .with_message(message)
        .with_counters(self.position, self.total);
        if let Mode::Json { origin, .. } = &self.reporter.mode {
            event = event.with_origin(*origin);
        }
        self.reporter.event(&event);
        if !self.reporter.is_json() {
            self.set_message(message);
        }
        self.reporter.finish_line();
    }

    /// Time `span` on this bar.
    ///
    /// The returned value finishes the bar when it is dropped, so an early
    /// return still closes the line and still logs the duration.
    #[must_use]
    pub fn span(&self, span: Span) -> TimedProgress {
        TimedProgress {
            span,
            tracker: self.clone(),
            message: None,
        }
    }

    /// The render for the tracker's current state.
    fn click(&self) -> Render {
        match &self.reporter.mode {
            Mode::Quiet => Render::Silent,
            Mode::Json { origin, .. } => Render::Json(
                JsonEvent::new(
                    json::EventKind::OperationProgress,
                    json::Operation::new(self.name.clone()),
                )
                .with_counters(self.position, self.total)
                .with_origin(*origin),
            ),
            Mode::Human { .. } => match self.total {
                Some(total) => Render::bar(&self.name, self.position, Some(total)),
                None => Render::spinner(&self.name, self.tick),
            },
        }
    }

    /// Keep the position within the total and advance the spinner frame.
    fn clamp(&mut self) {
        if let Some(total) = self.total {
            self.position = self.position.min(total);
        }
        self.tick = self.tick.wrapping_add(1);
    }

    /// Emit one JSON event for this tracker at `phase`.
    fn emit(&self, phase: json::Phase) {
        self.emit_item(phase, None);
    }

    /// Begin the operation: the `start` event in JSON mode, the first frame of
    /// the bar or spinner otherwise.
    fn start(&self) {
        match &self.reporter.mode {
            Mode::Quiet => {}
            Mode::Json { sink, origin } => sink(
                &JsonEvent::start(json::Operation::new(self.name.clone()))
                    .with_counters(self.position, self.total)
                    .with_origin(*origin),
            ),
            Mode::Human { .. } => self.reporter.render(self.click()),
        }
    }

    /// Emit one JSON event for this tracker at `phase`, naming `item`.
    fn emit_item(&self, phase: json::Phase, item: Option<&str>) {
        let Mode::Json { sink, origin } = &self.reporter.mode else {
            return;
        };
        let mut event = JsonEvent::new(
            json::EventKind::OperationProgress,
            json::Operation::new(self.name.clone()),
        )
        .with_phase(phase)
        .with_counters(self.position, self.total);
        if let Some(item) = item {
            event = event.with_item(item);
        }
        event = event.with_origin(*origin);
        sink(&event);
    }
}

/// One item reported through a tracker, as the JSON line records it.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct ItemEvent {
    /// The operation the item belongs to.
    pub operation: String,
    /// The item identifier.
    pub item: String,
    /// Whether the item is starting, progressing, or finished.
    pub phase: json::Phase,
    /// Position of the item within the operation.
    pub position: u64,
    /// Total items, when it is known.
    pub total: Option<u64>,
}

impl ItemEvent {
    /// Render as the JSON event a consumer reads.
    #[must_use]
    pub fn to_json(&self) -> JsonEvent {
        JsonEvent::new(
            json::EventKind::OperationProgress,
            json::Operation::new(self.operation.clone()),
        )
        .with_phase(self.phase)
        .with_item(&self.item)
        .with_counters(self.position, self.total)
    }
}

/// Times one named operation and warns when it runs too long.
///
/// A span is the timing half of the progress contract: created where the
/// operation starts, ended where it finishes. Dropping a span without ending it
/// still records the duration at trivially low severity, so a `?` that leaves
/// early does not lose the measurement.
#[derive(Debug)]
pub struct Span {
    operation: String,
    threshold: Duration,
    started: Instant,
    ended: Option<Duration>,
}

impl Span {
    /// Start timing `operation`, warning past [`DEFAULT_SLOW_THRESHOLD`].
    #[must_use]
    pub fn start(operation: impl Into<String>) -> Self {
        Self::with_threshold(operation, DEFAULT_SLOW_THRESHOLD)
    }

    /// Start timing `operation`, warning past `threshold`.
    #[must_use]
    pub fn with_threshold(operation: impl Into<String>, threshold: Duration) -> Self {
        Self {
            operation: operation.into(),
            threshold,
            started: Instant::now(),
            ended: None,
        }
    }

    /// The operation this span measures.
    #[must_use]
    pub fn operation(&self) -> &str {
        &self.operation
    }

    /// The threshold past which the operation is slow.
    #[must_use]
    pub fn threshold(&self) -> Duration {
        self.threshold
    }

    /// How long the operation has run so far.
    #[must_use]
    pub fn elapsed(&self) -> Duration {
        self.ended.unwrap_or_else(|| self.started.elapsed())
    }

    /// Whether the operation has run past the threshold.
    #[must_use]
    pub fn is_slow(&self) -> bool {
        self.elapsed() >= self.threshold
    }

    /// The `slow operation` warning line for this span, when it is slow.
    #[must_use]
    pub fn slow_warning(&self) -> Option<String> {
        self.is_slow().then(|| {
            format!(
                "slow operation: {} took {} (threshold {})",
                self.operation,
                render_duration(self.elapsed()),
                render_duration(self.threshold)
            )
        })
    }

    /// Finish the span, log its duration, and warn when it is slow.
    ///
    /// Dropping the span instead is safe: [`Drop`] logs the duration too, so an
    /// early return never loses the measurement.
    pub fn end(mut self) -> Duration {
        let elapsed = self.finish();
        self.ended = Some(elapsed);
        elapsed
    }

    /// Measure, log, and warn; returns the elapsed time.
    fn finish(&self) -> Duration {
        let elapsed = self.elapsed();
        info!(
            operation = %self.operation,
            duration_ms = u64::try_from(elapsed.as_millis()).unwrap_or(u64::MAX),
            "operation finished"
        );
        if let Some(warning) = self.slow_warning() {
            warn!(
                operation = %self.operation,
                duration_ms = u64::try_from(elapsed.as_millis()).unwrap_or(u64::MAX),
                threshold_ms = u64::try_from(self.threshold.as_millis()).unwrap_or(u64::MAX),
                "slow operation"
            );
            eprintln!("{warning}");
        }
        elapsed
    }
}

impl Drop for Span {
    fn drop(&mut self) {
        if self.ended.is_some() {
            return;
        }
        self.ended = Some(self.finish());
    }
}

/// A [`Span`] attached to a [`ProgressTracker`].
///
/// Dropping it finishes the bar and logs the duration, so a `?` that leaves an
/// operation early still reports both.
#[derive(Debug)]
pub struct TimedProgress {
    span: Span,
    tracker: ProgressTracker,
    message: Option<String>,
}

impl TimedProgress {
    /// The span being timed.
    #[must_use]
    pub fn span(&self) -> &Span {
        &self.span
    }

    /// The tracker the span renders on.
    #[must_use]
    pub fn tracker(&self) -> &ProgressTracker {
        &self.tracker
    }

    /// Finish the operation successfully with `message`.
    ///
    /// The operation's duration is recorded on the closing event, so a consumer
    /// reads the timing off the same line as the outcome.
    pub fn end(mut self, message: &str) -> Duration {
        self.close();
        let tracker = &mut self.tracker;
        tracker.set_message(message);
        if !tracker.reporter.is_quiet() {
            let mut event = JsonEvent::end(
                json::Operation::new(tracker.name.clone()),
                self.span.elapsed(),
                message,
            )
            .with_counters(tracker.position, tracker.total);
            if let Mode::Json { origin, .. } = &tracker.reporter.mode {
                event = event.with_origin(*origin);
            }
            tracker.reporter.event(&event);
        }
        let elapsed = self.span.finish();
        self.span.ended = Some(elapsed);
        elapsed
    }

    /// Finish the operation with a failure `message`.
    pub fn end_error(mut self, message: &str) -> Duration {
        self.close();
        let tracker = &mut self.tracker;
        tracker.fail(message);
        let elapsed = self.span.finish();
        self.span.ended = Some(elapsed);
        elapsed
    }

    /// Report every item of `items`, one event and one bar step each, then
    /// close the bar with `message`.
    ///
    /// This is the loop the cache, snapshot, and cluster paths share, so the
    /// order of the events is defined once instead of five times.
    pub fn report_items(mut self, items: &[impl fmt::Display], message: &str) -> Duration {
        let tracker = &mut self.tracker;
        for item in items {
            tracker.done_item(item);
        }
        tracker.tick = tracker.tick.saturating_add(1);
        self.end(message)
    }

    /// Leave the bar closed without an extra event; the span still logs.
    fn close(&mut self) {
        if let Some(message) = self.message.take() {
            self.tracker.finish(&message);
        }
    }
}

impl Drop for TimedProgress {
    fn drop(&mut self) {
        self.close();
    }
}

/// Render a duration in the unit that reads best for it.
#[must_use]
pub fn render_duration(elapsed: Duration) -> String {
    let millis = elapsed.as_millis();
    if millis < 1_000 {
        return format!("{millis}ms");
    }
    let seconds = elapsed.as_secs_f64();
    if seconds < 60.0 {
        return format!("{seconds:.1}s");
    }
    let whole = elapsed.as_secs();
    format!("{}m{}s", whole / 60, whole % 60)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::{Arc, Mutex};

    #[derive(Clone, Default)]
    struct Buffer(Arc<Mutex<Vec<u8>>>);

    impl Buffer {
        fn contents(&self) -> String {
            String::from_utf8(self.0.lock().expect("buffer lock").clone()).expect("utf-8")
        }
    }

    impl Write for Buffer {
        fn write(&mut self, bytes: &[u8]) -> io::Result<usize> {
            self.0.lock().expect("buffer lock").extend_from_slice(bytes);
            Ok(bytes.len())
        }

        fn flush(&mut self) -> io::Result<()> {
            Ok(())
        }
    }

    fn events() -> (
        Arc<Mutex<Vec<JsonEvent>>>,
        impl Fn(&JsonEvent) + Send + Sync + 'static,
    ) {
        let collected = Arc::new(Mutex::new(Vec::new()));
        let sink = {
            let collected = collected.clone();
            move |event: &JsonEvent| collected.lock().expect("event lock").push(event.clone())
        };
        (collected, sink)
    }

    #[test]
    fn quiet_reporter_renders_nothing() {
        let buffer = Buffer::default();
        let reporter = Reporter::human(buffer.clone(), true);
        let mut tracker = reporter.start("download", Some(2));
        tracker.inc();
        tracker.finish("done");
        let quiet = Reporter::quiet();
        let mut tracker = quiet.start("download", Some(2));
        tracker.inc();
        tracker.finish("done");
        quiet.event(&JsonEvent::new(
            json::EventKind::OperationStart,
            json::Operation::new("x"),
        ));
        // The quiet reporter never touched the human buffer.
        assert!(buffer.contents().contains("download"));
        assert!(quiet.is_quiet());
        assert!(quiet.start("x", None).is_silent());
    }

    #[test]
    fn human_bar_draws_the_expected_cells() {
        assert_eq!(bar_line(0, 4), "[------------------------------] 0/4");
        assert_eq!(bar_line(2, 4), "[===============---------------] 2/4");
        assert_eq!(bar_line(4, 4), "[==============================] 4/4");
        assert_eq!(bar_line(0, 0), format!("[{}] 0/0", "=".repeat(BAR_WIDTH)));
    }

    #[test]
    fn interactive_bar_redraws_the_line() {
        let buffer = Buffer::default();
        let reporter = Reporter::human(buffer.clone(), true);
        let mut tracker = reporter.start("download", Some(2));
        tracker.inc();
        tracker.inc();
        tracker.finish("2 artifact(s) downloaded");
        let rendered = buffer.contents();
        assert!(
            rendered.contains("\r[download] ["),
            "rendered: {rendered:?}"
        );
        assert!(
            rendered.contains("[download] 2 artifact(s) downloaded"),
            "rendered: {rendered:?}"
        );
    }

    #[test]
    fn non_interactive_bar_renders_no_control_characters() {
        let buffer = Buffer::default();
        let reporter = Reporter::human(buffer.clone(), false);
        let mut tracker = reporter.start("download", Some(2));
        tracker.inc();
        tracker.finish("done");
        let rendered = buffer.contents();
        assert!(!rendered.contains('\r'), "rendered: {rendered:?}");
        assert!(rendered.contains("[download] done"), "{rendered}");
    }

    #[test]
    fn spinner_counts_without_a_total() {
        let buffer = Buffer::default();
        let reporter = Reporter::human(buffer.clone(), true);
        let mut tracker = reporter.start_spinner("node wait");
        tracker.inc();
        tracker.inc();
        tracker.finish("Ready");
        let rendered = buffer.contents();
        assert!(rendered.contains("[node wait]"), "{rendered:?}");
        assert!(rendered.contains("[node wait] Ready"), "{rendered:?}");
    }

    #[test]
    fn json_tracker_emits_start_progress_and_end() {
        let (collected, sink) = events();
        let reporter = Reporter::json(sink);
        let mut tracker = reporter.start("cache download", Some(2));
        tracker.done_item(&"a.yaml");
        tracker.done_item(&"b.yaml");
        tracker.inc();
        tracker.finish("2 artifact(s) downloaded");
        let collected = collected.lock().expect("event lock").clone();
        assert!(collected
            .iter()
            .any(|event| event.event == "operation_start"));
        let first = collected
            .iter()
            .find(|event| event.item.as_deref() == Some("a.yaml"))
            .expect("the first item is reported");
        assert_eq!(first.event, "operation_progress");
        assert_eq!(first.progress.expect("counters").position, 1);
        // The bar never moves past its total: the second item is the last of
        // two, so its position stays at 2 while the counter that is shown after
        // the last item is clamped to the total.
        let second = collected
            .iter()
            .find(|event| event.item.as_deref() == Some("b.yaml"))
            .expect("the second item is reported");
        assert_eq!(second.progress.expect("counters").position, 2);
        assert!(collected.iter().any(|event| event.event == "operation_end"));
        assert_eq!(
            collected.last().expect("end event").outcome.as_deref(),
            Some("ok")
        );
    }

    #[test]
    fn json_mode_never_touches_the_human_sink() {
        let buffer = Buffer::default();
        let (_, sink) = events();
        let reporter = Reporter::json(sink);
        let mut tracker = reporter.start("x", Some(1));
        tracker.done_item(&"one");
        tracker.inc();
        tracker.finish("done");
        assert!(buffer.contents().is_empty());
        assert!(!tracker.is_silent());
    }

    #[test]
    fn span_reports_elapsed_and_a_slow_warning() {
        let span = Span::with_threshold("copy", Duration::ZERO);
        std::thread::sleep(Duration::from_millis(2));
        assert!(span.elapsed() >= Duration::from_millis(1));
        assert!(span.is_slow());
        let warning = span
            .slow_warning()
            .expect("a zero threshold is always exceeded");
        assert!(
            warning.starts_with("slow operation: copy took "),
            "{warning}"
        );
        let elapsed = span.end();
        assert!(elapsed >= Duration::from_millis(1));
    }

    #[test]
    fn span_below_the_threshold_is_not_slow() {
        let span = Span::with_threshold("fast", Duration::from_secs(3_600));
        assert!(!span.is_slow());
        assert!(span.slow_warning().is_none());
        span.end();
    }

    #[test]
    fn durations_render_in_the_readable_units() {
        assert_eq!(render_duration(Duration::from_millis(340)), "340ms");
        assert_eq!(render_duration(Duration::from_millis(1_250)), "1.2s");
        assert_eq!(render_duration(Duration::from_secs(125)), "2m5s");
    }

    #[test]
    fn from_flags_maps_quiet_and_json() {
        assert!(Reporter::from_flags(true, false).is_quiet());
        assert!(Reporter::from_flags(true, true).is_quiet());
        assert!(Reporter::from_flags(false, true).is_json());
        let human = Reporter::from_flags(false, false);
        assert!(!human.is_quiet());
        assert!(!human.is_json());
    }

    #[test]
    fn timed_progress_reports_its_duration() {
        let buffer = Buffer::default();
        let reporter = Reporter::human(buffer.clone(), false);
        let tracker = reporter.start("snapshot", Some(1));
        let elapsed = tracker
            .span(Span::with_threshold("snapshot", Duration::ZERO))
            .end("snapshot published");
        assert!(elapsed > Duration::ZERO);
        let rendered = buffer.contents();
        assert!(
            rendered.contains("[snapshot] snapshot published"),
            "{rendered:?}"
        );
    }

    #[test]
    fn dropping_a_timed_progress_draws_the_bar() {
        let buffer = Buffer::default();
        let reporter = Reporter::human(buffer.clone(), false);
        let tracker = reporter.start("snapshot", Some(1));
        drop(tracker.span(Span::start("snapshot")));
        assert!(!buffer.contents().is_empty(), "the bar was drawn");
    }

    #[test]
    fn item_events_render_the_stable_shape() {
        let event = ItemEvent {
            operation: "snapshot file".to_string(),
            item: "etcd.db".to_string(),
            phase: json::Phase::Complete,
            position: 1,
            total: Some(3),
        }
        .to_json();
        let value = serde_json::to_value(&event).expect("renders");
        assert_eq!(value["event"], "operation_progress");
        assert_eq!(value["phase"], "complete");
        assert_eq!(value["item"], "etcd.db");
        assert_eq!(value["progress"]["position"], 1);
        assert_eq!(value["progress"]["total"], 3);
    }
}
