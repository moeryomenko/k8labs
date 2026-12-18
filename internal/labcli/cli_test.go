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
	for _, args := range [][]string{{commandCluster, "up", forceFlag, "--restore", "fresh"}, {commandCluster, "down", "--management-only", keepFlag, "2"}, {commandCluster, "shutdown", forceFlag, "-y"}, {commandCluster, "kubeconfig", "--stdout"}, {commandSnapshot, "restore", "2026-10-15T12-00-00Z", "--path", "etcd"}, {commandSnapshot, deleteAction, "2026-10-15T12-00-00Z", forceFlag}, {commandSnapshot, pruneCommand, keepFlag, "2"}} {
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
	for _, args := range [][]string{{commandCluster, "up", "--force-fresh", "--restore", "restore"}, {commandCluster, "down", "--no-snapshot", keepFlag, "2"}, {commandCluster, "kubeconfig", "--stdout", "--path", "out"}, {commandSnapshot, deleteAction, "2026-13-15T12-00-00Z"}, {commandSnapshot, deleteAction, "2026-02-31T12-00-00Z"}} {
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
			root.SetArgs(append([]string{dryRunFlag, "--cluster", selection}, args...))
			if err := root.Execute(); err == nil || out.Len() != 0 {
				t.Fatalf("selection %q, args %v: err=%v output=%q", selection, args, err, out.String())
			}
		}
	}
}

func TestPruneJSONPreviewFailsWithoutClaimingInventory(t *testing.T) {
	for _, args := range [][]string{{"--json", dryRunFlag, commandSnapshot, pruneCommand}, {dryRunFlag, commandSnapshot, pruneCommand, "--output", "json"}} {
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
	for _, format := range []string{"table json", " table", "json ", " ", "bogus"} {
		root := &cobra.Command{Use: labName, SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		Register(root)
		root.SetArgs([]string{dryRunFlag, commandSnapshot, pruneCommand, "--output", format})
		if err := root.Execute(); err == nil || err.Error() != "invalid output format" {
			t.Fatalf("format %q: %v", format, err)
		}
	}
}
