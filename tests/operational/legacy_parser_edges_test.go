package operational

import (
	"strings"
	"testing"
)

const (
	parserEdgeConfigRequired      = "error: a value is required for '--config <PATH>' but none was supplied\n\nFor more information, try '--help'.\n"
	parserEdgeOutputRequired      = "error: a value is required for '--output <OUTPUT>' but none was supplied\n  [possible values: table, json]\n\nFor more information, try '--help'.\n"
	parserEdgeOutputWhitespaceTip = "error: invalid value ' table ' for '--output <OUTPUT>'\n  [possible values: table, json]\n\n  tip: a similar value exists: 'table'\n\nFor more information, try '--help'.\n"
	parserEdgeOutputBogus         = "error: invalid value 'bogus' for '--output <OUTPUT>'\n  [possible values: table, json]\n\nFor more information, try '--help'.\n"
	parserEdgePathRequired        = "error: a value is required for '[PATH]...' but none was supplied\n\nFor more information, try '--help'.\n"
)

const (
	parserEdgeImageCommand      = "image"
	parserEdgeManifests         = "manifests"
	parserEdgeMissingManifest   = "missing.yaml"
	parserEdgeClusterManifest   = "capi/cluster.yaml"
	parserEdgeDeepFlag          = "--deep"
	parserEdgeConfigEquals      = "--config="
	parserEdgeOutputEquals      = "--output="
	parserEdgeTimeoutFlag       = "--timeout"
	parserEdgeTimeoutValue      = "5"
	parserEdgeMissingValue      = "missing"
	parserEdgeWhitespaceValue   = " table "
	parserEdgeBogusValue        = "bogus"
	parserEdgeUnexpected        = "unexpected argument"
	parserEdgeOperationFinished = "operation finished"
)

func TestLegacyCLIRejectsMisplacedLocalFlags(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"manifest before validate", []string{legacyManifestFlag, parserEdgeMissingManifest, legacyValidateCmd}},
		{"addons dir before validate", []string{legacyAddonsDirFlag, parserEdgeMissingValue, legacyValidateCmd}},
		{"output before snapshot", []string{legacyOutputFlag, legacyJSONFormat, legacySnapshotCommand, legacyListCommand}},
		{"deep before validate", []string{parserEdgeDeepFlag, legacyValidateCmd, parserEdgeManifests}},
		{"output before image", []string{legacyOutputFlag, legacyJSONFormat, parserEdgeImageCommand, legacyListCommand}},
		{"output before cluster", []string{legacyOutputFlag, legacyJSONFormat, legacyTimingClusterVerb, legacyListCommand}},
		{"output in snapshot group", []string{legacySnapshotCommand, legacyOutputFlag, legacyJSONFormat, legacyListCommand}},
		{"output in cluster group", []string{legacyTimingClusterVerb, legacyOutputFlag, legacyJSONFormat, legacyListCommand}},
		{"output in cache group", []string{legacyCacheCommand, legacyOutputFlag, legacyJSONFormat, legacyVerifyCommand}},
		{
			"timeout before agent health",
			[]string{parserEdgeTimeoutFlag, parserEdgeTimeoutValue, legacyAgentCommand, "health"},
		},
		{
			"manifest before validate manifests",
			[]string{legacyManifestFlag, parserEdgeMissingManifest, legacyValidateCmd, parserEdgeManifests},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newLegacyLab(t)
			result := runLegacyCLI(t, lab, lab.dir, tc.args...)

			if result.code != 2 {
				t.Fatalf("exit %d, want 2; stdout=%q stderr=%q", result.code, result.stdout, result.stderr)
			}

			if result.stdout != "" {
				t.Fatalf("stdout = %q, want empty", result.stdout)
			}

			if !strings.Contains(result.stderr, parserEdgeUnexpected) ||
				strings.Contains(result.stderr, parserEdgeOperationFinished) {
				t.Fatalf("stderr = %q", result.stderr)
			}
		})
	}
}

