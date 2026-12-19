package compat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/config"
)

const (
	statusStateAbsent             = "absent"
	statusStateKindUp             = "kind-up"
	statusStateWorkloadUp         = "workload-up"
	statusStateWorkloadUnverified = "workload-unverified"
)

type statusFacts struct {
	Kind       bool `json:"kind-present"`
	API        bool `json:"api-reachable"`
	CAPI       bool `json:"capi-ready"`
	Workload   bool `json:"workload-applied"`
	Ready      int  `json:"nodes-ready"`
	Expected   int  `json:"nodes-expected"`
	ReadyKnown bool `json:"nodes_ready_known"`
}

type clusterStatusReport struct {
	Cluster   string      `json:"cluster"`
	Context   string      `json:"context"`
	State     string      `json:"state"`
	Facts     statusFacts `json:"facts"`
	Snapshots []string    `json:"snapshots"`
	Current   *string     `json:"current"`
	Nodes     *string     `json:"nodes,omitempty"`
}

func clusterStatus(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "cluster status", started)

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	explicit, _ := cmd.Flags().GetString("config")

	c, _, err := config.Discover(explicit, cwd)
	if err != nil {
		return err
	}

	name, err := selectedCluster(cmd, c)
	if err != nil {
		return err
	}

	cl := c.Clusters[name]

	if err := resolveStatusPaths(c, cl, cwd); err != nil {
		return err
	}

	dry, _ := cmd.Flags().GetBool("dry-run")

	offline, _ := cmd.Flags().GetBool("offline")
	if dry {
		return printStatusDryRun(cmd, name, offline)
	}

	if offline {
		return errors.New("cluster status requires live observation; --offline prevents it")
	}

	return clusterStatusLive(cmd, c, cl, cwd, name)
}

func resolveStatusPaths(c config.Config, cl config.Cluster, cwd string) error {
	cacheRoot := c.Global.CacheRoot
	if c.Management.CacheRoot != "" {
		cacheRoot = c.Management.CacheRoot
	}

	paths := []string{cl.Manifest, c.Management.KindConfig, c.Management.LockFile, cacheRoot}
	if cl.Kubeconfig != "" {
		paths = append(paths, cl.Kubeconfig)
	}

	paths = append(
		paths,
		c.Global.AgentConfigDir,
		c.Global.SnapshotDir,
		c.Global.LockDir,
		c.Global.BaseImage,
		c.Global.Firmware,
	)

	for _, path := range paths {
		if _, err := resolveLegacyPath(path, cwd); err != nil {
			return err
		}
	}

	return nil
}

func printStatusDryRun(cmd *cobra.Command, name string, offline bool) error {
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)

	output, _ := cmd.Flags().GetString("output")
	if jsonMode || output == jsonFormat {
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetEscapeHTML(false)

		return encoder.Encode(struct {
			Cluster     string `json:"cluster"`
			Observation string `json:"observation"`
			Reason      string `json:"reason"`
			Offline     bool   `json:"offline"`
			Facts       any    `json:"facts"`
		}{name, "skipped", "dry-run", offline, nil})
	}

	if _, err := fmt.Fprintln(cmd.OutOrStdout(), "dry-run: status observation skipped"); err != nil {
		return err
	}

	return nil
}

func clusterStatusLive(
	cmd *cobra.Command,
	c config.Config,
	cl config.Cluster,
	cwd, name string,
) error {
	ctx := cmd.Context()
	contextName := "kind-" + c.Management.Name

	facts, err := readKindClusterFacts(ctx, c.Global.Tools.Kind, c.Management.Name)
	if err != nil {
		return err
	}

	var nodes *string
	if facts.Kind {
		facts, nodes, err = inspectKindStatus(ctx, cmd, c, cl, cwd, name, contextName, facts)
		if err != nil {
			return err
		}
	}

	snapshots, current, err := statusSnapshots(c, cwd, name)
	if err != nil {
		return err
	}

	state := classifyClusterState(facts)
	report := clusterStatusReport{name, contextName, state, facts, snapshots, current, nodes}

	return renderClusterStatus(cmd, report)
}

