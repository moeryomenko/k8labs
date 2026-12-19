// Package labcli exposes lifecycle planning without performing lifecycle writes.
package labcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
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

// TimingFunc reports how long one legacy lifecycle command took.
type TimingFunc func(*cobra.Command, string, time.Time)

type timedCommand struct {
	cmd       *cobra.Command
	operation string
}

// Register attaches unqualified lifecycle operations to existing command groups.
func Register(root *cobra.Command) { RegisterWithTiming(root, nil) }

// RegisterWithTiming attaches lifecycle operations and reports their timing.
func RegisterWithTiming(root *cobra.Command, timing TimingFunc) {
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

	var timed []timedCommand

	add := func(parent *cobra.Command, name string, args cobra.PositionalArgs, steps string) *cobra.Command {
		cmd := addLifecycleCommand(parent, name, args, steps)
		timed = append(timed, timedCommand{cmd: cmd, operation: parent.Name() + " " + name})

		return cmd
	}
	up := add(
		cluster,
		"up",
		cobra.NoArgs,
		"Inspect management and workload inventory; choose fresh creation or a verified snapshot; converge providers and wait for readiness.",
	)
	up.Flags().Bool("force-fresh", false, "recreate instead of restoring")
	up.Flags().Bool("force", false, "reapply manifests")
	up.Flags().String("from-snapshot", "", "snapshot to restore")
	up.Flags().String("restore", restorePrompt, "prompt, restore, or fresh")
	up.Flags().BoolP("yes", "y", false, "skip confirmation")
	original := up.RunE
	up.RunE = func(c *cobra.Command, args []string) error {
		mode, _ := c.Flags().GetString("restore")
		if !validRestoreMode(mode) {
			return errors.New(invalidRestoreModeError)
		}

		if err := validateRestoreFlags(c, mode); err != nil {
			return err
		}

		return original(c, args)
	}
	down := add(
		cluster,
		"down",
		cobra.NoArgs,
		"Inspect ownership and dependencies; snapshot selected planes unless disabled; stop the selected workloads and verify state.",
	)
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

		if err := validateKeepOverride(c); err != nil {
			return err
		}

		return originalDown(c, args)
	}
	shutdown := add(
		cluster,
		"shutdown",
		cobra.NoArgs,
		"Inspect owned cluster and snapshots; verify dependencies; delete owned resources and verify removal.",
	)
	shutdown.Flags().Bool("force", false, "force deletion")
	shutdown.Flags().BoolP("yes", "y", false, "skip confirmation")
	registerInspectionCommands(cluster, snapshot, add)
	instrumentLifecycleCommands(timing, timed)
}

func instrumentLifecycleCommands(timing TimingFunc, commands []timedCommand) {
	if timing == nil {
		return
	}

	for _, entry := range commands {
		cmd := entry.cmd
		original := cmd.RunE
		operation := entry.operation
		cmd.RunE = func(c *cobra.Command, args []string) error {
			started := time.Now()
			defer timing(c, operation, started)

			return original(c, args)
		}
	}
}

func validRestoreMode(mode string) bool {
	return mode == restorePrompt || mode == restoreRestore || mode == restoreFresh
}

func validateRestoreFlags(c *cobra.Command, mode string) error {
	fresh, _ := c.Flags().GetBool("force-fresh")
	snap, _ := c.Flags().GetString("from-snapshot")
	snapSet := c.Flags().Changed("from-snapshot") || snap != ""

	restoreSet := c.Flags().Changed("restore")
	if contradictoryRestoreFlags(fresh, snapSet, mode, restoreSet) {
		return errors.New(contradictoryRestoreError)
	}

	if snapSet && !validSnapshot(snap) {
		return errors.New(invalidSnapshotIDError)
	}

	return nil
}

func contradictoryRestoreFlags(fresh, snapSet bool, mode string, restoreSet bool) bool {
	promptConflict := restoreSet && mode == restorePrompt
	if fresh && (snapSet || mode == restoreRestore || promptConflict) {
		return true
	}

	return snapSet && (mode == restoreFresh || promptConflict)
}

