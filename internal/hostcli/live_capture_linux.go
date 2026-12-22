//go:build linux

package hostcli

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/cobra"
	controllerlog "sigs.k8s.io/controller-runtime/pkg/log"

	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/liveup"
)

func newLiveCaptureCommand(timing TimingFunc) *cobra.Command {
	var (
		options liveup.CaptureOptions
		consent bool
	)

	cmd := &cobra.Command{
		Use:   "capture SNAPSHOT",
		Short: "Capture an owned live lab and resume its workload",
		Args:  cobra.ExactArgs(1),
		RunE: func(c *cobra.Command, args []string) error {
			if flagBool(c, "dry-run") {
				_, err := fmt.Fprintf(c.OutOrStdout(), "Would capture and resume snapshot %s\n", args[0])

				return err
			}

			if timing != nil {
				defer timing(c, "snapshot capture", time.Now())
			}

			if !consent {
				return errors.New("snapshot capture stops the workload temporarily and requires --yes")
			}

			options.ID = args[0]

			return runLiveCapture(c, options)
		},
	}

	cmd.Flags().StringVar(&options.Inputs, "live-inputs", "", "private input directory from live cluster up")
	cmd.Flags().StringVar(&options.Store, "store", "", "private snapshot store directory")
	cmd.Flags().StringVar(&options.DiskRoot, "disk-root", "", "private HostAgent disk mount at its original path")
	cmd.Flags().BoolVarP(&consent, "yes", "y", false, "confirm temporary workload shutdown")

	return cmd
}

func runLiveCapture(c *cobra.Command, options liveup.CaptureOptions) error {
	if err := configureLiveSnapshot(c, &options); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(c.Context(), 45*time.Minute)
	defer cancel()

	destination, err := liveup.Capture(ctx, options)
	if err != nil {
		return err
	}

	_, err = fmt.Fprintln(c.OutOrStdout(), destination)

	return err
}

func configureLiveSnapshot(c *cobra.Command, options *liveup.CaptureOptions) error {
	if flagBool(c, "offline") {
		return errors.New("live snapshot lifecycle requires network access to the lab APIs")
	}

	controllerlog.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	cfg, path, err := config.Discover(flagString(c, "config"), cwd)
	if err != nil {
		return err
	}

	options.Config, options.ConfigPath = cfg, path
	options.Cluster = flagString(c, commandCluster)

	if options.Cluster == "" {
		options.Cluster = cfg.DefaultCluster
	}

	return nil
}
