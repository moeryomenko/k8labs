package operational

import (
	"bytes"
	"encoding/json"
	"errors"
	"os/exec"
	"strings"
	"testing"
)

const (
	legacyTimingSlowEnv       = "K8LABS_SLOW_OPERATION_SECONDS"
	legacyTimingConfigFlag    = "--config"
	legacyTimingQuietFlag     = "--quiet"
	legacyTimingJSONFlag      = "--json"
	legacyTimingClusterVerb   = "cluster"
	legacyTimingListVerb      = "list"
	legacyTimingSlowMarker    = "slow operation"
	legacyTimingSlowPrefix    = "slow operation: cluster list took"
	legacyTimingThresholdZero = "threshold 0ms"
	legacyTimingTarget        = "k8labs::progress::timing"
	legacyTimingWarnLevel     = "WARN"
	legacyTimingOperation     = "cluster list"
)

func runLegacyTimingCLI(t *testing.T, lab legacyLab, envValue string, args ...string) legacyResult {
	t.Helper()

	cmd := exec.CommandContext(t.Context(), legacyBinary(t), args...)
	cmd.Dir = lab.dir

	env := make([]string, 0, len(legacyEnvironment(lab.home))+1)
	for _, entry := range legacyEnvironment(lab.home) {
		name, _, _ := strings.Cut(entry, "=")
		if name == legacyTimingSlowEnv {
			continue
		}

		env = append(env, entry)
	}

	env = append(env, legacyTimingSlowEnv+"="+envValue)
	cmd.Env = env

	var stdout, stderr bytes.Buffer

	cmd.Stdout = &stdout
	cmd.Stderr = &stderr

	err := cmd.Run()
	code := 0

	if err != nil {
		var exit *exec.ExitError

		if !errors.As(err, &exit) {
			t.Fatalf("run %v: %v", args, err)
		}

		code = exit.ExitCode()
	}

	return legacyResult{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

func TestLegacyCLITimingSlowOperationWarning(t *testing.T) {
	lab := newLegacyLab(t)

	t.Run("zero threshold warns under quiet", func(t *testing.T) {
		result := runLegacyTimingCLI(
			t,
			lab,
			"0",
			legacyTimingConfigFlag,
			lab.config,
			legacyTimingQuietFlag,
			legacyTimingClusterVerb,
			legacyTimingListVerb,
		)
		if result.code != 0 {
			t.Fatalf("quiet cluster list exit %d: %s", result.code, result.stderr)
		}

		if !strings.Contains(result.stderr, legacyTimingSlowPrefix) {
			t.Fatalf("slow warning missing: %q", result.stderr)
		}

		if !strings.Contains(result.stderr, legacyTimingThresholdZero) {
			t.Fatalf("threshold missing: %q", result.stderr)
		}
	})

	t.Run("high threshold stays silent", func(t *testing.T) {
		result := runLegacyTimingCLI(
			t,
			lab,
			"3600",
			legacyTimingConfigFlag,
			lab.config,
			legacyTimingQuietFlag,
			legacyTimingClusterVerb,
			legacyTimingListVerb,
		)
		if result.code != 0 || result.stderr != "" ||
			strings.Contains(result.stderr, legacyTimingSlowMarker) {
			t.Fatalf("high threshold exit %d stderr=%q", result.code, result.stderr)
		}
	})

	for _, tc := range []struct {
		name     string
		envValue string
	}{
		{"invalid threshold falls back to default", "invalid"},
		{"negative threshold falls back to default", "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := runLegacyTimingCLI(
				t,
				lab,
				tc.envValue,
				legacyTimingConfigFlag,
				lab.config,
				legacyTimingQuietFlag,
				legacyTimingClusterVerb,
				legacyTimingListVerb,
			)
			if result.code != 0 || result.stderr != "" ||
				strings.Contains(result.stderr, legacyTimingSlowMarker) {
				t.Fatalf("fallback exit %d stderr=%q", result.code, result.stderr)
			}
		})
	}

	t.Run("json mode emits structured warning and plain warning", func(t *testing.T) {
		result := runLegacyTimingCLI(
			t,
			lab,
			"0",
			legacyTimingConfigFlag,
			lab.config,
			legacyTimingJSONFlag,
			legacyTimingClusterVerb,
			legacyTimingListVerb,
		)
		if result.code != 0 {
			t.Fatalf("JSON cluster list exit %d: %s", result.code, result.stderr)
		}

		warnFound := false
		plainFound := false

		for line := range strings.SplitSeq(result.stderr, "\n") {
			if line == "" {
				continue
			}

			if strings.HasPrefix(line, legacyTimingSlowPrefix) {
				plainFound = strings.Contains(line, legacyTimingThresholdZero)

				continue
			}

			if !strings.HasPrefix(line, "{") {
				continue
			}

			var event struct {
				Level  string `json:"level"`
				Target string `json:"target"`
				Fields struct {
					Message     string `json:"message"`
					Operation   string `json:"operation"`
					DurationMS  *int64 `json:"duration_ms"`
					ThresholdMS *int64 `json:"threshold_ms"`
				} `json:"fields"`
			}
			if err := json.Unmarshal([]byte(line), &event); err != nil {
				t.Fatalf("timing event is not JSON: %v (%q)", err, line)
			}

			if event.Level != legacyTimingWarnLevel {
				continue
			}

			warnFound = true

			if event.Target != legacyTimingTarget ||
				event.Fields.Message != legacyTimingSlowMarker ||
				event.Fields.Operation != legacyTimingOperation ||
				event.Fields.DurationMS == nil ||
				event.Fields.ThresholdMS == nil ||
				*event.Fields.ThresholdMS != 0 {
				t.Fatalf("warning event = %+v", event)
			}
		}

		if !warnFound {
			t.Fatalf("WARN event missing: %q", result.stderr)
		}

		if !plainFound {
			t.Fatalf("plain warning line missing: %q", result.stderr)
		}
	})
}
