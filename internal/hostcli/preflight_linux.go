//go:build linux

package hostcli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

const hostSettingsLimit = 1 << 20

func runOperationalMutation(c *cobra.Command, name string) error {
	switch name {
	case commandInstall:
		return runAgentInstallPreflight(c)
	case commandStart:
		return runAgentStartPreflight(c)
	case commandSetup, commandTeardown:
		return runNetworkMutationPreflight(c, name)
	default:
		return fmt.Errorf("%s %s is not yet supported", c.Parent().Name(), name)
	}
}

func runNetworkMutationPreflight(c *cobra.Command, name string) error {
	o := options(c)

	selection, err := resolveNetworkSelection(o)
	if err != nil {
		return err
	}

	o.logNetworkSelected(selection.Cluster, selection.bridgeLabel())

	return fmt.Errorf("network error: network %s is not yet supported", name)
}

func runAgentInstallPreflight(c *cobra.Command) error {
	cfg, cwd, err := load(options(c))
	if err != nil {
		return err
	}

	if err := verifyConfiguredCache(cfg, cwd); err != nil {
		return err
	}

	return errors.New("agent error: agent install is not yet supported")
}

func runAgentStartPreflight(c *cobra.Command) error {
	cfg, cwd, err := load(options(c))
	if err != nil {
		return err
	}

	reinstall, err := c.Flags().GetBool("reinstall")
	if err != nil {
		return err
	}

	if reinstall {
		if err := verifyConfiguredCache(cfg, cwd); err != nil {
			return err
		}
	}

	if err := verifyAgentStartInputs(cfg, cwd); err != nil {
		return err
	}

	return errors.New("agent error: agent start is not yet supported")
}

func resolveHostPath(path, cwd string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return config.ExpandPath(path, cwd, ""), nil
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("validation error: cannot expand %q: HOME is not set", path)
	}

	return config.ExpandPath(path, cwd, home), nil
}

func resolveAgentRoot(cfg config.Config, cwd string) (string, error) {
	root, err := resolveHostPath(cfg.Global.AgentConfigDir, cwd)
	if err != nil {
		return "", err
	}

	if root == "/" || !filepath.IsAbs(root) {
		return "", errors.New("agent error: HostAgent configuration directory must not be the filesystem root")
	}

	return root, nil
}

func verifyConfiguredCache(cfg config.Config, cwd string) error {
	lockPath, err := resolveHostPath(cfg.Management.LockFile, cwd)
	if err != nil {
		return err
	}

	raw, err := os.ReadFile(lockPath)
	if err != nil {
		return fmt.Errorf("lock file error: failed to read %s", lockPath)
	}

	if err := validateLockFile(lockPath, raw); err != nil {
		return err
	}

	inventory, err := cache.ReadInventory(raw)
	if err != nil {
		return fmt.Errorf("agent error: verified management cache required: %w", err)
	}

	cacheRoot := cfg.Global.CacheRoot
	if cfg.Management.CacheRoot != "" {
		cacheRoot = cfg.Management.CacheRoot
	}

	root, err := resolveHostPath(cacheRoot, cwd)
	if err != nil {
		return err
	}

	if problems := inventory.Verify(root); len(problems) > 0 {
		return fmt.Errorf("agent error: verified management cache required: %s", strings.Join(problems, "; "))
	}

	return nil
}

func validateLockFile(path string, raw []byte) error {
	err := lockfile.Validate(raw)
	if err == nil {
		return nil
	}

	var problems *lockfile.ProblemsError
	if errors.As(err, &problems) {
		return fmt.Errorf(
			"lock file error: invalid %s\n  - %s",
			path,
			strings.Join(problems.Problems, "\n  - "),
		)
	}

	var schema *lockfile.SchemaError
	if errors.As(err, &schema) {
		return fmt.Errorf("lock file error: invalid %s", path)
	}

	var parse *lockfile.ParseError
	if errors.As(err, &parse) {
		return fmt.Errorf("lock file error: failed to parse %s", path)
	}

	return fmt.Errorf("lock file error: invalid %s", path)
}

func verifyAgentStartInputs(cfg config.Config, cwd string) error {
	root, err := resolveAgentRoot(cfg, cwd)
	if err != nil {
		return err
	}

	cfgSettings, err := readStartSettings(root)
	if err != nil {
		return err
	}

	if !regular(cfgSettings.Unit) {
		return fmt.Errorf(
			"agent error: HostAgent Quadlet is not a regular file: %s; run `k8labs agent install` first",
			cfgSettings.Unit,
		)
	}

	return nil
}

func readStartSettings(root string) (settings, error) {
	var parsed settings

	path := filepath.Join(root, "settings.json")

	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return parsed, fmt.Errorf(
				"agent error: HostAgent settings are missing: %s; run `k8labs agent install` first",
				path,
			)
		}

		return parsed, fmt.Errorf("failed to read %s: %w", path, err)
	}

	if len(data) > hostSettingsLimit {
		return parsed, errors.New("agent error: HostAgent settings too large")
	}

	if err := parseAgentSettings(data, &parsed); err != nil {
		if strings.HasPrefix(err.Error(), "agent error:") {
			return parsed, err
		}

		return parsed, fmt.Errorf("agent error: invalid HostAgent settings: %w", err)
	}

	return parsed, nil
}