func readKindClusterFacts(ctx context.Context, tool, managementName string) (statusFacts, error) {
	listing, err := readKind(ctx, tool)
	if err != nil {
		if _, ok := errors.AsType[*exec.ExitError](err); ok {
			return statusFacts{}, nil
		}

		return statusFacts{}, kindInventoryError(tool, err)
	}

	var facts statusFacts

	for line := range strings.SplitSeq(string(listing), "\n") {
		if strings.TrimSpace(line) == managementName {
			facts.Kind = true
		}
	}

	return facts, nil
}

func kindInventoryError(tool string, err error) error {
	reason := ""

	switch {
	case errors.Is(err, exec.ErrNotFound), errors.Is(err, fs.ErrNotExist):
		reason = "No such file or directory (os error 2)"
	case errors.Is(err, fs.ErrPermission),
		errors.Is(err, syscall.EACCES),
		errors.Is(err, syscall.EPERM),
		errors.Is(err, syscall.EISDIR):
		reason = "Permission denied (os error 13)"
	case errors.Is(err, syscall.ENOEXEC):
		reason = "Exec format error (os error 8)"
	}

	if reason != "" {
		msg := fmt.Sprintf("failed to run %#q: %s", tool, reason)

		return fmt.Errorf("command error: %s\n  caused by: %s", msg, msg)
	}

	return fmt.Errorf("kind inventory unavailable: %w", err)
}

func inspectKindStatus(
	ctx context.Context,
	cmd *cobra.Command,
	c config.Config,
	cl config.Cluster,
	cwd, name, contextName string,
	facts statusFacts,
) (statusFacts, *string, error) {
	mgmt, _ := cmd.Flags().GetString("management-kubeconfig")
	if mgmt == "" {
		return facts, nil, fmt.Errorf("explicit --management-kubeconfig required for management inspection")
	}

	mgmt, err := resolveLegacyPath(mgmt, cwd)
	if err != nil {
		return facts, nil, err
	}

	workload, _ := cmd.Flags().GetString("workload-kubeconfig")
	if workload != "" {
		workload, err = resolveLegacyPath(workload, cwd)
		if err != nil {
			return facts, nil, err
		}
	}

	clusterName := cl.CAPIObjectName(name)

	expected := 1
	for _, w := range cl.Workers {
		expected += int(w.Replicas)
	}

	facts, err = readPlanes(
		ctx,
		mgmt,
		workload,
		contextName,
		clusterName,
		cl.Namespace,
		c.Management.ProviderNamespace,
		expected,
	)
	if err != nil {
		return facts, nil, err
	}

	show, _ := cmd.Flags().GetBool("nodes")

	var nodes *string

	if show && facts.Workload && facts.ReadyKnown {
		s := fmt.Sprintf("%d/%d Ready", facts.Ready, facts.Expected)
		nodes = &s
	}

	return facts, nodes, nil
}

func statusSnapshots(c config.Config, cwd, name string) (paths []string, currentResult *string, resultErr error) {
	store, err := resolveLegacyPath(c.Global.SnapshotDir, cwd)
	if err != nil {
		return nil, nil, err
	}

	dir := filepath.Join(store, name, "snapshots")

	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return nil, nil, errors.New(snapshotReadError(dir, err))
	}

	snapshots := []string{}

	for _, e := range entries {
		if _, err := time.Parse("2006-01-02T15-04-05Z", e.Name()); err == nil {
			if !e.IsDir() || e.Type()&os.ModeSymlink != 0 {
				return nil, nil, fmt.Errorf("snapshot error: snapshot %s is not a real directory", e.Name())
			}

			snapshots = append(snapshots, e.Name())
		}
	}

	current, err := readStatusCurrent(store, name, dir, snapshots)
	if err != nil {
		return nil, nil, err
	}

	return snapshots, current, nil
}

