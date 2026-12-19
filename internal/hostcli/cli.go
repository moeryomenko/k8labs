// Package hostcli exposes read-only legacy host inspection commands.
package hostcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type Options struct {
	ConfigPath, Cluster string
	ClusterExplicit     bool
	networkSelected     func(cluster, bridge string)
}

func (o Options) logNetworkSelected(cluster, bridge string) {
	if o.networkSelected != nil {
		o.networkSelected(cluster, bridge)
	}
}

type AgentReport struct {
	Healthy     bool     `json:"healthy"`
	Address     string   `json:"address"`
	Active      bool     `json:"active"`
	Certificate bool     `json:"certificate"`
	Manifest    bool     `json:"manifest"`
	Unit        *string  `json:"unit"`
	Problems    []string `json:"problems"`
}
type NetworkReport struct {
	Healthy             bool     `json:"healthy"`
	Bridge              string   `json:"bridge"`
	Present             bool     `json:"present"`
	Gateway             string   `json:"gateway"`
	Attached            []string `json:"attached"`
	NAT                 bool     `json:"nat"`
	K8netdUnit          string   `json:"k8netd_unit"`
	K8netdActive        bool     `json:"k8netd_active"`
	K8netdSocket        string   `json:"k8netd_socket"`
	K8netdSocketPresent bool     `json:"k8netd_socket_present"`
}
type Probes interface {
	Agent(context.Context, Options) (AgentReport, error)
	Network(context.Context, Options) (NetworkReport, error)
	Logs(context.Context, Options, int) ([]byte, error)
}

func flagString(c *cobra.Command, name string) string {
	f := c.Root().PersistentFlags().Lookup(name)
	if f == nil {
		return ""
	}

	return f.Value.String()
}
func flagBool(c *cobra.Command, name string) bool { return flagString(c, name) == "true" }

func rejectJSONPreview(c *cobra.Command) error {
	if flagBool(c, jsonFormat) {
		return errors.New(jsonPreviewUnavailable)
	}

	if f := c.Flags().Lookup("output"); f != nil && f.Value.String() == jsonFormat {
		return errors.New(jsonPreviewUnavailable)
	}

	return nil
}

func rejectEmptyExplicitCluster(c *cobra.Command) error {
	if f := c.Root().PersistentFlags().Lookup("cluster"); f != nil && f.Changed && f.Value.String() == "" {
		return errors.New(explicitEmptyClusterError)
	}

	return nil
}

func validateOutputFlag(c *cobra.Command, output string) error {
	if c.Flags().Changed("output") && output != commandTable && output != jsonFormat {
		return errors.New(invalidOutputFormatError)
	}

	return nil
}

func preview(c *cobra.Command) error {
	if err := rejectJSONPreview(c); err != nil {
		return err
	}

	if err := rejectEmptyExplicitCluster(c); err != nil {
		return err
	}

	if f := c.Root().PersistentFlags().Lookup("cluster"); f != nil && f.Changed {
		if _, _, err := load(options(c)); err != nil {
			return err
		}
	}

	_, err := fmt.Fprintf(c.OutOrStdout(), "dry-run: %s %s (no changes)\n", c.Parent().Name(), c.Name())

	return err
}

func previewRPC(c *cobra.Command) error {
	if err := rejectJSONPreview(c); err != nil {
		return err
	}

	if err := rejectEmptyExplicitCluster(c); err != nil {
		return err
	}

	if f := c.Root().PersistentFlags().Lookup("cluster"); f != nil && f.Changed {
		if _, _, err := load(options(c)); err != nil && strings.Contains(err.Error(), "unknown cluster") {
			return err
		}
	}

	_, err := fmt.Fprintln(c.OutOrStdout(), "dry-run: agent health --rpc (no observations)")

	return err
}

func options(c *cobra.Command) Options {
	f := c.Root().PersistentFlags().Lookup("cluster")

	return Options{
		ConfigPath:      flagString(c, "config"),
		Cluster:         flagString(c, "cluster"),
		ClusterExplicit: f != nil && f.Changed,
		networkSelected: networkLogger(c),
	}
}

func writeJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}

	_, err = fmt.Fprintln(w, string(b))

	return err
}

