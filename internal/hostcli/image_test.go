package hostcli

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

type fakeImageBuilder struct {
	calls int
	got   ImageBuildOptions
}

func (b *fakeImageBuilder) Build(_ context.Context, o ImageBuildOptions) error {
	b.calls++
	b.got = o

	return nil
}

func TestImageBuildRegistration(t *testing.T) {
	b := &fakeImageBuilder{}
	root := &cobra.Command{Use: labName, SilenceUsage: true, SilenceErrors: true}
	root.PersistentFlags().Bool("dry-run", false, "")

	image := &cobra.Command{Use: commandImage}
	image.AddCommand(&cobra.Command{Use: "list"})
	root.AddCommand(image)
	RegisterImageWith(root, b, nil)

	var out bytes.Buffer
	root.SetOut(&out)
	root.SetArgs([]string{dryRunFlag, commandImage, commandBuild, "--kernel-only"})

	if err := root.Execute(); err != nil || b.calls != 0 || !strings.Contains(out.String(), "image build") {
		t.Fatalf("dry run: %q, %v, %d", out.String(), err, b.calls)
	}

	root.SetArgs(
		[]string{
			"--dry-run=false",
			commandImage,
			commandBuild,
			"--kernel-only",
			"--reuse-base",
			"--var-file",
			"x.pkrvars.hcl",
		},
	)

	if err := root.Execute(); err != nil || b.calls != 1 || !b.got.KernelOnly || !b.got.ReuseBase ||
		b.got.VarFile != "x.pkrvars.hcl" {
		t.Fatalf("build: %+v, %v", b, err)
	}
}

func TestImageBuildRequiresSupervisor(t *testing.T) {
	root := &cobra.Command{Use: labName, SilenceUsage: true, SilenceErrors: true}
	RegisterImage(root)
	root.SetArgs([]string{commandImage, commandBuild})

	if err := root.Execute(); err == nil || !strings.Contains(err.Error(), "fenced") {
		t.Fatalf("got %v", err)
	}
}
