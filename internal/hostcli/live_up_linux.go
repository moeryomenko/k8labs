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

func registerLiveUp(root *cobra.Command, timing TimingFunc) {
	for _, group := range root.Commands() {
		if group.Name() == "snapshot" {
			group.AddCommand(newLiveCaptureCommand(timing))
			group.AddCommand(newLiveRecoverCommand(timing))
			registerLivePrune(group, timing)
		}

		if group.Name() != commandCluster {
			continue
		}

		for _, cmd := range group.Commands() {
			if registerLiveTeardown(cmd, timing) {
				continue
			}

			if cmd.Name() != "up" {
				continue
			}

			var directory string
			cmd.Flags().StringVar(&directory, "live-inputs", "", "absolute private directory with fresh lab inputs")
			previous := cmd.RunE
			cmd.RunE = func(c *cobra.Command, args []string) error {
				if directory == "" || flagBool(c, "dry-run") {
					return previous(c, args)
				}

				if timing != nil {
					defer timing(c, "cluster up", time.Now())
				}

				return runLiveUp(c, directory)
			}
		}
	}
}

func runLiveUp(c *cobra.Command, directory string) error {
	mode, _ := c.Flags().GetString("restore")
	if mode != "fresh" || c.Flags().Changed("force") || c.Flags().Changed("force-fresh") ||
		c.Flags().Changed("from-snapshot") ||
		flagBool(c, "json") {
		return errors.New("live startup requires --restore fresh and accepts neither replacement nor snapshot flags")
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}

	cfg, path, err := config.Discover(flagString(c, "config"), cwd)
	if err != nil {
		return err
	}

	name := flagString(c, commandCluster)
	if name == "" {
		name = cfg.DefaultCluster
	}

	ctx, cancel := context.WithTimeout(c.Context(), 25*time.Minute)
	defer cancel()

	controllerlog.SetLogger(logr.FromSlogHandler(slog.Default().Handler()))

	if err := liveup.Run(ctx, liveup.Options{Config: cfg, ConfigPath: path, Cluster: name, Inputs: directory}); err != nil {
		return err
	}

	_, err = fmt.Fprintln(c.OutOrStdout(), "Management and CAPH workload Ready")

	return err
}