func readStatusCurrent(store, name, dir string, snapshots []string) (*string, error) {
	link := filepath.Join(store, name, "current")

	info, err := os.Lstat(link)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}

		return nil, errors.New(snapshotReadError(link, err))
	}

	if info.Mode()&os.ModeSymlink == 0 {
		return nil, nil
	}

	target, err := os.Readlink(link)
	if err != nil {
		return nil, errors.New(snapshotReadError(link, err))
	}

	return statusCurrentTarget(link, dir, target, snapshots), nil
}

func statusCurrentTarget(link, dir, target string, snapshots []string) *string {
	resolved := target
	if !filepath.IsAbs(resolved) {
		resolved = filepath.Join(filepath.Dir(link), resolved)
	}

	resolved = filepath.Clean(resolved)
	id := filepath.Base(resolved)

	for _, v := range snapshots {
		if v == id && resolved == filepath.Join(dir, id) {
			current := v

			return &current
		}
	}

	return nil
}

func renderClusterStatus(cmd *cobra.Command, report clusterStatusReport) error {
	output, _ := cmd.Flags().GetString("output")

	wantJSON, _ := cmd.Flags().GetBool(jsonFormat)
	if output != "" && output != tableFormat && output != jsonFormat {
		return fmt.Errorf("invalid output %q", output)
	}

	if output == jsonFormat || wantJSON {
		return encodeClusterStatusJSON(cmd, report)
	}

	return printClusterStatusText(cmd, report)
}

func encodeClusterStatusJSON(cmd *cobra.Command, report clusterStatusReport) error {
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)

	return encoder.Encode(report)
}

func printClusterStatusText(cmd *cobra.Command, report clusterStatusReport) error {
	nodeStatus := fmt.Sprintf("%d/%d Ready", report.Facts.Ready, report.Facts.Expected)
	if report.Facts.Workload && !report.Facts.ReadyKnown {
		nodeStatus = "readiness unknown"
	}

	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "cluster %s: %s\n  context: %s\n  Kind cluster: %s\n  management apiserver: %s\n  CAPI controllers: %s\n  workload cluster: %s\n  workload nodes: %s\n", report.Cluster, report.State, report.Context, presence(report.Facts.Kind, "present", "absent"), presence(report.Facts.API, "reachable", "unreachable"), presence(report.Facts.CAPI, "ready", "not ready"), presence(report.Facts.Workload, "applied", "not applied"), nodeStatus); err != nil {
		return err
	}

	return printClusterSnapshots(cmd, report.Nodes, report.Snapshots, report.Current)
}

func presence(v bool, a, b string) string {
	if v {
		return a
	}

	return b
}

func printClusterSnapshots(cmd *cobra.Command, nodes *string, snapshots []string, current *string) error {
	switch {
	case current != nil:
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  snapshots: %d (%s is current)\n", len(snapshots), *current); err != nil {
			return err
		}
	case len(snapshots) == 0:
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), "  snapshots: none"); err != nil {
			return err
		}
	default:
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "  snapshots: %d (no current link)\n", len(snapshots)); err != nil {
			return err
		}
	}

	if nodes != nil {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), *nodes); err != nil {
			return err
		}
	}

	return nil
}

func classifyClusterState(facts statusFacts) string {
	state := statusStateAbsent
	if facts.Kind {
		state = statusStateKindUp
	}

	if facts.CAPI && facts.Workload {
		state = statusStateWorkloadUnverified
		if facts.ReadyKnown {
			state = statusStateWorkloadUp
		}
	}

	if facts.CAPI && facts.Workload && facts.ReadyKnown && facts.Expected > 0 && facts.Ready >= facts.Expected {
		state = statusComplete
	}

	return state
}
