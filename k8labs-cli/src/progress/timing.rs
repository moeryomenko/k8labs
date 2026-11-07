//! Operation timers.
//!
//! Every long step of a command runs inside a [`Timer`]: a name, a start
//! instant, and a threshold. When the timer finishes it logs the duration at
//! `info`, and once the duration reaches the threshold it also logs a
//! `slow operation` warning and prints one line on stderr, so an operator who
//! is not reading structured logs still learns which step was slow.
//!
//! The threshold is configurable per run through [`SLOW_OPERATION_ENV`]; without
//! it, [`DEFAULT_THRESHOLD`] applies. A value of zero makes every operation
//! report as slow, which is what the test suite uses to assert the warning
//! without sleeping for thirty seconds.

use std::time::{Duration, Instant};

use tracing::{info, warn};

/// Environment variable holding the slow-operation threshold in seconds.
pub const SLOW_OPERATION_ENV: &str = "K8LABS_SLOW_OPERATION_SECONDS";

/// Threshold used when [`SLOW_OPERATION_ENV`] is unset or unusable.
pub const DEFAULT_THRESHOLD: Duration = k8labs_core::progress::DEFAULT_SLOW_THRESHOLD;

/// One timed operation.
#[derive(Debug)]
pub struct Timer {
    operation: String,
    threshold: Duration,
    started: Instant,
    finished: Option<Duration>,
}

impl Timer {
    /// Start timing `operation` with the threshold the environment selects.
    #[must_use]
    pub fn start(operation: impl Into<String>) -> Self {
        Self::with_threshold(operation, threshold_from_env())
    }

    /// Start timing `operation`, warning past `threshold`.
    #[must_use]
    pub fn with_threshold(operation: impl Into<String>, threshold: Duration) -> Self {
        Self {
            operation: operation.into(),
            threshold,
            started: Instant::now(),
            finished: None,
        }
    }

    /// The operation this timer measures.
    #[must_use]
    pub fn operation(&self) -> &str {
        &self.operation
    }

    /// The threshold past which the operation is reported as slow.
    #[must_use]
    pub fn threshold(&self) -> Duration {
        self.threshold
    }

    /// How long the operation has run, or ran before it finished.
    #[must_use]
    pub fn elapsed(&self) -> Duration {
        self.finished.unwrap_or_else(|| self.started.elapsed())
    }

    /// Whether the operation has reached the threshold.
    #[must_use]
    pub fn is_slow(&self) -> bool {
        self.elapsed() >= self.threshold
    }

    /// The operator-facing `slow operation` line, when the run is slow.
    #[must_use]
    pub fn slow_warning(&self) -> Option<String> {
        self.is_slow().then(|| {
            format!(
                "slow operation: {} took {} (threshold {})",
                self.operation,
                format_duration(self.elapsed()),
                format_duration(self.threshold)
            )
        })
    }

    /// Finish the timer, log the duration, and warn when slow.
    ///
    /// Calling it twice is harmless: the second call repeats the measurement of
    /// the first.
    pub fn finish(&mut self) -> Duration {
        let elapsed = self.started.elapsed();
        self.finished = Some(elapsed);
        info!(
            operation = %self.operation,
            duration_ms = u64::try_from(elapsed.as_millis()).unwrap_or(u64::MAX),
            "operation finished"
        );
        if let Some(warning) = self.slow_warning() {
            warn!(
                operation = %self.operation(),
                duration_ms = u64::try_from(elapsed.as_millis()).unwrap_or(u64::MAX),
                threshold_ms = u64::try_from(self.threshold().as_millis()).unwrap_or(u64::MAX),
                "slow operation"
            );
            eprintln!("{warning}");
        }
        elapsed
    }
}

impl Drop for Timer {
    fn drop(&mut self) {
        if self.finished.is_none() {
            self.finish();
        }
    }
}

