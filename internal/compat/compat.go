// Package compat exposes legacy CLI commands as their Go implementations qualify.
package compat

import (
	"encoding/json"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/config"
)

type listEntry struct {
	Name              string `json:"name"`
	Default           bool   `json:"default"`
	Namespace         string `json:"namespace"`
	CAPIName          string `json:"capi_name"`
	KubernetesVersion string `json:"kubernetes_version"`
	Workers           uint64 `json:"workers"`
	Manifest          string `json:"manifest"`
}

func selectedCluster(cmd *cobra.Command, c config.Config) (string, error) {
	name, _ := cmd.Flags().GetString(commandCluster)
	if name == "" && cmd.Flags().Changed(commandCluster) {
		return "", fmt.Errorf("validation error: explicit cluster is empty")
	}

	if name == "" {
		name = c.DefaultCluster
	}

	if _, ok := c.Clusters[name]; !ok {
		names := make([]string, 0, len(c.Clusters))
		for n := range c.Clusters {
			names = append(names, n)
		}

		sort.Strings(names)

		return "", fmt.Errorf("validation error: unknown cluster %q; defined clusters: %s", name, strings.Join(names, ", "))
	}

	return name, nil
}

func list(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "cluster list", started)

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	explicit, _ := cmd.Flags().GetString("config")

	c, configPath, err := config.Discover(explicit, cwd)
	if err != nil {
		return err
	}

	debugConfigLoaded(cmd, configPath, len(c.Clusters))

	if _, err := selectedCluster(cmd, c); err != nil {
		return err
	}

	names := make([]string, 0, len(c.Clusters))
	for name := range c.Clusters {
		names = append(names, name)
	}

	sort.Strings(names)

	entries := make([]listEntry, 0, len(names))
	for _, name := range names {
		cl := c.Clusters[name]

		manifest, err := resolveLegacyPath(cl.Manifest, cwd)
		if err != nil {
			return err
		}

		var workers uint64
		for _, w := range cl.Workers {
			workers += uint64(w.Replicas)
		}

		entries = append(
			entries,
			listEntry{
				name,
				name == c.DefaultCluster,
				cl.Namespace,
				cl.CAPIObjectName(name),
				cl.KubernetesVersion,
				workers,
				manifest,
			},
		)
	}

	return printImageList(cmd, entries)
}

func printImageList(cmd *cobra.Command, entries []listEntry) error {
	output, _ := cmd.Flags().GetString("output")

	wantJSON, _ := cmd.Flags().GetBool(jsonFormat)
	if output != "" && output != tableFormat && output != jsonFormat {
		return fmt.Errorf("invalid output %q", output)
	}

	return writeCompatibilityList(cmd, entries, output, wantJSON)
}

func writeCompatibilityList(cmd *cobra.Command, entries []listEntry, output string, wantJSON bool) error {
	if output == jsonFormat || wantJSON {
		b, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			return err
		}

		if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(b)); err != nil {
			return err
		}

		return nil
	}

	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%d cluster(s) configured:\n", len(entries)); err != nil {
		return err
	}

	for _, e := range entries {
		marker := "  "
		if e.Default {
			marker = "* "
		}

		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  %s%s (%s/%s) kubernetes %s workers %d\n      manifest: %s\n", marker, e.Name, e.Namespace, e.CAPIName, e.KubernetesVersion, e.Workers, e.Manifest); err != nil {
			return err
		}
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), "* marks default_cluster"); err != nil {
		return err
	}

	return nil
}

// Timing emits the legacy operation timing record unless quiet mode is active.
func Timing(cmd *cobra.Command, operation string, started time.Time) {
	timing(cmd, operation, started)
}

func timing(cmd *cobra.Command, operation string, started time.Time) {
	quiet, _ := cmd.Flags().GetBool("quiet")
	if quiet {
		return
	}

	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
	stamp := time.Now().UTC().Format("2006-01-02T15:04:05.000000Z")
	ms := time.Since(started).Milliseconds()

	if jsonMode {
		event := struct {
			Timestamp string `json:"timestamp"`
			Level     string `json:"level"`
			Fields    struct {
				Message   string `json:"message"`
				Operation string `json:"operation"`
				Duration  int64  `json:"duration_ms"`
			} `json:"fields"`
			Target string `json:"target"`
		}{Timestamp: stamp, Level: infoLevel, Target: "k8labs::progress::timing"}
		event.Fields.Message = "operation finished"
		event.Fields.Operation = operation
		event.Fields.Duration = ms
		b, _ := json.Marshal(event)
		_, _ = fmt.Fprintln(cmd.ErrOrStderr(), string(b))

		return
	}

	_, _ = fmt.Fprintf(
		cmd.ErrOrStderr(),
		"%s  INFO operation finished operation=%s duration_ms=%d\n",
		stamp,
		operation,
		ms,
	)
}