func validateKeepOverride(c *cobra.Command) error {
	if !c.Flags().Changed("keep") {
		return nil
	}

	keep, _ := c.Flags().GetUint("keep")
	if keep == 0 {
		return errors.New(zeroKeepError)
	}

	return nil
}

func addLifecycleCommand(parent *cobra.Command, name string, args cobra.PositionalArgs, steps string) *cobra.Command {
	for _, c := range parent.Commands() {
		if c.Name() == name {
			return c
		}
	}

	c := &cobra.Command{Use: name, Args: args}
	c.RunE = func(c *cobra.Command, args []string) error { return runLifecycleCommand(parent, name, steps, c, args) }
	parent.AddCommand(c)

	return c
}

func runLifecycleCommand(parent *cobra.Command, name, steps string, c *cobra.Command, args []string) error {
	if err := rejectPreviewJSON(c); err != nil {
		return err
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

	clusterName, cluster, err := selectPreviewCluster(c, cfg)
	if err != nil {
		return err
	}

	if err := validatePreviewTarget(parent, name, c, args); err != nil {
		return err
	}

	workloadName := cluster.CAPIName
	if workloadName == "" {
		workloadName = clusterName
	}

	lockDigest, err := previewLockDigest(cfg.Management.LockFile, path)
	if err != nil {
		return err
	}

	workers := uint64(0)
	for _, w := range cluster.Workers {
		workers += uint64(w.Replicas)
	}

	flags := []string{}

	c.LocalNonPersistentFlags().Visit(func(f *pflag.Flag) { flags = append(flags, "--"+f.Name+"="+f.Value.String()) })
	decision := describeLifecycleDecision(parent, name, c, args, cfg, cluster)
	_, err = fmt.Fprintf(
		c.OutOrStdout(),
		"Plan: %s %s\nManagement: %s; workload: %s/%s; workers: %d\nVersions lock SHA256: %s\nArguments: %s %s\n%s\n%s\nPrerequisites: explicit isolated inventory, verified ownership and fresh observations. Inventory was not inspected; no changes made.\n",
		parent.Name(),
		name,
		cfg.Management.Name,
		cluster.Namespace,
		workloadName,
		workers,
		lockDigest,
		strings.Join(args, " "),
		strings.Join(flags, " "),
		decision,
		steps,
	)

	return err
}

func previewLockDigest(lockPath, configPath string) (string, error) {
	if !filepath.IsAbs(lockPath) {
		lockPath = filepath.Join(filepath.Dir(configPath), lockPath)
	}

	lf, err := os.Open(lockPath)
	if err != nil {
		return "", fmt.Errorf("read versions lock: %w", err)
	}

	lock, err := io.ReadAll(io.LimitReader(lf, (1<<20)+1))
	_ = lf.Close()

	if err != nil {
		return "", err
	}

	if len(lock) > 1<<20 {
		return "", errors.New("versions lock too large")
	}

	digest, err := lockfile.Digest(lock)
	if err != nil {
		return "", fmt.Errorf("invalid versions lock: %w", err)
	}

	return digest, nil
}

func selectPreviewCluster(
	c *cobra.Command,
	cfg config.Config,
) (selectedName string, selected config.Cluster, resultErr error) {
	f := c.Root().PersistentFlags().Lookup(commandCluster)

	clusterName := ""
	if f != nil {
		clusterName = f.Value.String()
	}

	if clusterName == "" && (f == nil || !f.Changed) {
		clusterName = cfg.DefaultCluster
	}

	cluster, ok := cfg.Clusters[clusterName]
	if !ok {
		names := make([]string, 0, len(cfg.Clusters))
		for name := range cfg.Clusters {
			names = append(names, name)
		}

		sort.Strings(names)

		return "", config.Cluster{}, fmt.Errorf(
			"validation error: unknown cluster %q; defined clusters: %s",
			clusterName,
			strings.Join(names, ", "),
		)
	}

	return clusterName, cluster, nil
}

func describeLifecycleDecision(
	parent *cobra.Command,
	name string,
	c *cobra.Command,
	args []string,
	cfg config.Config,
	cluster config.Cluster,
) string {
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
		keep := previewRetention(c, cluster.Retention.Keep)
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
		keep := previewRetention(c, configuredRetention(cfg, cluster))
		decision = fmt.Sprintf("Retention: %d; eligible snapshots unknown until inventory", keep)
	}

	return decision
}

