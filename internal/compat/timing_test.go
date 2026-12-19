package compat

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

const timingTestOperation = "cluster list"

func timingTestCommand(t *testing.T, args ...string) (*cobra.Command, *bytes.Buffer) {
	t.Helper()

	var stderr bytes.Buffer

	cmd := &cobra.Command{Use: labName}
	cmd.SetErr(&stderr)
	cmd.Flags().Bool(quietOption, false, "")
	cmd.Flags().Bool(jsonFormat, false, "")

	if err := cmd.Flags().Parse(args); err != nil {
		t.Fatal(err)
	}

	return cmd, &stderr
}

func TestThresholdFrom(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value string
		want  time.Duration
	}{
		{"default empty", "", defaultSlowThreshold},
		{"default whitespace", "   ", defaultSlowThreshold},
		{"zero", "0", 0},
		{"fractional", "2.5", 2500 * time.Millisecond},
		{"invalid", "nonsense", defaultSlowThreshold},
		{"negative", "-1", defaultSlowThreshold},
		{"positive infinity", "inf", defaultSlowThreshold},
		{"negative infinity", "-inf", defaultSlowThreshold},
		{"not a number", "nan", defaultSlowThreshold},
		{"overflow", "1e100", defaultSlowThreshold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := thresholdFrom(tc.value); got != tc.want {
				t.Fatalf("thresholdFrom(%q) = %s, want %s", tc.value, got, tc.want)
			}
		})
	}
}

func TestThresholdFromEnv(t *testing.T) {
	t.Setenv(slowOperationEnv, " 1.5 ")

	if got := thresholdFromEnv(); got != 1500*time.Millisecond {
		t.Fatalf("thresholdFromEnv() = %s, want 1.5s", got)
	}
}

func TestRenderDuration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		elapsed time.Duration
		want    string
	}{
		{"zero", 0, "0ms"},
		{"milliseconds", 340 * time.Millisecond, "340ms"},
		{"seconds", 1250 * time.Millisecond, "1.2s"},
		{"just under a minute", 59*time.Second + 900*time.Millisecond, "59.9s"},
		{"minutes", 125 * time.Second, "2m5s"},
		{"exact minute", time.Minute, "1m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := renderDuration(tc.elapsed); got != tc.want {
				t.Fatalf("renderDuration(%s) = %q, want %q", tc.elapsed, got, tc.want)
			}
		})
	}
}

func TestRenderSlowWarning(t *testing.T) {
	got := renderSlowWarning(timingTestOperation, 1250*time.Millisecond, 250*time.Millisecond)
	want := "slow operation: " + timingTestOperation + " took 1.2s (threshold 250ms)"

	if got != want {
		t.Fatalf("renderSlowWarning() = %q, want %q", got, want)
	}
}

func TestTimingFastOperationHasNoWarning(t *testing.T) {
	t.Setenv(slowOperationEnv, "3600")

	cmd, stderr := timingTestCommand(t)
	Timing(cmd, timingTestOperation, time.Now())

	output := stderr.String()
	if !strings.Contains(output, "  INFO operation finished operation="+timingTestOperation+" duration_ms=") {
		t.Fatalf("info record missing: %q", output)
	}

	if strings.Contains(output, slowOperationNote) {
		t.Fatalf("fast operation warned: %q", output)
	}

	quietCmd, quietStderr := timingTestCommand(t, quietFlag)
	Timing(quietCmd, timingTestOperation, time.Now())

	if quietStderr.Len() != 0 {
		t.Fatalf("quiet fast operation emitted output: %q", quietStderr.String())
	}
}

func TestTimingInvalidThresholdFallsBackToDefault(t *testing.T) {
	t.Setenv(slowOperationEnv, "-1")

	cmd, stderr := timingTestCommand(t, quietFlag)
	Timing(cmd, timingTestOperation, time.Now())

	if stderr.Len() != 0 {
		t.Fatalf("fast operation warned with negative threshold: %q", stderr.String())
	}
}

func TestTimingZeroThresholdQuietEmitsOnlyPlainWarning(t *testing.T) {
	t.Setenv(slowOperationEnv, "0")

	cmd, stderr := timingTestCommand(t, quietFlag)
	Timing(cmd, timingTestOperation, time.Now())

	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if len(lines) != 1 {
		t.Fatalf("quiet slow output lines = %q", lines)
	}

	if !strings.HasPrefix(lines[0], "slow operation: "+timingTestOperation+" took ") ||
		!strings.HasSuffix(lines[0], " (threshold 0ms)") {
		t.Fatalf("quiet slow warning = %q", lines[0])
	}

	for _, forbidden := range []string{infoLevel, warnLevel, `"level"`} {
		if strings.Contains(stderr.String(), forbidden) {
			t.Fatalf("quiet slow output contains %q: %q", forbidden, stderr.String())
		}
	}
}

