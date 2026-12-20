package labcli

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

type recordedTiming struct {
	operation string
	started   time.Time
	calls     int
}

func timingPreviewRoot(
	t *testing.T,
	configPath string,
	timing TimingFunc,
) (root *cobra.Command, stdout, stderr *bytes.Buffer) {
	t.Helper()

	stdout = &bytes.Buffer{}
	stderr = &bytes.Buffer{}

	root = &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(stdout)
	root.SetErr(stderr)
	root.PersistentFlags().Bool("dry-run", false, "")
	root.PersistentFlags().Bool("json", false, "")
	root.PersistentFlags().String("cluster", "", "")
	root.PersistentFlags().String("config", configPath, "")
	RegisterWithTiming(root, timing)

	return root, stdout, stderr
}

func TestRegisterWithTimingReportsLifecyclePreviews(t *testing.T) {
	config := copyFixtureConfig(t)
	cases := []struct {
		name           string
		args           []string
		outputContains string
	}{
		{"cluster up", []string{dryRunFlag, commandCluster, "up"}, "Plan: cluster up"},
		{"cluster down", []string{dryRunFlag, commandCluster, commandDown}, "Plan: cluster down"},
		{"cluster shutdown", []string{dryRunFlag, commandCluster, shutdownCommand}, "Plan: cluster shutdown"},
		{"cluster kubeconfig", []string{dryRunFlag, commandCluster, commandKubeconfig}, "Plan: cluster kubeconfig"},
		{
			"snapshot restore",
			[]string{dryRunFlag, commandSnapshot, restoreCommand, sampleSnapshotID},
			"Plan: snapshot restore",
		},
		{"snapshot delete", []string{dryRunFlag, commandSnapshot, deleteAction, sampleSnapshotID}, "Plan: snapshot delete"},
		{"snapshot prune", []string{dryRunFlag, commandSnapshot, pruneCommand}, "Plan: snapshot prune"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorded := &recordedTiming{}

			root, stdout, stderr := timingPreviewRoot(t, config, func(_ *cobra.Command, operation string, started time.Time) {
				recorded.operation = operation
				recorded.started = started
				recorded.calls++
			})
			root.SetArgs(tc.args)

			if err := root.Execute(); err != nil {
				t.Fatalf("execute %v: %v", tc.args, err)
			}

			if recorded.calls != 1 || recorded.operation != tc.name || recorded.started.IsZero() ||
				recorded.started.After(time.Now().Add(time.Second)) {
				t.Fatalf("timing = %+v", recorded)
			}

			if !strings.Contains(stdout.String(), tc.outputContains) {
				t.Fatalf("stdout = %q, want %q", stdout.String(), tc.outputContains)
			}

			if stderr.Len() != 0 {
				t.Fatalf("stderr = %q", stderr.String())
			}
		})
	}
}

func TestRegisterWithoutTimingKeepsLifecyclePreviewsQuiet(t *testing.T) {
	config := copyFixtureConfig(t)

	var stdout, stderr bytes.Buffer

	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.PersistentFlags().Bool("dry-run", false, "")
	root.PersistentFlags().Bool("json", false, "")
	root.PersistentFlags().String("cluster", "", "")
	root.PersistentFlags().String("config", config, "")
	Register(root)
	root.SetArgs([]string{dryRunFlag, commandSnapshot, pruneCommand})

	if err := root.Execute(); err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(stdout.String(), "Plan: snapshot prune") ||
		strings.Contains(stdout.String(), "operation finished") {
		t.Fatalf("stdout = %q", stdout.String())
	}

	if stderr.Len() != 0 {
		t.Fatalf("stderr = %q", stderr.String())
	}
}

func TestRegisterWithTimingReportsValidationErrorsButNotParseErrors(t *testing.T) {
	config := copyFixtureConfig(t)

	for _, tc := range []struct {
		name      string
		args      []string
		wantError string
		wantCalls int
	}{
		{
			name:      "keep zero",
			args:      []string{dryRunFlag, commandSnapshot, pruneCommand, keepFlag, "0"},
			wantError: zeroKeepError,
			wantCalls: 1,
		},
		{
			name:      "explicit empty cluster",
			args:      []string{dryRunFlag, clusterFlag, "", commandSnapshot, pruneCommand},
			wantError: `validation error: unknown cluster ""; defined clusters: k8labs`,
			wantCalls: 1,
		},
		{
			name:      "missing positional argument",
			args:      []string{dryRunFlag, commandSnapshot, deleteAction},
			wantError: "accepts 1 arg(s), received 0",
			wantCalls: 0,
		},
		{
			name:      "invalid keep flag",
			args:      []string{dryRunFlag, commandSnapshot, pruneCommand, keepFlag, "abc"},
			wantError: "invalid argument",
			wantCalls: 0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recorded := &recordedTiming{}

			root, stdout, _ := timingPreviewRoot(t, config, func(_ *cobra.Command, operation string, _ time.Time) {
				recorded.operation = operation
				recorded.calls++
			})
			root.SetArgs(tc.args)

			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), tc.wantError) {
				t.Fatalf("err = %v, want %q", err, tc.wantError)
			}

			if recorded.calls != tc.wantCalls {
				t.Fatalf("timing calls = %d, want %d (%+v)", recorded.calls, tc.wantCalls, recorded)
			}

			if tc.wantCalls == 1 && recorded.operation != "snapshot prune" {
				t.Fatalf("operation = %q", recorded.operation)
			}

			if stdout.Len() != 0 {
				t.Fatalf("stdout = %q", stdout.String())
			}
		})
	}
}