func TestLegacyCLIRejectsEmptyConfigValue(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"empty value", []string{legacyConfigFlag, ""}},
		{"equals empty", []string{parserEdgeConfigEquals}},
		{"empty before validate", []string{legacyConfigFlag, "", legacyValidateCmd}},
		{"equals empty before validate", []string{parserEdgeConfigEquals, legacyValidateCmd}},
		{"empty before cluster list", []string{legacyConfigFlag, "", legacyTimingClusterVerb, legacyListCommand}},
		{"validate equals empty", []string{legacyValidateCmd, parserEdgeConfigEquals}},
		{"missing value", []string{legacyConfigFlag}},
		{"validate missing value", []string{legacyValidateCmd, legacyConfigFlag}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newLegacyLab(t)
			result := runLegacyCLI(t, lab, lab.dir, tc.args...)

			if result.code != 2 || result.stdout != "" || result.stderr != parserEdgeConfigRequired {
				t.Fatalf(
					"exit %d stdout=%q stderr=%q, want exit 2 and %q",
					result.code,
					result.stdout,
					result.stderr,
					parserEdgeConfigRequired,
				)
			}
		})
	}
}

func TestLegacyCLIRejectsEmptyAndInvalidOutputValues(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"validate empty", []string{legacyValidateCmd, legacyOutputFlag, ""}, parserEdgeOutputRequired},
		{"validate equals empty", []string{legacyValidateCmd, parserEdgeOutputEquals}, parserEdgeOutputRequired},
		{"validate missing value", []string{legacyValidateCmd, legacyOutputFlag}, parserEdgeOutputRequired},
		{
			"snapshot list empty",
			[]string{legacySnapshotCommand, legacyListCommand, legacyOutputFlag, ""},
			parserEdgeOutputRequired,
		},
		{
			"cluster list equals empty",
			[]string{legacyTimingClusterVerb, legacyListCommand, parserEdgeOutputEquals},
			parserEdgeOutputRequired,
		},
		{
			"cache verify equals empty",
			[]string{legacyCacheCommand, legacyVerifyCommand, parserEdgeOutputEquals},
			parserEdgeOutputRequired,
		},
		{
			"image list empty",
			[]string{parserEdgeImageCommand, legacyListCommand, legacyOutputFlag, ""},
			parserEdgeOutputRequired,
		},
		{"agent status empty", []string{legacyAgentCommand, legacyStatus, legacyOutputFlag, ""}, parserEdgeOutputRequired},
		{
			"validate whitespace",
			[]string{legacyValidateCmd, legacyOutputFlag, parserEdgeWhitespaceValue},
			parserEdgeOutputWhitespaceTip,
		},
		{
			"snapshot whitespace",
			[]string{legacySnapshotCommand, legacyListCommand, legacyOutputFlag, parserEdgeWhitespaceValue},
			parserEdgeOutputWhitespaceTip,
		},
		{"validate bogus", []string{legacyValidateCmd, legacyOutputFlag, parserEdgeBogusValue}, parserEdgeOutputBogus},
		{
			"snapshot bogus",
			[]string{legacySnapshotCommand, legacyListCommand, legacyOutputFlag, parserEdgeBogusValue},
			parserEdgeOutputBogus,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newLegacyLab(t)
			result := runLegacyCLI(t, lab, lab.dir, tc.args...)

			if result.code != 2 || result.stdout != "" || result.stderr != tc.want {
				t.Fatalf(
					"exit %d stdout=%q stderr=%q, want exit 2 and %q",
					result.code,
					result.stdout,
					result.stderr,
					tc.want,
				)
			}
		})
	}
}

func TestLegacyCLIRejectsEmptyManifestPathPositional(t *testing.T) {
	cases := []struct {
		name string
		args []string
	}{
		{"sole empty path", []string{legacyQuietFlag, legacyValidateCmd, parserEdgeManifests, ""}},
		{
			"trailing empty path",
			[]string{legacyQuietFlag, legacyValidateCmd, parserEdgeManifests, parserEdgeClusterManifest, ""},
		},
		{"empty path after separator", []string{legacyQuietFlag, legacyValidateCmd, parserEdgeManifests, "--", ""}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			lab := newLegacyLab(t)
			result := runLegacyCLI(t, lab, lab.dir, tc.args...)

			if result.code != 2 || result.stdout != "" || result.stderr != parserEdgePathRequired {
				t.Fatalf(
					"exit %d stdout=%q stderr=%q, want exit 2 and %q",
					result.code,
					result.stdout,
					result.stderr,
					parserEdgePathRequired,
				)
			}
		})
	}
}