func TestTimingSlowHumanEmitsInfoWarnAndPlainWarning(t *testing.T) {
	t.Setenv(slowOperationEnv, "0")

	cmd, stderr := timingTestCommand(t)
	Timing(cmd, timingTestOperation, time.Now().Add(-1250*time.Millisecond))

	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("slow human lines = %q", lines)
	}

	timestamp := regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{6}Z`)
	infoPattern := regexp.MustCompile(
		`^(\S+)  INFO operation finished operation=` + regexp.QuoteMeta(timingTestOperation) + ` duration_ms=\d+$`,
	)
	warnPattern := regexp.MustCompile(
		`^(\S+)  WARN slow operation operation=` + regexp.QuoteMeta(timingTestOperation) + ` duration_ms=\d+ threshold_ms=0$`,
	)

	infoMatch := infoPattern.FindStringSubmatch(lines[0])
	if len(infoMatch) != 2 || !timestamp.MatchString(infoMatch[1]) {
		t.Fatalf("info line = %q", lines[0])
	}

	warnMatch := warnPattern.FindStringSubmatch(lines[1])
	if len(warnMatch) != 2 || !timestamp.MatchString(warnMatch[1]) {
		t.Fatalf("warn line = %q", lines[1])
	}

	if !strings.HasPrefix(lines[2], "slow operation: "+timingTestOperation+" took ") ||
		!strings.HasSuffix(lines[2], " (threshold 0ms)") {
		t.Fatalf("plain warning = %q", lines[2])
	}
}

func TestTimingSlowJSONEmitsInfoWarnAndPlainWarning(t *testing.T) {
	t.Setenv(slowOperationEnv, "0")

	cmd, stderr := timingTestCommand(t, jsonFlag)
	Timing(cmd, timingTestOperation, time.Now())

	lines := strings.Split(strings.TrimSuffix(stderr.String(), "\n"), "\n")
	if len(lines) != 3 {
		t.Fatalf("slow JSON lines = %q", lines)
	}

	var info struct {
		Timestamp string `json:"timestamp"`
		Level     string `json:"level"`
		Fields    struct {
			Message   string `json:"message"`
			Operation string `json:"operation"`
			Duration  *int64 `json:"duration_ms"`
		} `json:"fields"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal([]byte(lines[0]), &info); err != nil {
		t.Fatalf("info JSON: %v (%q)", err, lines[0])
	}

	if info.Level != infoLevel || info.Target != timingTarget ||
		info.Fields.Message != operationFinishedNote || info.Fields.Operation != timingTestOperation ||
		info.Fields.Duration == nil {
		t.Fatalf("info event = %+v", info)
	}

	if !strings.HasPrefix(
		lines[0],
		`{"timestamp":"`+info.Timestamp+`","level":"INFO","fields":{"message":"operation finished","operation":"`+timingTestOperation+`","duration_ms":`,
	) {
		t.Fatalf("info field order = %q", lines[0])
	}

	var warning struct {
		Timestamp string `json:"timestamp"`
		Level     string `json:"level"`
		Fields    struct {
			Message     string `json:"message"`
			Operation   string `json:"operation"`
			Duration    *int64 `json:"duration_ms"`
			ThresholdMS *int64 `json:"threshold_ms"`
		} `json:"fields"`
		Target string `json:"target"`
	}
	if err := json.Unmarshal([]byte(lines[1]), &warning); err != nil {
		t.Fatalf("warn JSON: %v (%q)", err, lines[1])
	}

	if warning.Level != warnLevel || warning.Target != timingTarget ||
		warning.Fields.Message != slowOperationNote || warning.Fields.Operation != timingTestOperation ||
		warning.Fields.Duration == nil || warning.Fields.ThresholdMS == nil ||
		*warning.Fields.ThresholdMS != 0 {
		t.Fatalf("warn event = %+v", warning)
	}

	if !strings.HasPrefix(
		lines[1],
		`{"timestamp":"`+warning.Timestamp+`","level":"WARN","fields":{"message":"slow operation","operation":"`+timingTestOperation+`","duration_ms":`,
	) || !strings.Contains(lines[1], `,"threshold_ms":0},"target":"`+timingTarget+`"}`) {
		t.Fatalf("warn field order = %q", lines[1])
	}

	if info.Timestamp != warning.Timestamp {
		t.Fatalf("timestamps differ: info=%q warn=%q", info.Timestamp, warning.Timestamp)
	}

	if !strings.HasPrefix(lines[2], "slow operation: "+timingTestOperation+" took ") ||
		!strings.HasSuffix(lines[2], " (threshold 0ms)") {
		t.Fatalf("plain warning = %q", lines[2])
	}
}

func TestTimingFractionalEnvThreshold(t *testing.T) {
	t.Setenv(slowOperationEnv, "0.25")

	cmd, stderr := timingTestCommand(t, quietFlag)
	Timing(cmd, timingTestOperation, time.Now().Add(-time.Second))

	output := stderr.String()
	if !strings.Contains(output, "(threshold 250ms)") {
		t.Fatalf("fractional threshold warning = %q", output)
	}
}
