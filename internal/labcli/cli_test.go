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
		if err = os.WriteFile(filepath.Join(dir, name), data, 0600); err != nil {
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
	for _, args := range [][]string{{"cluster", "up", "--force", "--restore", "fresh"}, {"cluster", "down", "--management-only", "--keep", "2"}, {"cluster", "shutdown", "--force", "-y"}, {"cluster", "kubeconfig", "--stdout"}, {"snapshot", "restore", "2026-10-15T12-00-00Z", "--path", "etcd"}, {"snapshot", "delete", "2026-10-15T12-00-00Z", "--force"}, {"snapshot", "prune", "--keep", "2"}} {
		root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		root.PersistentFlags().String("config", filepath.Join(dir, "k8labs.yaml"), "")
		Register(root)
		root.SetArgs(args)
		if err := root.Execute(); err == nil {
			t.Fatalf("%v unexpectedly executed", args)
		}
		var out bytes.Buffer
		root.SetOut(&out)
		root.SetArgs(append([]string{"--dry-run"}, args...))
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
	for _, args := range [][]string{{"cluster", "up", "--force-fresh", "--restore", "restore"}, {"cluster", "down", "--no-snapshot", "--keep", "2"}, {"cluster", "kubeconfig", "--stdout", "--path", "out"}, {"snapshot", "delete", "2026-13-15T12-00-00Z"}, {"snapshot", "delete", "2026-02-31T12-00-00Z"}} {
		root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		Register(root)
		root.SetArgs(append([]string{"--dry-run"}, args...))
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
		for _, args := range [][]string{{"cluster", "up"}, {"snapshot", "prune"}} {
			root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
			root.PersistentFlags().Bool("dry-run", false, "")
			root.PersistentFlags().String("config", configPath, "")
			root.PersistentFlags().String("cluster", "", "")
			var out bytes.Buffer
			root.SetOut(&out)
			Register(root)
			root.SetArgs(append([]string{"--dry-run", "--cluster", selection}, args...))
			if err := root.Execute(); err == nil || out.Len() != 0 {
				t.Fatalf("selection %q, args %v: err=%v output=%q", selection, args, err, out.String())
			}
		}
	}
}

func TestPruneJSONPreviewFailsWithoutClaimingInventory(t *testing.T) {
	for _, args := range [][]string{{"--json", "--dry-run", "snapshot", "prune"}, {"--dry-run", "snapshot", "prune", "--output", "json"}} {
		root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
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
		root := &cobra.Command{Use: "k8labs", SilenceErrors: true, SilenceUsage: true}
		root.PersistentFlags().Bool("dry-run", false, "")
		Register(root)
		root.SetArgs([]string{"--dry-run", "snapshot", "prune", "--output", format})
		if err := root.Execute(); err == nil || err.Error() != "invalid output format" {
			t.Fatalf("format %q: %v", format, err)
		}
	}
}