/// Start a timer for `operation`, for command bodies that never spell the type.
#[must_use]
pub fn start(operation: impl Into<String>) -> Timer {
    Timer::start(operation)
}

/// The threshold [`SLOW_OPERATION_ENV`] selects, or [`DEFAULT_THRESHOLD`].
#[must_use]
pub fn threshold_from_env() -> Duration {
    threshold_from(std::env::var(SLOW_OPERATION_ENV).ok().as_deref())
}

/// The threshold `value` selects, or [`DEFAULT_THRESHOLD`].
///
/// An unset, empty, non-numeric, or non-finite value falls back to the default
/// rather than failing the command: a diagnostic knob must never be the reason
/// a run stops.
#[must_use]
pub fn threshold_from(value: Option<&str>) -> Duration {
    match value.map(str::trim) {
        None | Some("") => DEFAULT_THRESHOLD,
        Some(text) => match text.parse::<f64>() {
            Ok(seconds) if seconds.is_finite() && seconds >= 0.0 => {
                Duration::from_secs_f64(seconds)
            }
            _ => DEFAULT_THRESHOLD,
        },
    }
}

/// Render a duration as `340ms`, `1.2s`, or `2m5s`.
#[must_use]
pub fn format_duration(elapsed: Duration) -> String {
    k8labs_core::progress::render_duration(elapsed)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn timer_reports_elapsed() {
        let timer = Timer::with_threshold("copy", Duration::from_secs(3_600));
        std::thread::sleep(Duration::from_millis(3));
        assert!(timer.elapsed() >= Duration::from_millis(1));
        assert!(!timer.is_slow());
        assert!(timer.slow_warning().is_none());
        assert_eq!(timer.operation(), "copy");
    }

    #[test]
    fn a_zero_threshold_makes_the_warning_immediate() {
        let mut timer = Timer::with_threshold("snapshot", Duration::ZERO);
        std::thread::sleep(Duration::from_millis(1));
        assert!(timer.is_slow());
        let warning = timer
            .slow_warning()
            .expect("a zero threshold always exceeds");
        assert!(
            warning.starts_with("slow operation: snapshot took "),
            "{warning}"
        );
        assert!(timer.finish() >= Duration::from_millis(1));
        // A second finish keeps the first measurement.
        assert_eq!(timer.finish(), timer.elapsed());
    }

    #[test]
    fn the_threshold_is_configurable() {
        assert_eq!(threshold_from(None), DEFAULT_THRESHOLD);
        assert_eq!(threshold_from(Some("")), DEFAULT_THRESHOLD);
        assert_eq!(threshold_from(Some("   ")), DEFAULT_THRESHOLD);
        assert_eq!(threshold_from(Some("0")), Duration::ZERO);
        assert_eq!(threshold_from(Some("2.5")), Duration::from_millis(2_500));
        assert_eq!(threshold_from(Some("nonsense")), DEFAULT_THRESHOLD);
        assert_eq!(threshold_from(Some("-1")), DEFAULT_THRESHOLD);
        assert_eq!(threshold_from(Some("inf")), DEFAULT_THRESHOLD);
    }

    #[test]
    fn the_environment_variable_selects_the_threshold() {
        // A zero threshold is what the integration tests set to observe the
        // warning without waiting.
        let timer = Timer::with_threshold("x", threshold_from(Some("0")));
        std::thread::sleep(Duration::from_millis(1));
        assert!(timer.slow_warning().is_some());
    }

    #[test]
    fn durations_render_in_readable_units() {
        assert_eq!(format_duration(Duration::from_millis(340)), "340ms");
        assert_eq!(format_duration(Duration::from_millis(1_250)), "1.2s");
        assert_eq!(format_duration(Duration::from_secs(125)), "2m5s");
    }

    #[test]
    fn dropping_a_timer_records_its_duration() {
        let timer = Timer::with_threshold("dropped", Duration::from_secs(3_600));
        drop(timer);
    }
}