// Register installs qualified read-only commands. Other legacy operations remain
// absent until their complete behavior and safety contracts have been ported.
func Register(root *cobra.Command) {
	installOutputErrors(root)

	if root.PersistentFlags().Lookup("config") == nil {
		root.PersistentFlags().String("config", "", "path to configuration")
	}

	registerCompatibilityCommands(root)

	snapshotGroup := &cobra.Command{Use: commandSnapshot, Short: "Inspect snapshots"}
	snapList := &cobra.Command{Use: commandList, Short: "List snapshots", Args: cobra.NoArgs, RunE: listSnapshots}
	outputFlag(snapList.Flags())
	snapshotGroup.AddCommand(snapList)
	snapshotGroup.AddCommand(
		&cobra.Command{
			Use:   "verify [snapshot]",
			Short: "Verify snapshot checksums",
			Args:  cobra.MaximumNArgs(1),
			RunE:  verifySnapshots,
		},
	)
	root.AddCommand(snapshotGroup)

	cacheGroup := &cobra.Command{Use: commandCache, Short: "Inspect the artifact cache"}
	verify := &cobra.Command{Use: verifyCommand, Short: "Verify the cache", Args: cobra.NoArgs, RunE: verifyCache}
	outputFlag(verify.Flags())
	cacheGroup.AddCommand(verify)

	populate := &cobra.Command{Use: "populate", Args: cobra.NoArgs, RunE: populateCache}
	populate.Flags().String("source-dir", "", "verified local mirror directory")
	populate.Flags().String("isolated-root", "", "explicit isolated cache root")
	populate.Flags().Bool("force", false, "force refresh (unsupported)")
	cacheGroup.AddCommand(populate)

	prune := &cobra.Command{Use: "prune", Args: cobra.NoArgs, RunE: pruneCache}
	prune.Flags().String("isolated-root", "", "explicit isolated cache root")
	cacheGroup.AddCommand(prune)
	root.AddCommand(cacheGroup)

	imageGroup := &cobra.Command{Use: commandImage, Short: "Inspect workload images"}
	for _, entry := range []struct {
		name string
		fn   func(*cobra.Command, []string) error
	}{{commandList, imageList}, {commandStatus, imageStatus}} {
		cmd := &cobra.Command{Use: entry.name, Args: cobra.NoArgs, RunE: entry.fn}
		outputFlag(cmd.Flags())
		imageGroup.AddCommand(cmd)
	}

	root.AddCommand(imageGroup)

	validator := &cobra.Command{Use: commandValidate, Args: cobra.NoArgs, RunE: validateConfigured}
	validator.PersistentFlags().Bool("deep", false, "check host inputs")
	validator.PersistentFlags().String("addons-dir", "", "addon manifests")
	outputFlag(validator.PersistentFlags())
	validator.Flags().String("manifest", "", "manifest path")
	validator.AddCommand(&cobra.Command{Use: "manifests [paths...]", Args: cobra.ArbitraryArgs, RunE: validateManifests})
	root.AddCommand(validator)
}

func registerCompatibilityCommands(root *cobra.Command) {
	if root.PersistentFlags().Lookup(jsonFormat) == nil {
		root.PersistentFlags().Bool(jsonFormat, false, "emit JSON")
	}

	if root.PersistentFlags().Lookup("quiet") == nil {
		root.PersistentFlags().Bool("quiet", false, "only print errors")
	}

	if root.PersistentFlags().Lookup(commandCluster) == nil {
		root.PersistentFlags().String(commandCluster, "", "configured cluster")
	}

	if root.PersistentFlags().Lookup("dry-run") == nil {
		root.PersistentFlags().Bool("dry-run", false, "report without mutation")
	}

	if root.PersistentFlags().Lookup("offline") == nil {
		root.PersistentFlags().Bool("offline", false, "disable network access")
	}

	if root.PersistentFlags().Lookup("verbose") == nil {
		root.PersistentFlags().CountP("verbose", "v", "increase verbosity")
	}

	root.MarkFlagsMutuallyExclusive("quiet", "verbose")

	cluster := &cobra.Command{Use: commandCluster, Short: "Manage workload clusters"}
	cmd := &cobra.Command{Use: commandList, Short: "List configured clusters", Args: cobra.NoArgs, RunE: list}
	outputFlag(cmd.Flags())
	cluster.AddCommand(cmd)

	status := &cobra.Command{Use: commandStatus, Args: cobra.NoArgs, RunE: clusterStatus}
	outputFlag(status.Flags())
	status.Flags().Bool("nodes", false, "show nodes")
	status.Flags().String("management-kubeconfig", "", "explicit management kubeconfig")
	status.Flags().String("workload-kubeconfig", "", "explicit workload kubeconfig")
	cluster.AddCommand(status)

	adopt := &cobra.Command{
		Use:   "adopt NAME",
		Short: "Adoption is not supported",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			defer timing(cmd, "cluster adopt", time.Now())

			cwd, err := os.Getwd()
			if err != nil {
				return err
			}

			explicit, _ := cmd.Flags().GetString("config")

			c, configPath, err := config.Discover(explicit, cwd)
			if err != nil {
				return err
			}

			debugConfigLoaded(cmd, configPath, len(c.Clusters))

			if _, err := selectedCluster(cmd, c); err != nil {
				return err
			}

			return fmt.Errorf(
				"cluster error: `cluster adopt %s` is not implemented: taking ownership of a cluster created outside k8labs needs an ownership record the management plane does not carry yet",
				args[0],
			)
		},
	}
	adopt.Flags().String("namespace", "", "namespace")
	cluster.AddCommand(adopt)
	root.AddCommand(cluster)
}
