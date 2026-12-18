// Package labcli exposes lifecycle planning without performing lifecycle writes.
package labcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func validSnapshot(s string) bool {
	const layout = "2006-01-02T15-04-05Z"
	parsed, err := time.Parse(layout, s)
	return err == nil && parsed.Format(layout) == s
}

// Register attaches unqualified lifecycle operations to existing command groups.
func Register(root *cobra.Command) {
	group := func(name string) *cobra.Command {
		for _, c := range root.Commands() {
			if c.Name() == name {
				return c
			}
		}
		c := &cobra.Command{Use: name}
		root.AddCommand(c)
		return c
	}
	cluster, snapshot := group(commandCluster), group(commandSnapshot)
	add := func(parent *cobra.Command, name string, args cobra.PositionalArgs, steps string) *cobra.Command {
		for _, c := range parent.Commands() {
			if c.Name() == name {
				return c
			}
		}
		c := &cobra.Command{Use: name, Args: args}
		c.RunE = func(c *cobra.Command, args []string) error {
			if f := c.Root().PersistentFlags().Lookup("json"); f != nil && f.Value.String() == trueText {
				return errors.New("JSON preview unavailable")
			}
			local := c.Flags().Lookup("dry-run")
			global := c.Root().PersistentFlags().Lookup("dry-run")
			if (local == nil || local.Value.String() != trueText) && (global == nil || global.Value.String() != trueText) {
				return fmt.Errorf("%s %s requires a qualified lifecycle adapter", parent.Name(), name)
			}
			if parent.Name() == commandSnapshot && len(args) > 0 && !validSnapshot(args[0]) {
				return errors.New("invalid snapshot ID")
			}
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			value := func(n string) string {
				f := c.Root().PersistentFlags().Lookup(n)
				if f == nil {
					return ""
				}
				return f.Value.String()
			}
			cfg, path, err := config.Discover(value("config"), cwd)
			if err != nil {
				return err
			}
			clusterName := value(commandCluster)
			if f := c.Root().PersistentFlags().Lookup(commandCluster); f != nil && f.Changed && clusterName == "" {
				return errors.New("validation error: explicit cluster is empty")
			}
			if clusterName == "" {
				clusterName = cfg.DefaultCluster
			}
			cluster, ok := cfg.Clusters[clusterName]
			if !ok {
				return fmt.Errorf("unknown cluster %q", clusterName)
			}
			workloadName := cluster.CAPIName
			if workloadName == "" {
				workloadName = clusterName
			}
			lockPath := cfg.Management.LockFile
			if !filepath.IsAbs(lockPath) {
				lockPath = filepath.Join(filepath.Dir(path), lockPath)
			}
			lf, err := os.Open(lockPath)
			if err != nil {
				return fmt.Errorf("read versions lock: %w", err)
			}
			lock, err := io.ReadAll(io.LimitReader(lf, (1<<20)+1))
			_ = lf.Close()
			if err != nil {
				return err
			}
			if len(lock) > 1<<20 {
				return errors.New("versions lock too large")
			}
			lockDigest, err := lockfile.Digest(lock)
			if err != nil {
				return fmt.Errorf("invalid versions lock: %w", err)
			}
			workers := uint64(0)
			for _, w := range cluster.Workers {
				workers += uint64(w.Replicas)
			}
			flags := []string{}
			c.LocalNonPersistentFlags().Visit(func(f *pflag.Flag) { flags = append(flags, "--"+f.Name+"="+f.Value.String()) })
			decision := ""
			switch parent.Name() + " " + name {
			case "cluster up":
				mode, _ := c.Flags().GetString("restore")
				snap, _ := c.Flags().GetString("from-snapshot")
				fresh, _ := c.Flags().GetBool("force-fresh")
				decision = fmt.Sprintf("Restore policy: %s; snapshot: %s; force fresh: %t", mode, snap, fresh)
			case "cluster down":
				mgmt, _ := c.Flags().GetBool("management-only")
				noSnap, _ := c.Flags().GetBool("no-snapshot")
				scope := "management and workload"
				if mgmt {
					scope = "management only"
				}
				take := cfg.Snapshots.OnDown == commandSnapshot && !noSnap
				keep := cluster.Retention.Keep
				if c.Flags().Changed("keep") {
					v, _ := c.Flags().GetUint("keep")
					keep = uint64(v)
				}
				decision = fmt.Sprintf("Scope: %s; snapshot: %t; retention: %d", scope, take, keep)
			case "snapshot restore":
				path, _ := c.Flags().GetString("path")
				id := "current"
				if len(args) > 0 {
					id = args[0]
				}
				decision = fmt.Sprintf("Snapshot: %s; strategy: %s", id, path)
			case "snapshot delete":
				decision = "Snapshot: " + args[0]
			case "snapshot prune":
				keep := cluster.Retention.Keep
				if c.Flags().Changed("keep") {
					v, _ := c.Flags().GetUint("keep")
					keep = uint64(v)
				}
				decision = fmt.Sprintf("Retention: %d; eligible snapshots unknown until inventory", keep)
			}
			_, err = fmt.Fprintf(c.OutOrStdout(), "Plan: %s %s\nManagement: %s; workload: %s/%s; workers: %d\nVersions lock SHA256: %s\nArguments: %s %s\n%s\n%s\nPrerequisites: explicit isolated inventory, verified ownership and fresh observations. Inventory was not inspected; no changes made.\n", parent.Name(), name, cfg.Management.Name, cluster.Namespace, workloadName, workers, lockDigest, strings.Join(args, " "), strings.Join(flags, " "), decision, steps)
			return err
		}
		parent.AddCommand(c)
		return c
	}
	up := add(cluster, "up", cobra.NoArgs, "Inspect management and workload inventory; choose fresh creation or a verified snapshot; converge providers and wait for readiness.")
	up.Flags().Bool("force-fresh", false, "recreate instead of restoring")
	up.Flags().Bool("force", false, "reapply manifests")
	up.Flags().String("from-snapshot", "", "snapshot to restore")
	up.Flags().String("restore", "prompt", "prompt, restore, or fresh")
	up.Flags().BoolP("yes", "y", false, "skip confirmation")
	original := up.RunE
	up.RunE = func(c *cobra.Command, args []string) error {
		mode, _ := c.Flags().GetString("restore")
		if mode != "prompt" && mode != "restore" && mode != "fresh" {
			return errors.New("invalid restore mode")
		}
		fresh, _ := c.Flags().GetBool("force-fresh")
		snap, _ := c.Flags().GetString("from-snapshot")
		if fresh && (snap != "" || mode == "restore") || snap != "" && mode == "fresh" {
			return errors.New("contradictory restore options")
		}
		if snap != "" && !validSnapshot(snap) {
			return errors.New("invalid snapshot ID")
		}
		return original(c, args)
	}
	down := add(cluster, "down", cobra.NoArgs, "Inspect ownership and dependencies; snapshot selected planes unless disabled; stop the selected workloads and verify state.")
	down.Flags().Bool("management-only", false, "snapshot management only")
	down.Flags().Bool("no-snapshot", false, "discard state without snapshot")
	down.Flags().Uint("keep", 0, "snapshot retention")
	down.Flags().BoolP("yes", "y", false, "skip confirmation")
	originalDown := down.RunE
	down.RunE = func(c *cobra.Command, args []string) error {
		noSnap, _ := c.Flags().GetBool("no-snapshot")
		if noSnap && c.Flags().Changed("keep") {
			return errors.New("retention cannot be set when snapshots are disabled")
		}
		return originalDown(c, args)
	}
	shutdown := add(cluster, "shutdown", cobra.NoArgs, "Inspect owned cluster and snapshots; verify dependencies; delete owned resources and verify removal.")
	shutdown.Flags().Bool("force", false, "force deletion")
	shutdown.Flags().BoolP("yes", "y", false, "skip confirmation")
	kubeconfig := add(cluster, "kubeconfig", cobra.NoArgs, "Inspect the workload identity and export destination; obtain and verify its admin kubeconfig.")
	kubeconfig.Flags().String("path", "", "output path")
	kubeconfig.Flags().Bool("stdout", false, "print instead of writing")
	originalKubeconfig := kubeconfig.RunE
	kubeconfig.RunE = func(c *cobra.Command, args []string) error {
		stdout, _ := c.Flags().GetBool("stdout")
		if stdout && c.Flags().Changed("path") {
			return errors.New("stdout and path are mutually exclusive")
		}
		return originalKubeconfig(c, args)
	}
	restore := add(snapshot, "restore", cobra.MaximumNArgs(1), "Select and verify snapshot metadata and checksums; inspect management identity; restore using the selected strategy and verify readiness.")
	restore.Flags().String("path", "kind-recreate", "etcd, check, or kind-recreate")
	restore.Flags().BoolP("yes", "y", false, "skip confirmation")
	originalRestore := restore.RunE
	restore.RunE = func(c *cobra.Command, args []string) error {
		path, _ := c.Flags().GetString("path")
		if path != "etcd" && path != "check" && path != "kind-recreate" {
			return errors.New("invalid restore path")
		}
		return originalRestore(c, args)
	}
	deleteCmd := add(snapshot, deleteAction, cobra.ExactArgs(1), "Inspect the selected snapshot, ownership and dependent overlays; remove only after checks and verify absence.")
	deleteCmd.Flags().BoolP("yes", "y", false, "skip confirmation")
	deleteCmd.Flags().Bool("force", false, "allow dependent overlays")
	prune := add(snapshot, pruneCommand, cobra.NoArgs, "Inspect isolated snapshot inventory and retention; identify eligible snapshots and dependent overlays; verify removals.")
	prune.Flags().Uint("keep", 0, "snapshot retention")
	prune.Flags().String("output", "", "table or json")
	originalPrune := prune.RunE
	prune.RunE = func(c *cobra.Command, args []string) error {
		output, _ := c.Flags().GetString("output")
		if output != "" && output != "table" && output != "json" {
			return errors.New("invalid output format")
		}
		if output == "json" {
			return errors.New("JSON preview unavailable")
		}
		return originalPrune(c, args)
	}
}
