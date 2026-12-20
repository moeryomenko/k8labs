//go:build linux

package hostcli

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/hostagent"
)

func readPlanFile(path string, limit int64, private bool) ([]byte, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return nil, errors.New("input path must be absolute and clean")
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}

	if resolved != path {
		return nil, errors.New("input path must not contain symlinks")
	}

	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_CLOEXEC|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), path)

	return readBoundedPlan(limit, private, f)
}

func readBoundedPlan(limit int64, private bool, f *os.File) ([]byte, error) {
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if err := validatePlanFile(limit, private, info); err != nil {
		return nil, err
	}

	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}

	if int64(len(raw)) > limit {
		return nil, errors.New("input exceeds size limit")
	}

	after, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return nil, errors.New("input changed while reading")
	}

	return raw, nil
}

func validatePlanFile(limit int64, private bool, info os.FileInfo) error {
	if !info.Mode().IsRegular() || info.Size() > limit {
		return errors.New("input must be a regular file within the size limit")
	}

	if private {
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || stat.Nlink != 1 || int64(stat.Uid) != int64(os.Geteuid()) || info.Mode().Perm()&0o077 != 0 {
			return errors.New("private input must be owned, unlinked and inaccessible to group or others")
		}
	}

	return nil
}

func readInspection(path string) ([]byte, error) { return readPlanFile(path, 1<<20, false) }

func registerAgentPlan(parent *cobra.Command) {
	var (
		inspection, address string
		in                  agent.QuadletInputs
	)

	command := &cobra.Command{
		Use:   "plan",
		Short: "Render an offline HostAgent unit from an explicit network observation",
		Args:  cobra.NoArgs,
	}
	command.RunE = func(c *cobra.Command, _ []string) error {
		if flagBool(c, "dry-run") {
			return errors.New("agent plan reads a fixture and cannot run with --dry-run")
		}

		if flagBool(c, jsonFormat) {
			return errors.New("agent plan does not produce JSON")
		}

		raw, err := readInspection(inspection)
		if err != nil {
			return fmt.Errorf("network inspection: %w", err)
		}

		plan, err := hostagent.PlanInstall(raw, address, in)
		if err != nil {
			return err
		}

		_, err = fmt.Fprint(c.OutOrStdout(), plan.Unit)

		return err
	}
	command.Flags().
		StringVar(&inspection, "network-inspection", "", "absolute path to a Kind network inspection JSON fixture")
	command.Flags().StringVar(&address, "address", "", "optional agent IPv4 override")
	command.Flags().StringVar(&in.Image, commandImage, "", "digest-pinned provider image")
	command.Flags().StringVar(&in.Root, "root", "", "absolute host-agent root")
	command.Flags().StringVar(&in.RuntimeDir, "runtime-dir", "", "absolute user runtime directory")
	command.Flags().StringVar(&in.UnitDir, "unit-dir", "", "absolute systemd user unit directory")
	command.Flags().StringVar(&in.CloudHypervisor, "cloud-hypervisor", "", "absolute Cloud Hypervisor path")
	command.Flags().StringVar(&in.SocketRoot, "socket-root", "", "absolute HostAgent socket directory on the host")
	parent.AddCommand(command)
}
