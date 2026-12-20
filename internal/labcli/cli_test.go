package labcli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func TestPlansAndFailClosed(t *testing.T) {
	dir := t.TempDir()

	for _, name := range []string{"k8labs.yaml", "versions.lock.yaml"} {
		data, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	lock, err := os.ReadFile(filepath.Join(dir, "versions.lock.yaml"))
	if err != nil {
		t.Fatal(err)
	}

	digest, err := lockfile.Digest(lock)
	if err != nil {
		t.Fatal(err)
	}

	for _, args := range [][]string{{commandCluster, "up", forceFlag, restoreFlag, "fresh"}, {commandCluster, commandDown, "--management-only", keepFlag, "2"}, {commandCluster, shutdownCommand, forceFlag, "-y"}, {commandCluster, commandKubeconfig, stdoutFlag}, {commandSnapshot, restoreCommand, "2026-10-15T12-00-00Z", pathFlag, "etcd"}, {commandSnapshot, deleteAction, "2026-10-15T12-00-00Z", forceFlag}, {commandSnapshot, pruneCommand, keepFlag, "2"}} {
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		root.PersistentFlags().String("config", filepath.Join(dir, "k8labs.yaml"), "")
		Register(root)
		root.SetArgs(args)

		if err := root.Execute(); err == nil {
			t.Fatalf("%v unexpectedly executed", args)
		}

		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(append([]string{dryRunFlag}, args...))

		if err := root.Execute(); err != nil {
			t.Fatalf("%v: %v", args, err)
		}

		if !strings.Contains(out.String(), "Inventory was not inspected") {
			t.Fatalf("missing qualification: %s", out.String())
		}

		if !strings.Contains(out.String(), digest) {
			t.Fatalf("missing canonical lock digest: %s", out.String())
		}
	}
}

func TestInvalidPlanInputs(t *testing.T) {
	for _, args := range [][]string{{commandCluster, "up", "--force-fresh", restoreFlag, restoreCommand}, {commandCluster, commandDown, "--no-snapshot", keepFlag, "2"}, {commandCluster, commandKubeconfig, stdoutFlag, pathFlag, sampleOutputPath}, {commandSnapshot, deleteAction, invalidMonthSnapshot}, {commandSnapshot, deleteAction, invalidDaySnapshot}} {
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		Register(root)
		root.SetArgs(append([]string{dryRunFlag}, args...))

		if err := root.Execute(); err == nil {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestDryRunRejectsExplicitEmptyOrUnknownCluster(t *testing.T) {
	configPath, err := filepath.Abs("../../k8labs.yaml")
	if err != nil {
		t.Fatal(err)
	}

	for _, selection := range []string{"", "missing"} {
		for _, args := range [][]string{{commandCluster, "up"}, {commandSnapshot, pruneCommand}} {
			root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
			root.PersistentFlags().Bool("dry-run", false, "")
			root.PersistentFlags().String("config", configPath, "")
			root.PersistentFlags().String(commandCluster, "", "")

			var out bytes.Buffer
			root.SetOut(&out)
			Register(root)
			root.SetArgs(append([]string{dryRunFlag, clusterFlag, selection}, args...))

			if err := root.Execute(); err == nil || out.Len() != 0 {
				t.Fatalf("selection %q, args %v: err=%v output=%q", selection, args, err, out.String())
			}
		}
	}
}

func TestPruneJSONPreviewFailsWithoutClaimingInventory(t *testing.T) {
	for _, args := range [][]string{{"--json", dryRunFlag, commandSnapshot, pruneCommand}, {dryRunFlag, commandSnapshot, pruneCommand, outputFlag, "json"}} {
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		root.PersistentFlags().Bool("json", false, "")

		var out bytes.Buffer
		root.SetOut(&out)
		Register(root)
		root.SetArgs(args)

		if err := root.Execute(); err == nil || err.Error() != "JSON preview unavailable" || out.Len() != 0 {
			t.Fatalf("args=%v err=%v output=%q", args, err, out.String())
		}
	}
}

func TestPruneRejectsInvalidOutputFormats(t *testing.T) {
	for _, format := range []string{"table json", " table", "json ", " ", bogusValue} {
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		Register(root)
		root.SetArgs([]string{dryRunFlag, commandSnapshot, pruneCommand, outputFlag, format})

		if err := root.Execute(); err == nil || err.Error() != "invalid output format" {
			t.Fatalf("format %q: %v", format, err)
		}
	}
}

const (
	sampleSnapshotID = "2026-10-15T12-00-00Z"
	forceFreshFlag   = "--force-fresh"
)

func copyFixtureConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()

	for _, name := range []string{"k8labs.yaml", "versions.lock.yaml"} {
		data, err := os.ReadFile(filepath.Join("..", "..", name))
		if err != nil {
			t.Fatal(err)
		}

		if err = os.WriteFile(filepath.Join(dir, name), data, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	return filepath.Join(dir, "k8labs.yaml")
}

func executePreviewCLI(t *testing.T, configPath string, args ...string) (string, error) {
	t.Helper()

	root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
	root.PersistentFlags().Bool("dry-run", false, "")
	root.PersistentFlags().Bool("json", false, "")
	root.PersistentFlags().String("cluster", "", "")
	root.PersistentFlags().String("config", configPath, "")

	var out bytes.Buffer
	root.SetOut(&out)
	Register(root)
	root.SetArgs(args)
	err := root.Execute()

	return out.String(), err
}

func TestRetentionOverridesRejectZeroAndNegativeKeep(t *testing.T) {
	cases := []struct {
		name string
		args []string
		want string
	}{
		{
			"down keep zero",
			[]string{dryRunFlag, commandCluster, commandDown, keepFlag, "0"},
			greaterThanZeroText,
		},
		{
			"down keep zero without dry run",
			[]string{commandCluster, commandDown, keepFlag, "0"},
			greaterThanZeroText,
		},
		{
			"prune keep zero",
			[]string{dryRunFlag, commandSnapshot, pruneCommand, keepFlag, "0"},
			greaterThanZeroText,
		},
		{
			"prune keep zero without dry run",
			[]string{commandSnapshot, pruneCommand, keepFlag, "0"},
			greaterThanZeroText,
		},
		{
			"down negative keep",
			[]string{dryRunFlag, commandCluster, commandDown, keepFlag, "-1"},
			"invalid",
		},
		{
			"prune negative keep",
			[]string{dryRunFlag, commandSnapshot, pruneCommand, keepFlag, "-1"},
			"invalid",
		},
		{
			"down no-snapshot keep conflict",
			[]string{dryRunFlag, commandCluster, commandDown, "--no-snapshot", keepFlag, "2"},
			"retention cannot be set",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			out, err := executePreviewCLI(t, "", tc.args...)
			if err == nil {
				t.Fatalf("args=%v unexpectedly succeeded: %s", tc.args, out)
			}

			if !strings.Contains(err.Error(), tc.want) || out != "" {
				t.Fatalf("args=%v err=%v out=%q", tc.args, err, out)
			}
		})
	}

	out, err := executePreviewCLI(t, "", dryRunFlag, commandSnapshot, pruneCommand, keepFlag, "0")
	if err == nil || err.Error() != zeroKeepError || out != "" {
		t.Fatalf("prune keep zero: err=%v out=%q", err, out)
	}
}

func TestClusterUpRestoreFlagValidation(t *testing.T) {
	config := copyFixtureConfig(t)

	valid := [][]string{
		{dryRunFlag, commandCluster, "up"},
		{dryRunFlag, commandCluster, "up", restoreFlag, restorePrompt},
		{dryRunFlag, commandCluster, "up", restoreFlag, restoreRestore},
		{dryRunFlag, commandCluster, "up", restoreFlag, restoreFresh},
		{dryRunFlag, commandCluster, "up", forceFreshFlag},
		{dryRunFlag, commandCluster, "up", forceFreshFlag, restoreFlag, restoreFresh},
		{dryRunFlag, commandCluster, "up", fromSnapshotFlag, sampleSnapshotID},
		{dryRunFlag, commandCluster, "up", fromSnapshotFlag, sampleSnapshotID, restoreFlag, restoreRestore},
	}
	for _, args := range valid {
		out, err := executePreviewCLI(t, config, args...)
		if err != nil || !strings.Contains(out, "Plan: cluster up") {
			t.Fatalf("args=%v err=%v out=%q", args, err, out)
		}
	}

	invalid := []struct {
		name string
		args []string
		want string
	}{
		{
			"empty snapshot",
			[]string{dryRunFlag, commandCluster, "up", fromSnapshotFlag, ""},
			invalidSnapshotIDError,
		},
		{
			"empty snapshot without dry run",
			[]string{commandCluster, "up", fromSnapshotFlag, ""},
			invalidSnapshotIDError,
		},
		{
			"malformed snapshot",
			[]string{dryRunFlag, commandCluster, "up", fromSnapshotFlag, "not-a-snapshot"},
			invalidSnapshotIDError,
		},
		{
			"impossible date",
			[]string{dryRunFlag, commandCluster, "up", fromSnapshotFlag, invalidDaySnapshot},
			invalidSnapshotIDError,
		},
		{
			"invalid month",
			[]string{dryRunFlag, commandCluster, "up", fromSnapshotFlag, invalidMonthSnapshot},
			invalidSnapshotIDError,
		},
		{
			"force fresh with snapshot",
			[]string{dryRunFlag, commandCluster, "up", forceFreshFlag, fromSnapshotFlag, sampleSnapshotID},
			contradictoryRestoreError,
		},
		{
			"force fresh with restore mode",
			[]string{dryRunFlag, commandCluster, "up", forceFreshFlag, restoreFlag, restoreRestore},
			contradictoryRestoreError,
		},
		{
			"force fresh with explicit prompt",
			[]string{dryRunFlag, commandCluster, "up", forceFreshFlag, restoreFlag, restorePrompt},
			contradictoryRestoreError,
		},
		{
			"snapshot with fresh restore",
			[]string{dryRunFlag, commandCluster, "up", fromSnapshotFlag, sampleSnapshotID, restoreFlag, restoreFresh},
			contradictoryRestoreError,
		},
		{
			"snapshot with explicit prompt",
			[]string{dryRunFlag, commandCluster, "up", fromSnapshotFlag, sampleSnapshotID, restoreFlag, restorePrompt},
			contradictoryRestoreError,
		},
		{
			"unknown restore mode",
			[]string{dryRunFlag, commandCluster, "up", restoreFlag, "maybe"},
			invalidRestoreModeError,
		},
		{
			"empty restore mode",
			[]string{dryRunFlag, commandCluster, "up", restoreFlag, ""},
			invalidRestoreModeError,
		},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			out, err := executePreviewCLI(t, config, tc.args...)
			if err == nil || err.Error() != tc.want || out != "" {
				t.Fatalf("args=%v err=%v out=%q want %q", tc.args, err, out, tc.want)
			}
		})
	}
}

func TestSnapshotRestorePathAndIdentifierValidation(t *testing.T) {
	config := copyFixtureConfig(t)
	missing := filepath.Join(t.TempDir(), "missing.yaml")

	for _, path := range []string{restorePathEtcd, restorePathCheck, restorePathKindRecreate} {
		args := []string{dryRunFlag, commandSnapshot, restoreCommand, sampleSnapshotID, pathFlag, path}

		out, err := executePreviewCLI(t, config, args...)
		if err != nil || !strings.Contains(out, "Plan: snapshot restore") {
			t.Fatalf("path=%q err=%v out=%q", path, err, out)
		}
	}

	if out, err := executePreviewCLI(t, config, dryRunFlag, commandSnapshot, restoreCommand, sampleSnapshotID); err != nil ||
		out == "" {
		t.Fatalf("default restore path err=%v out=%q", err, out)
	}

	for _, path := range []string{"", bogusValue, "Etcd", "kind_recreate"} {
		args := []string{dryRunFlag, commandSnapshot, restoreCommand, sampleSnapshotID, pathFlag, path}

		out, err := executePreviewCLI(t, missing, args...)
		if err == nil || err.Error() != invalidRestorePathError || out != "" {
			t.Fatalf("path=%q err=%v out=%q", path, err, out)
		}
	}

	for _, id := range []string{
		"",
		"not-a-snapshot",
		invalidDaySnapshot,
		invalidMonthSnapshot,
		"2026-10-15T12-00-00",
	} {
		for _, command := range []string{deleteAction, restoreCommand} {
			args := []string{dryRunFlag, commandSnapshot, command, id}

			out, err := executePreviewCLI(t, config, args...)
			if err == nil || err.Error() != invalidSnapshotIDError || out != "" {
				t.Fatalf("command=%s id=%q err=%v out=%q", command, id, err, out)
			}
		}
	}

	for _, command := range []string{deleteAction, restoreCommand} {
		out, err := executePreviewCLI(t, config, commandSnapshot, command, "not-a-snapshot")
		if err == nil || err.Error() != invalidSnapshotIDError || out != "" {
			t.Fatalf("command=%s live validation err=%v out=%q", command, err, out)
		}
	}
}

func TestKubeconfigAndPruneOutputValidation(t *testing.T) {
	config := copyFixtureConfig(t)
	missing := filepath.Join(t.TempDir(), "missing.yaml")

	validKubeconfig := [][]string{
		{dryRunFlag, commandCluster, commandKubeconfig, stdoutFlag},
		{dryRunFlag, commandCluster, commandKubeconfig, pathFlag, sampleOutputPath},
	}
	for _, args := range validKubeconfig {
		out, err := executePreviewCLI(t, config, args...)
		if err != nil || !strings.Contains(out, "Plan: cluster kubeconfig") {
			t.Fatalf("args=%v err=%v out=%q", args, err, out)
		}
	}

	for _, args := range [][]string{
		{dryRunFlag, commandCluster, commandKubeconfig, stdoutFlag, pathFlag, sampleOutputPath},
		{dryRunFlag, commandCluster, commandKubeconfig, stdoutFlag, pathFlag, ""},
	} {
		out, err := executePreviewCLI(t, missing, args...)
		if err == nil || err.Error() != "stdout and path are mutually exclusive" || out != "" {
			t.Fatalf("args=%v err=%v out=%q", args, err, out)
		}
	}

	for _, format := range []string{"", bogusValue, "table json", " table"} {
		args := []string{dryRunFlag, commandSnapshot, pruneCommand, outputFlag, format}

		out, err := executePreviewCLI(t, missing, args...)
		if err == nil || err.Error() != invalidOutputFormatError || out != "" {
			t.Fatalf("format=%q err=%v out=%q", format, err, out)
		}
	}

	for _, args := range [][]string{
		{dryRunFlag, commandSnapshot, pruneCommand, outputFlag, outputJSON},
		{commandSnapshot, pruneCommand, outputFlag, outputJSON},
	} {
		out, err := executePreviewCLI(t, missing, args...)
		if err == nil || err.Error() != jsonPreviewUnavailable || out != "" {
			t.Fatalf("args=%v err=%v out=%q", args, err, out)
		}
	}

	out, err := executePreviewCLI(t, config, dryRunFlag, commandSnapshot, pruneCommand, outputFlag, outputTable)
	if err != nil || !strings.Contains(out, "Retention:") {
		t.Fatalf("table output err=%v out=%q", err, out)
	}
}

func TestLifecyclePreviewsRejectJSONAndInvalidClusterSelections(t *testing.T) {
	config := copyFixtureConfig(t)

	commands := [][]string{
		{commandCluster, "up"},
		{commandCluster, commandDown},
		{commandCluster, shutdownCommand},
		{commandCluster, commandKubeconfig},
		{commandSnapshot, restoreCommand, sampleSnapshotID},
		{commandSnapshot, deleteAction, sampleSnapshotID},
		{commandSnapshot, pruneCommand},
	}
	for _, command := range commands {
		name := strings.Join(command, "_")
		t.Run(name+"_json", func(t *testing.T) {
			args := append([]string{dryRunFlag, "--json"}, command...)

			out, err := executePreviewCLI(t, config, args...)
			if err == nil || err.Error() != jsonPreviewUnavailable || out != "" {
				t.Fatalf("args=%v err=%v out=%q", args, err, out)
			}
		})
		t.Run(name+"_empty_cluster", func(t *testing.T) {
			args := append([]string{dryRunFlag, clusterFlag, ""}, command...)

			out, err := executePreviewCLI(t, config, args...)
			if err == nil || err.Error() != `validation error: unknown cluster ""; defined clusters: k8labs` || out != "" {
				t.Fatalf("args=%v err=%v out=%q", args, err, out)
			}
		})
		t.Run(name+"_unknown_cluster", func(t *testing.T) {
			args := append([]string{dryRunFlag, clusterFlag, "missing"}, command...)

			out, err := executePreviewCLI(t, config, args...)
			if err == nil || err.Error() != `validation error: unknown cluster "missing"; defined clusters: k8labs` ||
				out != "" {
				t.Fatalf("args=%v err=%v out=%q", args, err, out)
			}
		})
	}
}
