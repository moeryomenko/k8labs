package hostcli

import (
	"context"
	"errors"
	"time"

	"github.com/spf13/cobra"
)

// ImageBuildOptions contains the legacy image build arguments.
type ImageBuildOptions struct {
	KernelOnly, ReuseBase bool
	VarFile               string
}

// ImageBuilder is injectable so callers can supply a qualified, fenced builder.
type ImageBuilder interface {
	Build(context.Context, ImageBuildOptions) error
}

// RegisterImage attaches the build route to the existing image command.
func RegisterImage(root *cobra.Command) { RegisterImageWith(root, nil, nil) }

// RegisterImageWith injects an execution adapter and optional legacy timing.
func RegisterImageWith(root *cobra.Command, builder ImageBuilder, timing TimingFunc) {
	var image *cobra.Command

	for _, c := range root.Commands() {
		if c.Name() == commandImage {
			image = c
			break
		}
	}

	if image == nil {
		image = &cobra.Command{Use: commandImage}
		root.AddCommand(image)
	}

	var opts ImageBuildOptions

	build := &cobra.Command{Use: commandBuild, Args: cobra.NoArgs, RunE: func(c *cobra.Command, _ []string) error {
		if timing != nil {
			started := time.Now()
			defer timing(c, "image build", started)
		}

		if flagBool(c, "dry-run") {
			return preview(c)
		}

		if builder == nil {
			return errors.New("image build requires a qualified fenced device supervisor")
		}

		return builder.Build(c.Context(), opts)
	}}
	build.Flags().BoolVar(&opts.KernelOnly, "kernel-only", false, "build only the custom kernel")
	build.Flags().BoolVar(&opts.ReuseBase, "reuse-base", false, "reuse an existing base image")
	build.Flags().StringVar(&opts.VarFile, "var-file", "", "variables file passed to the bake")
	image.AddCommand(build)
}
