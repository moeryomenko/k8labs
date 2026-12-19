package compat

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

const (
	slowOperationEnv       = "K8LABS_SLOW_OPERATION_SECONDS"
	defaultSlowThreshold   = 30 * time.Second
	timingTarget           = "k8labs::progress::timing"
	warnLevel              = "WARN"
	quietOption            = "quiet"
	timingTimestampLayout  = "2006-01-02T15:04:05.000000Z"
	operationFinishedNote  = "operation finished"
	slowOperationNote      = "slow operation"
	slowWarningDescription = "slow operation: %s took %s (threshold %s)"
)

// Timing emits the legacy operation timing record and slow-operation warning.
func Timing(cmd *cobra.Command, operation string, started time.Time) {
	timing(cmd, operation, started)
}

func timing(cmd *cobra.Command, operation string, started time.Time) {
	elapsed := time.Since(started)
	threshold := thresholdFromEnv()
	slow := elapsed >= threshold
	quiet, _ := cmd.Flags().GetBool(quietOption)

	if !quiet {
		stamp := time.Now().UTC().Format(timingTimestampLayout)
		writeFinishRecord(cmd, stamp, operation, elapsed)

		if slow {
			writeSlowRecord(cmd, stamp, operation, elapsed, threshold)
		}
	}

	if slow {
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), renderSlowWarning(operation, elapsed, threshold))
	}
}

func thresholdFromEnv() time.Duration {
	return thresholdFrom(os.Getenv(slowOperationEnv))
}

// thresholdFrom parses a threshold in seconds, falling back to the default for
// empty, malformed, negative, non-finite, or overflowing values.
func thresholdFrom(value string) time.Duration {
	text := strings.TrimSpace(value)
	if text == "" {
		return defaultSlowThreshold
	}

	seconds, err := strconv.ParseFloat(text, 64)
	if err != nil || math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < 0 {
		return defaultSlowThreshold
	}

	const maxSlowSeconds = float64(math.MaxInt64) / float64(time.Second)
	if seconds >= maxSlowSeconds {
		return defaultSlowThreshold
	}

	return time.Duration(seconds * float64(time.Second))
}

// renderDuration mirrors the legacy Rust render_duration formatting.
func renderDuration(elapsed time.Duration) string {
	millis := elapsed.Milliseconds()
	if millis < 1000 {
		return fmt.Sprintf("%dms", millis)
	}

	seconds := elapsed.Seconds()
	if seconds < 60 {
		return fmt.Sprintf("%.1fs", seconds)
	}

	whole := int64(elapsed / time.Second)

	return fmt.Sprintf("%dm%ds", whole/60, whole%60)
}

func renderSlowWarning(operation string, elapsed, threshold time.Duration) string {
	return fmt.Sprintf(
		slowWarningDescription,
		operation,
		renderDuration(elapsed),
		renderDuration(threshold),
	)
}

func writeFinishRecord(cmd *cobra.Command, stamp, operation string, elapsed time.Duration) {
	ms := elapsed.Milliseconds()
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)

	if jsonMode {
		event := struct {
			Timestamp string `json:"timestamp"`
			Level     string `json:"level"`
			Fields    struct {
				Message   string `json:"message"`
				Operation string `json:"operation"`
				Duration  int64  `json:"duration_ms"`
			} `json:"fields"`
			Target string `json:"target"`
		}{Timestamp: stamp, Level: infoLevel, Target: timingTarget}
		event.Fields.Message = operationFinishedNote
		event.Fields.Operation = operation
		event.Fields.Duration = ms

		b, _ := json.Marshal(event)

		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), string(b))

		return
	}

	_, _ = fmt.Fprintf(
		cmd.ErrOrStderr(),
		"%s  %s %s operation=%s duration_ms=%d\n",
		stamp,
		infoLevel,
		operationFinishedNote,
		operation,
		ms,
	)
}

func writeSlowRecord(cmd *cobra.Command, stamp, operation string, elapsed, threshold time.Duration) {
	ms := elapsed.Milliseconds()
	thresholdMS := threshold.Milliseconds()
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)

	if jsonMode {
		event := struct {
			Timestamp string `json:"timestamp"`
			Level     string `json:"level"`
			Fields    struct {
				Message     string `json:"message"`
				Operation   string `json:"operation"`
				Duration    int64  `json:"duration_ms"`
				ThresholdMS int64  `json:"threshold_ms"`
			} `json:"fields"`
			Target string `json:"target"`
		}{Timestamp: stamp, Level: warnLevel, Target: timingTarget}
		event.Fields.Message = slowOperationNote
		event.Fields.Operation = operation
		event.Fields.Duration = ms
		event.Fields.ThresholdMS = thresholdMS

		b, _ := json.Marshal(event)

		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), string(b))

		return
	}

	_, _ = fmt.Fprintf(
		cmd.ErrOrStderr(),
		"%s  %s %s operation=%s duration_ms=%d threshold_ms=%d\n",
		stamp,
		warnLevel,
		slowOperationNote,
		operation,
		ms,
		thresholdMS,
	)
}
