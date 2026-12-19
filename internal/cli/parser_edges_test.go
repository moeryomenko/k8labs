package cli

import (
	"bytes"
	"errors"
	"os"
	"strings"
	"testing"
)

const (
	parserEdgeConfigRequired      = "error: a value is required for '--config <PATH>' but none was supplied\n\nFor more information, try '--help'."
	parserEdgeOutputRequired      = "error: a value is required for '--output <OUTPUT>' but none was supplied\n  [possible values: table, json]\n\nFor more information, try '--help'."
	parserEdgeOutputWhitespace    = "error: invalid value ' table ' for '--output <OUTPUT>'\n  [possible values: table, json]\n\n  tip: a similar value exists: 'table'\n\nFor more information, try '--help'."
	parserEdgeOutputBogus         = "error: invalid value 'bogus' for '--output <OUTPUT>'\n  [possible values: table, json]\n\nFor more information, try '--help'."
	parserEdgeManifestPathMissing = "error: a value is required for '[PATH]...' but none was supplied\n\nFor more information, try '--help'."
)

const (
	parserEdgeConfigFlag       = "--config"
	parserEdgeConfigEquals     = "--config="
	parserEdgeConfigName       = "k8labs.yaml"
	parserEdgeJSONFlag         = "--json"
	parserEdgeOfflineFlag      = "--offline"
	parserEdgeManifestFlag     = "--manifest"
	parserEdgeManifestPath     = "missing.yaml"
	parserEdgeManifests        = "manifests"
	parserEdgeClusterManifest  = "capi/cluster.yaml"
	parserEdgeAddonsDirFlag    = "--addons-dir"
	parserEdgeAddonsDir        = "capi/addons"
	parserEdgeOutputFlag       = "--output"
	parserEdgeOutputEquals     = "--output="
	parserEdgeOutputTableValue = "table"
	parserEdgeOutputSpaceValue = " table "
	parserEdgeDeepFlag         = "--deep"
	parserEdgeClusterFlag      = "--cluster"
	parserEdgeK8labs           = "k8labs"
	parserEdgeHelpFlag         = "--help"
	parserEdgeVerify           = "verify"
	parserEdgeVerboseShort     = "-v"
	parserEdgeSeparator        = "--"
	parserEdgeMissingValue     = "missing"
	parserEdgeUnexpected       = "unexpected argument"
	parserEdgeBogusValue       = "bogus"
)

func TestValidateArgvFlagsAcceptsRootPersistentAndOwnedLocalFlags(t *testing.T) {
	cases := [][]string{
		{
			parserEdgeConfigFlag, parserEdgeConfigName, quietTestFlag, parserEdgeJSONFlag,
			parserEdgeClusterFlag, parserEdgeK8labs, parserEdgeOfflineFlag, dryRunFlag, validateTestVerb,
		},
		{
			validateTestVerb, parserEdgeConfigFlag, parserEdgeConfigName, quietTestFlag, parserEdgeJSONFlag,
			parserEdgeClusterFlag, parserEdgeK8labs, parserEdgeOfflineFlag, dryRunFlag,
		},
		{
			verboseTestFlag,
			validateTestVerb,
			parserEdgeManifestFlag,
			parserEdgeManifestPath,
			parserEdgeOutputFlag,
			jsonFormat,
			parserEdgeDeepFlag,
		},
		{validateTestVerb, parserEdgeDeepFlag, parserEdgeManifests, parserEdgeOutputFlag, jsonFormat},
		{validateTestVerb, parserEdgeManifestFlag, parserEdgeManifestPath, parserEdgeManifests, parserEdgeClusterManifest},
		{
			validateTestVerb,
			parserEdgeOutputFlag,
			jsonFormat,
			parserEdgeAddonsDirFlag,
			parserEdgeAddonsDir,
			parserEdgeManifests,
			parserEdgeClusterManifest,
		},
		{commandSnapshot, commandList, parserEdgeOutputFlag, jsonFormat},
		{commandImage, commandList, parserEdgeOutputEquals + jsonFormat},
		{commandCluster, commandList, parserEdgeOutputFlag, parserEdgeOutputTableValue},
		{commandCache, parserEdgeVerify, parserEdgeOutputFlag, jsonFormat},
		{parserEdgeOfflineFlag, commandSnapshot, commandList, parserEdgeOutputFlag, jsonFormat},
		{verboseTestFlag, verboseTestFlag, validateTestVerb},
		{parserEdgeVerboseShort, validateTestVerb},
		{validateTestVerb, parserEdgeVerboseShort},
	}

	for _, argv := range cases {
		root := New(&bytes.Buffer{}, &bytes.Buffer{})
		if err := validateArgvFlags(root, argv); err != nil {
			t.Errorf("%v: %v", argv, err)
		}
	}
}

