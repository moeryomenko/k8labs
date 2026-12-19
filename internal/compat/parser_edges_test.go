package compat

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

const (
	parserCompatConfigRequired   = "error: a value is required for '--config <PATH>' but none was supplied\n\nFor more information, try '--help'."
	parserCompatOutputRequired   = "error: a value is required for '--output <OUTPUT>' but none was supplied\n  [possible values: table, json]\n\nFor more information, try '--help'."
	parserCompatOutputWhitespace = "error: invalid value ' table ' for '--output <OUTPUT>'\n  [possible values: table, json]\n\n  tip: a similar value exists: 'table'\n\nFor more information, try '--help'."
	parserCompatOutputBogus      = "error: invalid value 'bogus' for '--output <OUTPUT>'\n  [possible values: table, json]\n\nFor more information, try '--help'."
	parserCompatPathRequired     = "error: a value is required for '[PATH]...' but none was supplied\n\nFor more information, try '--help'."
)

const (
	parserCompatWhitespaceValue = " table "
	parserCompatClusterManifest = "capi/cluster.yaml"
)

func runCompatParserArgs(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()

	var out, errs bytes.Buffer

	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&out)
	root.SetErr(&errs)
	Register(root)
	root.SetArgs(args)

	return out.String(), errs.String(), root.Execute()
}

func TestCompatRejectsEmptyFlagValues(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{"config empty", []string{quietFlag, configFlag, ""}, parserCompatConfigRequired},
		{"config equals empty", []string{configFlag + "="}, parserCompatConfigRequired},
		{"config missing value", []string{configFlag}, parserCompatConfigRequired},
		{"output empty", []string{quietFlag, commandCluster, commandList, outputFlagName, ""}, parserCompatOutputRequired},
		{"output equals empty", []string{commandCluster, commandList, outputFlagName + "="}, parserCompatOutputRequired},
		{"output missing value", []string{commandValidate, outputFlagName}, parserCompatOutputRequired},
		{
			"snapshot list output empty",
			[]string{commandSnapshot, commandList, outputFlagName, ""},
			parserCompatOutputRequired,
		},
		{
			"image list output equals empty",
			[]string{commandImage, commandList, outputFlagName + "="},
			parserCompatOutputRequired,
		},
		{
			"validate output whitespace",
			[]string{commandValidate, outputFlagName, parserCompatWhitespaceValue},
			parserCompatOutputWhitespace,
		},
		{
			"snapshot list output whitespace",
			[]string{commandSnapshot, commandList, outputFlagName, parserCompatWhitespaceValue},
			parserCompatOutputWhitespace,
		},
		{"validate output bogus", []string{commandValidate, outputFlagName, bogusInput}, parserCompatOutputBogus},
		{"manifest path empty", []string{quietFlag, commandValidate, validateManifestsCommand, ""}, parserCompatPathRequired},
		{
			"manifest second path empty",
			[]string{commandValidate, validateManifestsCommand, parserCompatClusterManifest, ""},
			parserCompatPathRequired,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, stderr, err := runCompatParserArgs(t, tc.args...)
			if err == nil || err.Error() != tc.want {
				t.Fatalf("err=%q want=%q", err, tc.want)
			}

			if out != "" || stderr != "" {
				t.Fatalf("stdout=%q stderr=%q", out, stderr)
			}
		})
	}
}

func TestCompatManifestPathFailureMarksUsage(t *testing.T) {
	_, _, err := runCompatParserArgs(t, commandValidate, validateManifestsCommand, "")

	var marker interface{ Usage() }

	if !errors.As(err, &marker) {
		t.Fatalf("error %T does not implement usage marker", err)
	}
}

func TestCompatMissingConfigValueDoesNotLoadConfiguration(t *testing.T) {
	out, stderr, err := runCompatParserArgs(t, quietFlag, configFlag, "")

	if err == nil || err.Error() != parserCompatConfigRequired {
		t.Fatalf("err=%q", err)
	}

	if out != "" || stderr != "" || strings.Contains(out, "Configuration valid") {
		t.Fatalf("stdout=%q stderr=%q", out, stderr)
	}
}
