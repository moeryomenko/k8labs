package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/config"
)

type statusFacts struct {
	Kind       bool `json:"kind_present"`
	API        bool `json:"api_reachable"`
	CAPI       bool `json:"capi_ready"`
	Workload   bool `json:"workload_applied"`
	Ready      int  `json:"nodes_ready"`
	Expected   int  `json:"nodes_expected"`
	ReadyKnown bool `json:"nodes_ready_known"`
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
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	dry, _ := cmd.Flags().GetBool("dry-run")
	offline, _ := cmd.Flags().GetBool("offline")
	if dry {
		jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
		output, _ := cmd.Flags().GetString("output")
		if jsonMode || output == jsonFormat {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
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
	if offline {
		return errors.New("cluster status requires live observation; --offline prevents it")
	}
	ctx := cmd.Context()
	listing, err := readKind(ctx, c.Global.Tools.Kind)
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			msg := fmt.Sprintf("failed to run %#q: No such file or directory (os error 2)", c.Global.Tools.Kind)
			return fmt.Errorf("command error: %s\n  caused by: %s", msg, msg)
		}
		return fmt.Errorf("kind inventory unavailable: %w", err)
	}
	var facts statusFacts
	for line := range strings.SplitSeq(string(listing), "\n") {
		if strings.TrimSpace(line) == c.Management.Name {
			facts.Kind = true
		}
	}
	contextName := "kind-" + c.Management.Name
	var nodes *string
	if facts.Kind {
		mgmt, _ := cmd.Flags().GetString("management-kubeconfig")
		if mgmt == "" {
			return fmt.Errorf("explicit --management-kubeconfig required for management inspection")
		}
		mgmt = config.ExpandPath(mgmt, cwd, home)
		workload, _ := cmd.Flags().GetString("workload-kubeconfig")
		if workload != "" {
			workload = config.ExpandPath(workload, cwd, home)
		}
		clusterName := name
		if cl.CAPIName != "" {
			clusterName = cl.CAPIName
		}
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
			return err
		}
		show, _ := cmd.Flags().GetBool("nodes")
		if show && facts.Workload && facts.ReadyKnown {
			s := fmt.Sprintf("%d/%d Ready", facts.Ready, facts.Expected)
			nodes = &s
		}
	}

	state := classifyClusterState(facts)
	store := config.ExpandPath(c.Global.SnapshotDir, cwd, home)
	dir := filepath.Join(store, name, "snapshots")
	entries, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	snapshots := []string{}
	for _, e := range entries {
		if e.IsDir() {
			if _, err := time.Parse("2006-01-02T15-04-05Z", e.Name()); err == nil {
				snapshots = append(snapshots, e.Name())
			}
		}
	}
	var current *string
	if target, err := os.Readlink(filepath.Join(store, name, "current")); err == nil {
		id := filepath.Base(target)
		for _, v := range snapshots {
			if v == id && filepath.Clean(filepath.Join(store, name, target)) == filepath.Join(dir, id) {
				current = &id
			}
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	summary := struct {
		Cluster   string      `json:"cluster"`
		Context   string      `json:"context"`
		State     string      `json:"state"`
		Facts     statusFacts `json:"facts"`
		Snapshots []string    `json:"snapshots"`
		Current   *string     `json:"current"`
		Nodes     *string     `json:"nodes,omitempty"`
	}{name, contextName, state, facts, snapshots, current, nodes}
	output, _ := cmd.Flags().GetString("output")
	wantJSON, _ := cmd.Flags().GetBool(jsonFormat)
	if output != "" && output != tableFormat && output != jsonFormat {
		return fmt.Errorf("invalid output %q", output)
	}
	if output == jsonFormat || wantJSON {
		b, err := json.MarshalIndent(summary, "", "  ")
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(b)); err != nil {
			return err
		}
		return nil
	}
	present := func(v bool, a, b string) string {
		if v {
			return a
		}
		return b
	}
	nodeStatus := "readiness unknown"
	if facts.ReadyKnown {
		nodeStatus = fmt.Sprintf("%d/%d Ready", facts.Ready, facts.Expected)
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "cluster %s: %s\n  context: %s\n  Kind cluster: %s\n  management apiserver: %s\n  CAPI controllers: %s\n  workload cluster: %s\n  workload nodes: %s\n", name, state, contextName, present(facts.Kind, "present", "absent"), present(facts.API, "reachable", "unreachable"), present(facts.CAPI, "ready", "not ready"), present(facts.Workload, "applied", "not applied"), nodeStatus); err != nil {
		return err
	}
	return printClusterSnapshots(cmd, nodes, snapshots, current)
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
	state := "absent"
	if facts.Kind {
		state = "kind-up"
	}
	if facts.CAPI && facts.Workload {
		state = "workload-unverified"
		if facts.ReadyKnown {
			state = "workload-up"
		}
	}
	if facts.CAPI && facts.Workload && facts.ReadyKnown && facts.Expected > 0 && facts.Ready >= facts.Expected {
		state = statusComplete
	}
	return state
}