func TestExecuteRejectsMisplacedLocalFlags(t *testing.T) {
	t.Chdir(t.TempDir())

	cases := []struct {
		name string
		argv []string
	}{
		{"manifest before validate", []string{parserEdgeManifestFlag, parserEdgeManifestPath, validateTestVerb}},
		{"addons dir before validate", []string{parserEdgeAddonsDirFlag, parserEdgeMissingValue, validateTestVerb}},
		{"output before snapshot", []string{parserEdgeOutputFlag, jsonFormat, commandSnapshot, commandList}},
		{"deep before validate", []string{parserEdgeDeepFlag, validateTestVerb, parserEdgeManifests}},
		{"output before image", []string{parserEdgeOutputFlag, jsonFormat, commandImage, commandList}},
		{"output before cluster", []string{parserEdgeOutputFlag, jsonFormat, commandCluster, commandList}},
		{"output inside snapshot group", []string{commandSnapshot, parserEdgeOutputFlag, jsonFormat, commandList}},
		{"output inside cluster group", []string{commandCluster, parserEdgeOutputFlag, jsonFormat, commandList}},
		{"output inside cache group", []string{commandCache, parserEdgeOutputFlag, jsonFormat, parserEdgeVerify}},
		{"output before validate", []string{parserEdgeOutputFlag, jsonFormat, validateTestVerb}},
		{
			"manifest before validate manifests",
			[]string{parserEdgeManifestFlag, parserEdgeManifestPath, validateTestVerb, parserEdgeManifests},
		},
		{"output before image status", []string{parserEdgeOutputFlag, jsonFormat, commandImage, commandStatus}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errs bytes.Buffer

			err := Execute(t.Context(), New(&out, &errs), tc.argv)
			if err == nil || ExitCode(err) != 2 || !strings.Contains(err.Error(), parserEdgeUnexpected) {
				t.Fatalf("%v: err=%v exit=%d", tc.argv, err, ExitCode(err))
			}

			if out.Len() != 0 || errs.Len() != 0 {
				t.Fatalf("%v: stdout=%q stderr=%q", tc.argv, out.String(), errs.String())
			}

			var usage UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("%v: error %T is not UsageError", tc.argv, err)
			}
		})
	}
}

func TestExecuteRejectsEmptyConfigValue(t *testing.T) {
	t.Chdir(t.TempDir())

	cases := [][]string{
		{parserEdgeConfigFlag, ""},
		{parserEdgeConfigEquals},
		{parserEdgeConfigFlag, "", validateTestVerb},
		{validateTestVerb, parserEdgeConfigEquals},
		{parserEdgeConfigFlag},
		{validateTestVerb, parserEdgeConfigFlag},
	}

	for _, argv := range cases {
		t.Run(strings.Join(argv, "_"), func(t *testing.T) {
			var out, errs bytes.Buffer

			err := Execute(t.Context(), New(&out, &errs), argv)
			if err == nil || ExitCode(err) != 2 || err.Error() != parserEdgeConfigRequired {
				t.Fatalf("%v: err=%q exit=%d", argv, err, ExitCode(err))
			}

			if out.Len() != 0 || errs.Len() != 0 {
				t.Fatalf("%v: stdout=%q stderr=%q", argv, out.String(), errs.String())
			}
		})
	}
}

