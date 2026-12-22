//go:build linux

package hostcli

import (
	"errors"
	"fmt"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/bootstrap"
)

func registerBootstrapPlan(root *cobra.Command) {
	var cluster *cobra.Command

	for _, command := range root.Commands() {
		if command.Name() == commandCluster {
			cluster = command
			break
		}
	}

	if cluster == nil {
		cluster = &cobra.Command{Use: "cluster"}
		root.AddCommand(cluster)
	}

	var (
		in                                                                bootstrap.Inputs
		core, deployment, webhooks, release, corefile, ca, cert, key, ssh string
	)

	command := &cobra.Command{
		Use:   "bootstrap-plan",
		Short: "Validate explicit offline management bootstrap inputs",
		Args:  cobra.NoArgs,
	}
	command.RunE = func(c *cobra.Command, _ []string) error {
		if err := validateBootstrapFlags(c); err != nil {
			return err
		}

		defer func() { clear(in.Material.ManagerKey); in.Material.ManagerKey = nil }()

		inputs := []struct {
			name, path  string
			destination *[]byte
			limit       int64
			private     bool
		}{
			{"core", core, &in.CoreComponents, 32 << 20, false},
			{"deployment", deployment, &in.ProviderDeployment, 8 << 20, false},
			{"webhooks", webhooks, &in.ProviderWebhooks, 8 << 20, false},
			{"release", release, &in.ProviderRelease, 1 << 20, false},
			{"CA", ca, &in.Material.CA, 65536, false},
			{"manager certificate", cert, &in.Material.ManagerCert, 65536, false},
			{"manager key", key, &in.Material.ManagerKey, 65536, true},
			{"SSH public key", ssh, &in.Material.SSHPublicKey, 65536, false},
		}
		for _, item := range inputs {
			raw, err := readPlanFile(item.path, item.limit, item.private)
			if err != nil {
				return fmt.Errorf("%s: %w", item.name, err)
			}

			*item.destination = raw
		}

		coreBytes, err := readPlanFile(corefile, 1<<20, false)
		if err != nil {
			return fmt.Errorf("CoreDNS: %w", err)
		}

		in.Corefile = string(coreBytes)
		in.Material.ServerName, in.Material.ManagerIdentity = agent.HostAgentServerName, agent.ManagerIdentity

		plan, err := bootstrap.Prepare(in)
		if err != nil {
			return err
		}

		defer func() {
			for _, data := range plan.Secrets {
				clear(data)
			}
		}()

		_, err = fmt.Fprintf(
			c.OutOrStdout(),
			"Bootstrap inputs validated: agent %s; host endpoint %s; %d credential objects. Source lock, cluster identity and ownership remain unverified; no changes made.\n",
			in.Material.Address,
			in.HostEndpoint,
			len(plan.Secrets),
		)

		return err
	}
	command.Flags().StringVar(&core, "core-components", "", "absolute core-components manifest path")
	command.Flags().StringVar(&deployment, "provider-deployment", "", "absolute provider deployment path")
	command.Flags().StringVar(&webhooks, "provider-webhooks", "", "absolute provider webhook path")
	command.Flags().StringVar(&release, "provider-release", "", "absolute provider release kustomization path")
	command.Flags().StringVar(&corefile, "corefile", "", "absolute CoreDNS Corefile path")
	command.Flags().StringVar(&ca, "ca", "", "absolute HostAgent CA path")
	command.Flags().StringVar(&cert, "manager-cert", "", "absolute manager certificate path")
	command.Flags().StringVar(&key, "manager-key", "", "absolute private manager key path")
	command.Flags().StringVar(&ssh, "ssh-public-key", "", "absolute manager SSH public key path")
	command.Flags().StringVar(&in.Material.Address, "agent-address", "", "HostAgent IPv4 address")
	command.Flags().StringVar(&in.HostEndpoint, "host-endpoint", "", "management host endpoint IPv4 address")
	command.Flags().StringVar(&in.ProviderImage, "provider-image", "", "digest-pinned provider image")
	cluster.AddCommand(command)
}

func validateBootstrapFlags(c *cobra.Command) error {
	if flagBool(c, "dry-run") {
		return errors.New("bootstrap-plan reads fixtures and cannot run with --dry-run")
	}

	if flagBool(c, jsonFormat) {
		return errors.New("bootstrap-plan does not produce JSON")
	}

	return nil
}
