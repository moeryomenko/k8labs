//go:build linux

package hostcli

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/liveup"
)

func newLiveRecoverCommand(timing TimingFunc) *cobra.Command {
	var (
		options liveup.RecoveryOptions
		consent bool
	)

	cmd := &cobra.Command{
		Use:   "recover SNAPSHOT",
		Short: "Recover an owned CAPH workload into a fresh lab",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if flagBool(c, "dry-run") {
				_, err := fmt.Fprintf(c.OutOrStdout(), "Would recover snapshot %s into a fresh lab\n", args[0])

				return err
			}

			if timing != nil {
				defer timing(c, "snapshot recover", time.Now())
			}

			if !consent {
				return errors.New("snapshot recovery writes to a fresh lab and requires --yes")
			}

			options.ID = args[0]

			return runLiveRecover(c, options)
		},
	}

	cmd.Flags().StringVar(&options.Inputs, "live-inputs", "", "private input directory for the fresh lab")
	cmd.Flags().StringVar(&options.Store, "store", "", "private snapshot store directory")
	cmd.Flags().StringVar(&options.DiskRoot, "disk-root", "", "empty HostAgent disk mount at its original path")
	cmd.Flags().
		StringVar(&options.DiskStaging, "disk-staging", "", "private sibling of the disk mount for temporary copies")
	cmd.Flags().StringVar(&options.Sentinel, "sentinel", "", "ConfigMap name in the workload namespace")
	cmd.Flags().StringVar(&options.SentinelKey, "sentinel-key", "", "ConfigMap data key to verify")
	cmd.Flags().StringVar(&options.SentinelSHA256, "sentinel-sha256", "", "SHA-256 of the known sentinel value")
	cmd.Flags().BoolVarP(&consent, "yes", "y", false, "confirm writing to the fresh lab")

	return cmd
}

func runLiveRecover(c *cobra.Command, options liveup.RecoveryOptions) error {
	if err := configureLiveSnapshot(c, &options.CaptureOptions); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(c.Context(), 45*time.Minute)
	defer cancel()

	if err := liveup.Restore(ctx, options); err != nil {
		return err
	}

	_, err := fmt.Fprintln(c.OutOrStdout(), "Management API, CAPH workload and sentinel verified")

	return err
}