// configuredRetention mirrors the legacy retention policy: the global
// snapshots.retention.keep applies unless the cluster names a non-default keep.
func configuredRetention(cfg config.Config, cluster config.Cluster) uint64 {
	if cluster.Retention.Keep != defaultRetentionKeep {
		return cluster.Retention.Keep
	}

	return cfg.Snapshots.Retention.Keep
}

func previewRetention(c *cobra.Command, configured uint64) uint64 {
	if c.Flags().Changed("keep") {
		value, _ := c.Flags().GetUint("keep")
		return uint64(value)
	}

	return configured
}

func rejectPreviewJSON(c *cobra.Command) error {
	f := c.Root().PersistentFlags().Lookup("json")
	if f != nil && f.Value.String() == trueText {
		return errors.New(jsonPreviewUnavailable)
	}

	return nil
}

func validatePreviewTarget(parent *cobra.Command, name string, c *cobra.Command, args []string) error {
	if parent.Name() == commandSnapshot && len(args) > 0 && !validSnapshot(args[0]) {
		return errors.New(invalidSnapshotIDError)
	}

	if !previewDryRun(c) {
		return fmt.Errorf("%s %s requires a qualified lifecycle adapter", parent.Name(), name)
	}

	return nil
}

func previewDryRun(c *cobra.Command) bool {
	local := c.Flags().Lookup("dry-run")
	global := c.Root().PersistentFlags().Lookup("dry-run")

	return (local != nil && local.Value.String() == trueText) ||
		(global != nil && global.Value.String() == trueText)
}

func registerInspectionCommands(
	cluster, snapshot *cobra.Command,
	add func(parent *cobra.Command, name string, args cobra.PositionalArgs, steps string) *cobra.Command,
) {
	kubeconfig := add(
		cluster,
		"kubeconfig",
		cobra.NoArgs,
		"Inspect the workload identity and export destination; obtain and verify its admin kubeconfig.",
	)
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
	restore := add(
		snapshot,
		"restore",
		cobra.MaximumNArgs(1),
		"Select and verify snapshot metadata and checksums; inspect management identity; restore using the selected strategy and verify readiness.",
	)
	restore.Flags().String("path", restorePathKindRecreate, "etcd, check, or kind-recreate")
	restore.Flags().BoolP("yes", "y", false, "skip confirmation")
	originalRestore := restore.RunE
	restore.RunE = func(c *cobra.Command, args []string) error {
		path, _ := c.Flags().GetString("path")
		if path != restorePathEtcd && path != restorePathCheck && path != restorePathKindRecreate {
			return errors.New(invalidRestorePathError)
		}

		return originalRestore(c, args)
	}
	deleteCmd := add(
		snapshot,
		deleteAction,
		cobra.ExactArgs(1),
		"Inspect the selected snapshot, ownership and dependent overlays; remove only after checks and verify absence.",
	)
	deleteCmd.Flags().BoolP("yes", "y", false, "skip confirmation")
	deleteCmd.Flags().Bool("force", false, "allow dependent overlays")

	prune := add(
		snapshot,
		pruneCommand,
		cobra.NoArgs,
		"Inspect isolated snapshot inventory and retention; identify eligible snapshots and dependent overlays; verify removals.",
	)
	prune.Flags().Uint("keep", 0, "snapshot retention")
	prune.Flags().String("output", "", "table or json")
	originalPrune := prune.RunE
	prune.RunE = func(c *cobra.Command, args []string) error {
		if err := validatePruneRequest(c); err != nil {
			return err
		}

		return originalPrune(c, args)
	}
}

func validatePruneRequest(c *cobra.Command) error {
	output, _ := c.Flags().GetString("output")
	if c.Flags().Changed("output") && output != outputTable && output != outputJSON {
		return errors.New(invalidOutputFormatError)
	}

	if output == outputJSON {
		return errors.New(jsonPreviewUnavailable)
	}

	return validateKeepOverride(c)
}
