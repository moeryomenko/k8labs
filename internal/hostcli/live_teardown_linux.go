//go:build linux

package hostcli

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/liveup"
)

const (
	liveDownCommand     = "down"
	liveShutdownCommand = "shutdown"
)

func registerLiveTeardown(cmd *cobra.Command, timing TimingFunc) bool {
	goal := cmd.Name()
	if goal != liveDownCommand && goal != liveShutdownCommand {
		return false
	}

	var options liveup.CaptureOptions
	cmd.Flags().StringVar(&options.Inputs, "live-inputs", "", "private input directory from live cluster up")

	if goal == liveDownCommand {
		cmd.Flags().StringVar(&options.ID, "snapshot-id", "", "explicit recovery point for this down operation")
		cmd.Flags().StringVar(&options.Store, "store", "", "private snapshot store")
		cmd.Flags().StringVar(&options.DiskRoot, "disk-root", "", "private HostAgent disk mount")
	}

	previous := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		if options.Inputs == "" || flagBool(c, "dry-run") {
			return previous(c, args)
		}

		if timing != nil {
			defer timing(c, "cluster "+goal, time.Now())
		}

		return runTeardown(c, options, goal)
	}

	return true
}

func runTeardown(c *cobra.Command, options liveup.CaptureOptions, goal string) error {
	consent, _ := c.Flags().GetBool("yes")
	if !consent {
		return errors.New("live teardown requires --yes")
	}

	noSnapshot, _ := c.Flags().GetBool("no-snapshot")

	managementOnly, _ := c.Flags().GetBool("management-only")
	if goal == liveDownCommand && (noSnapshot || managementOnly) {
		return errors.New("live down requires a full CAPH recovery point")
	}

	if err := configureLiveSnapshot(c, &options); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(c.Context(), 45*time.Minute)
	defer cancel()

	if goal == liveShutdownCommand {
		return liveup.Shutdown(ctx, options.Options)
	}

	return runLiveDown(ctx, c, options)
}

func runLiveDown(ctx context.Context, c *cobra.Command, options liveup.CaptureOptions) error {
	keep, err := c.Flags().GetUint("keep")
	if err != nil {
		return err
	}

	if c.Flags().Changed("keep") {
		if keep < 1 || keep > math.MaxInt {
			return errors.New("invalid live snapshot retention count")
		}

		if _, err := liveup.Capture(ctx, options); err != nil {
			return err
		}

		if _, err := liveup.Prune(ctx, options, int(keep)); err != nil {
			return err
		}
	}

	return liveup.Down(ctx, options)
}

func registerLivePrune(group *cobra.Command, timing TimingFunc) {
	for _, cmd := range group.Commands() {
		if cmd.Name() == "prune" {
			bindLivePrune(cmd, timing)
		}
	}
}

func bindLivePrune(cmd *cobra.Command, timing TimingFunc) {
	var (
		options liveup.CaptureOptions
		consent bool
	)

	previous := cmd.RunE
	cmd.RunE = func(c *cobra.Command, args []string) error {
		if options.Inputs == "" || flagBool(c, "dry-run") {
			return previous(c, args)
		}

		if timing != nil {
			defer timing(c, "snapshot prune", time.Now())
		}

		if !consent {
			return errors.New("snapshot pruning requires --yes")
		}

		keep, err := c.Flags().GetUint("keep")
		if err != nil || keep > math.MaxInt {
			return errors.Join(errors.New("invalid live snapshot retention count"), err)
		}

		return runLivePrune(c, options, int(keep))
	}

	cmd.Flags().StringVar(&options.Inputs, "live-inputs", "", "private input directory from live cluster up")
	cmd.Flags().StringVar(&options.Store, "store", "", "private snapshot store directory")
	cmd.Flags().StringVar(&options.DiskRoot, "disk-root", "", "private HostAgent disk mount")
	cmd.Flags().StringVar(&options.ID, "operation-id", "", "stable UTC id for the retention operation")
	cmd.Flags().BoolVarP(&consent, "yes", "y", false, "confirm removal of eligible snapshots")
}

func runLivePrune(c *cobra.Command, options liveup.CaptureOptions, keep int) error {
	if err := configureLiveSnapshot(c, &options); err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(c.Context(), 45*time.Minute)
	defer cancel()

	removed, err := liveup.Prune(ctx, options, keep)
	if err != nil {
		return err
	}

	for _, id := range removed {
		if _, err := fmt.Fprintln(c.OutOrStdout(), id); err != nil {
			return err
		}
	}

	return nil
}