func yes(v bool, a, b string) string {
	if v {
		return a
	}

	return b
}

func renderAgent(w io.Writer, r AgentReport) error {
	if _, err := fmt.Fprintf(w, "HostAgent: %s at %s\n  service: %s\n  TLS inputs: %s\n  artifact manifest: %s\n", yes(r.Healthy, "healthy", "degraded"), r.Address, yes(r.Active, "active", "inactive"), yes(r.Certificate, "present", "missing"), yes(r.Manifest, "present", "missing")); err != nil {
		return err
	}

	if r.Unit != nil {
		if _, err := fmt.Fprintf(w, "  unit: %s\n", *r.Unit); err != nil {
			return err
		}
	}

	for _, p := range r.Problems {
		if _, err := fmt.Fprintf(w, "  - %s\n", p); err != nil {
			return err
		}
	}

	return nil
}

func renderNetwork(w io.Writer, r NetworkReport) error {
	bridge := "absent"
	if r.Present {
		bridge = "present with gateway " + r.Gateway
	}

	members := "none"
	if len(r.Attached) > 0 {
		members = strings.Join(r.Attached, ", ")
	}

	if _, err := fmt.Fprintf(w, "bridge %s: %s\nNAT rules: %s\nattached interfaces: %s\nk8netd %s: %s\n", r.Bridge, bridge, yes(r.NAT, "loaded", "missing"), members, r.K8netdUnit, yes(r.K8netdActive, "active", "inactive")); err != nil {
		return err
	}

	if !r.Present && len(r.Attached) == 0 && r.K8netdActive {
		_, err := fmt.Fprintf(
			w,
			"  note: %s is active but no bridge interface is visible here; run this as a user that can read the host network namespace\n",
			r.K8netdUnit,
		)

		return err
	}

	return nil
}

type TimingFunc func(*cobra.Command, string, time.Time)

func Register(root *cobra.Command) { RegisterWith(root, systemProbes{}) }
func RegisterWithTiming(root *cobra.Command, timing TimingFunc) {
	register(root, systemProbes{}, timing)
}

// RegisterWith injects read-only probes for isolated tests.
func RegisterWith(root *cobra.Command, p Probes) { register(root, p, nil) }

func register(root *cobra.Command, p Probes, timing TimingFunc) {
	agent := &cobra.Command{Use: commandAgent, Short: "Inspect HostAgent"}
	network := &cobra.Command{Use: networkCommand, Short: "Inspect the host network"}

	var agentOutput, networkOutput string
	agent.AddCommand(newAgentStatusCommand(p, &agentOutput))

	var (
		timeout uint64
		rpc     bool
	)
	agent.AddCommand(newHealthCommand(p, &timeout, &rpc))
	registerAgentLogs(p, agent)
	registerAgentPlan(agent)
	registerBootstrapPlan(root)
	network.AddCommand(newNetworkStatusCommand(p, &networkOutput))
	registerOperationalCommands(timing, agent, network)
	root.AddCommand(agent, network)
}

func newAgentStatusCommand(p Probes, output *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:  commandStatus,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := validateOutputFlag(c, *output); err != nil {
				return err
			}

			if flagBool(c, "dry-run") {
				return preview(c)
			}

			r, err := p.Agent(c.Context(), options(c))
			if err != nil {
				return err
			}

			if *output == jsonFormat || flagBool(c, jsonFormat) {
				return writeJSON(c.OutOrStdout(), r)
			}

			return renderAgent(c.OutOrStdout(), r)
		},
	}
	cmd.Flags().StringVar(output, "output", "", "output format: table or json")

	return cmd
}

func newHealthCommand(p Probes, timeout *uint64, rpc *bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:  healthCommand,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			return runHealthCommand(c, p, *timeout, *rpc)
		},
	}
	cmd.Flags().Uint64Var(timeout, "timeout", 0, "seconds to wait")
	cmd.Flags().BoolVar(rpc, "rpc", false, "query authenticated HostAgent health")

	return cmd
}