func TestExecuteRejectsEmptyAndInvalidOutputValues(t *testing.T) {
	t.Chdir(t.TempDir())

	cases := []struct {
		name string
		argv []string
		want string
	}{
		{"validate empty", []string{validateTestVerb, parserEdgeOutputFlag, ""}, parserEdgeOutputRequired},
		{"validate equals empty", []string{validateTestVerb, parserEdgeOutputEquals}, parserEdgeOutputRequired},
		{"snapshot list empty", []string{commandSnapshot, commandList, parserEdgeOutputFlag, ""}, parserEdgeOutputRequired},
		{
			"cluster list equals empty",
			[]string{commandCluster, commandList, parserEdgeOutputEquals},
			parserEdgeOutputRequired,
		},
		{"image list empty", []string{commandImage, commandList, parserEdgeOutputFlag, ""}, parserEdgeOutputRequired},
		{
			"cache verify equals empty",
			[]string{commandCache, parserEdgeVerify, parserEdgeOutputEquals},
			parserEdgeOutputRequired,
		},
		{"validate missing value", []string{validateTestVerb, parserEdgeOutputFlag}, parserEdgeOutputRequired},
		{
			"validate whitespace",
			[]string{validateTestVerb, parserEdgeOutputFlag, parserEdgeOutputSpaceValue},
			parserEdgeOutputWhitespace,
		},
		{
			"snapshot whitespace",
			[]string{commandSnapshot, commandList, parserEdgeOutputFlag, parserEdgeOutputSpaceValue},
			parserEdgeOutputWhitespace,
		},
		{"validate bogus", []string{validateTestVerb, parserEdgeOutputFlag, parserEdgeBogusValue}, parserEdgeOutputBogus},
		{"agent status empty", []string{commandAgent, commandStatus, parserEdgeOutputFlag, ""}, parserEdgeOutputRequired},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errs bytes.Buffer

			err := Execute(t.Context(), New(&out, &errs), tc.argv)
			if err == nil || ExitCode(err) != 2 || err.Error() != tc.want {
				t.Fatalf("%v: err=%q exit=%d want=%q", tc.argv, err, ExitCode(err), tc.want)
			}

			if out.Len() != 0 || errs.Len() != 0 {
				t.Fatalf("%v: stdout=%q stderr=%q", tc.argv, out.String(), errs.String())
			}
		})
	}
}

func TestExecuteAndCommandRejectEmptyManifestPath(t *testing.T) {
	t.Chdir(t.TempDir())

	cases := [][]string{
		{validateTestVerb, parserEdgeManifests, ""},
		{validateTestVerb, parserEdgeManifests, parserEdgeClusterManifest, ""},
		{validateTestVerb, parserEdgeManifests, parserEdgeSeparator, ""},
	}

	for _, argv := range cases {
		t.Run(strings.Join(argv, "_"), func(t *testing.T) {
			var out, errs bytes.Buffer

			err := Execute(t.Context(), New(&out, &errs), argv)
			if err == nil || ExitCode(err) != 2 || err.Error() != parserEdgeManifestPathMissing {
				t.Fatalf("%v: err=%q exit=%d", argv, err, ExitCode(err))
			}

			if out.Len() != 0 || errs.Len() != 0 {
				t.Fatalf("%v: stdout=%q stderr=%q", argv, out.String(), errs.String())
			}

			var usage UsageError
			if !errors.As(err, &usage) {
				t.Fatalf("%v: error %T is not UsageError", argv, err)
			}

			root := New(&out, &errs)
			root.SetArgs(argv)

			err = root.Execute()
			if err == nil || ExitCode(err) != 2 || err.Error() != parserEdgeManifestPathMissing {
				t.Fatalf("direct %v: err=%q exit=%d", argv, err, ExitCode(err))
			}
		})
	}
}

func TestExecuteExplicitHelpStillSucceeds(t *testing.T) {
	cases := [][]string{
		{parserEdgeHelpFlag},
		{validateTestVerb, parserEdgeHelpFlag},
		{validateTestVerb, parserEdgeManifests, parserEdgeHelpFlag},
	}

	for _, argv := range cases {
		var out, errs bytes.Buffer

		if err := Execute(t.Context(), New(&out, &errs), argv); err != nil {
			t.Fatalf("%v: %v", argv, err)
		}

		if !strings.Contains(out.String(), "Usage:") || errs.Len() != 0 {
			t.Fatalf("%v: stdout=%q stderr=%q", argv, out.String(), errs.String())
		}
	}
}

func TestExecuteMisplacedFlagHasNoCommandEffect(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)

	var out, errs bytes.Buffer

	err := Execute(
		t.Context(),
		New(&out, &errs),
		[]string{parserEdgeOutputFlag, jsonFormat, commandSnapshot, commandList},
	)
	if err == nil || ExitCode(err) != 2 {
		t.Fatalf("err=%v exit=%d", err, ExitCode(err))
	}

	entries, readErr := os.ReadDir(dir)
	if readErr != nil {
		t.Fatal(readErr)
	}

	if len(entries) != 0 || out.Len() != 0 || errs.Len() != 0 {
		t.Fatalf("side effects: entries=%v stdout=%q stderr=%q", entries, out.String(), errs.String())
	}
}