func runHealthCommand(c *cobra.Command, p Probes, timeout uint64, rpc bool) error {
	if timeout > uint64(math.MaxInt64/int64(time.Second)) {
		return errors.New("timeout too large")
	}

	if flagBool(c, "dry-run") {
		if rpc {
			return previewRPC(c)
		}

		return preview(c)
	}

	ctx := c.Context()

	cancel := func() {}
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, time.Duration(timeout)*time.Second)
	}
	defer cancel()

	if rpc {
		return runHealthRPC(ctx, c, p)
	}

	return renderAgentHealth(ctx, c, p)
}

func runHealthRPC(ctx context.Context, c *cobra.Command, p Probes) error {
	if flagBool(c, "offline") {
		return errors.New("agent health --rpc is unavailable in offline mode")
	}

	probe, ok := p.(interface {
		AgentRPC(context.Context, Options) (string, error)
	})
	if !ok {
		return errors.New("HostAgent RPC probe unavailable")
	}

	result, err := probe.AgentRPC(ctx, options(c))
	if err != nil {
		return err
	}

	_, err = fmt.Fprint(c.OutOrStdout(), result)

	return err
}

func renderAgentHealth(ctx context.Context, c *cobra.Command, p Probes) error {
	r, err := p.Agent(ctx, options(c))
	if err != nil {
		return err
	}

	if _, err := fmt.Fprintln(c.OutOrStdout(), "HostAgent health: local checks only"); err != nil {
		return err
	}

	if err := renderAgent(c.OutOrStdout(), r); err != nil {
		return err
	}

	if !r.Healthy {
		return fmt.Errorf("agent error: %s", strings.Join(r.Problems, "; "))
	}

	return nil
}

func newNetworkStatusCommand(p Probes, output *string) *cobra.Command {
	cmd := &cobra.Command{
		Use:  commandStatus,
		Args: cobra.NoArgs,
		RunE: func(c *cobra.Command, _ []string) error {
			if err := validateOutputFlag(c, *output); err != nil {
				return err
			}

			if flagBool(c, "dry-run") {
				return preview(c)
			}

			r, err := p.Network(c.Context(), options(c))
			if err != nil {
				return err
			}

			if *output == jsonFormat || flagBool(c, jsonFormat) {
				return writeJSON(c.OutOrStdout(), r)
			}

			return renderNetwork(c.OutOrStdout(), r)
		},
	}
	cmd.Flags().StringVar(output, "output", "", "output format: table or json")

	return cmd
}

func registerAgentLogs(p Probes, agent *cobra.Command) {
	var (
		lines  int
		follow bool
	)

	logs := &cobra.Command{Use: "logs", Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		if lines < 0 {
			return errors.New("lines must be non-negative")
		}

		if flagBool(c, "dry-run") {
			return preview(c)
		}

		if follow {
			return errors.New("agent logs --follow is not supported by the Go adapter")
		}

		b, err := p.Logs(c.Context(), options(c), lines)
		if err != nil {
			return err
		}

		_, err = c.OutOrStdout().Write(b)

		return err
	}}
	logs.Flags().IntVarP(&lines, "lines", "n", 200, "number of journal lines")
	logs.Flags().BoolVarP(&follow, "follow", "f", false, "follow the journal")
	agent.AddCommand(logs)
}

func registerOperationalCommands(timing TimingFunc, agent, network *cobra.Command) {
	for _, item := range []struct {
		parent *cobra.Command
		name   string
	}{{agent, commandInstall}, {agent, commandStart}, {network, commandSetup}, {network, commandTeardown}} {
		name := item.name

		cmd := &cobra.Command{Use: name, Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
			if !flagBool(c, "dry-run") {
				return runOperationalMutation(c, name)
			}

			return preview(c)
		}}
		switch name {
		case commandInstall:
			cmd.Flags().Bool("force-tls", false, "regenerate TLS")
		case commandStart:
			cmd.Flags().Bool("reinstall", false, "reinstall first")
		case commandSetup, commandTeardown:
			cmd.Flags().Bool("force", false, "force operation")
		}

		item.parent.AddCommand(cmd)
	}

	if timing != nil {
		for _, group := range []*cobra.Command{agent, network} {
			for _, child := range group.Commands() {
				original := child.RunE
				operation := group.Name() + " " + child.Name()
				child.RunE = func(c *cobra.Command, args []string) error {
					started := time.Now()
					defer timing(c, operation, started)

					return original(c, args)
				}
			}
		}
	}
}
