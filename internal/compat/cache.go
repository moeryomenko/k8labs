package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/config"
)

func verifyCache(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "cache verify", started)
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	explicit, _ := cmd.Flags().GetString("config")
	c, _, err := config.Discover(explicit, cwd)
	if err != nil {
		return err
	}
	if _, err := selectedCluster(cmd, c); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	lockPath := config.ExpandPath(c.Management.LockFile, cwd, home)
	data, err := os.ReadFile(lockPath)
	if err != nil {
		return err
	}
	inv, err := cache.ReadInventory(data)
	if err != nil {
		return err
	}
	cacheRoot := c.Global.CacheRoot
	if c.Management.CacheRoot != "" {
		cacheRoot = c.Management.CacheRoot
	}
	cacheRoot = config.ExpandPath(cacheRoot, cwd, home)
	directory := inv.Directory(cacheRoot)
	var problems []string
	if _, err = os.Stat(directory); os.IsNotExist(
		err,
	) { // #nosec G703 -- cache root is explicitly configured and inventory validates the digest.
		problems = []string{fmt.Sprintf("cache directory is missing: %s", directory)}
	} else if err != nil {
		return err
	} else {
		problems = inv.Verify(cacheRoot)
	}
	if problems == nil {
		problems = []string{}
	}
	report := struct {
		OK        bool     `json:"ok"`
		CacheDir  string   `json:"cache_dir"`
		LockSHA   string   `json:"lock_sha256"`
		Artifacts int      `json:"artifacts"`
		Images    int      `json:"oci_images"`
		Problems  []string `json:"problems"`
	}{len(problems) == 0, directory, inv.Digest, len(inv.Artifacts), len(inv.Images), problems}
	output, _ := cmd.Flags().GetString("output")
	wantJSON, _ := cmd.Flags().GetBool(jsonFormat)
	if output != "" && output != tableFormat && output != jsonFormat {
		return fmt.Errorf("invalid output %q", output)
	}
	var reportErr error
	if !report.OK {
		reportErr = fmt.Errorf("cache error: cache %s is not usable: %d problem(s)", directory, len(problems))
	}
	switch {
	case output == jsonFormat || wantJSON:
		b, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return err
		}
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), string(b)); err != nil {
			return errors.Join(reportErr, err)
		}
	case report.OK:
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "artifact cache ready: %s\n  lock %s pins %d artifact(s) and %d OCI image(s)\n", directory, inv.Digest, len(inv.Artifacts), len(inv.Images)); err != nil {
			return err
		}
	default:
		for _, p := range problems {
			_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "ERROR: %s\n", p)
		}
	}
	if !report.OK {
		return reportErr
	}
	return nil
}

// populateCache admits only explicit local mirrors; network population remains
// unqualified and is never inferred from an artifact URL.
func populateCache(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "cache populate", started)
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	explicit, _ := cmd.Flags().GetString("config")
	c, _, err := config.Discover(explicit, cwd)
	if err != nil {
		return err
	}
	if _, err := selectedCluster(cmd, c); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	mirror, _ := cmd.Flags().GetString("source-dir")
	if mirror != "" {
		mirror = config.ExpandPath(mirror, cwd, home)
	}
	b, err := os.ReadFile(config.ExpandPath(c.Management.LockFile, cwd, home))
	if err != nil {
		return err
	}
	root, _ := cmd.Flags().GetString("isolated-root")
	if root == "" {
		return fmt.Errorf("cache error: --isolated-root is required for local population")
	}
	root = config.ExpandPath(root, cwd, home)
	if err := rejectActiveOverlap(c, cwd, home, root); err != nil {
		return err
	}

	return populateFromInventory(cmd, mirror, b, root)
}

func populateFromInventory(cmd *cobra.Command, mirror string, b []byte, root string) error {
	_, err := cache.ReadInventory(b)
	if err != nil {
		return err
	}
	dry, _ := cmd.Flags().GetBool("dry-run")
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
	force, _ := cmd.Flags().GetBool("force")
	if force {
		return fmt.Errorf("cache error: force replacement is not supported for immutable generations")
	}
	if dry {
		dir, reused, err := cache.PreviewPopulation(cmd.Context(), root, mirror, b)
		if err != nil {
			return err
		}
		if jsonMode {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
				Directory string `json:"directory"`
				DryRun    bool   `json:"dry_run"`
				Reused    bool   `json:"reused"`
				Mutation  bool   `json:"mutation"`
			}{dir, true, reused, false})
		}
		if reused {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "verified existing cache: %s\n", dir)
		} else {
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "would populate %s from %s\n", dir, mirror)
		}
		return err
	}
	dir, err := cache.PopulateContext(cmd.Context(), root, mirror, b)
	if err != nil {
		return err
	}
	if jsonMode {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
			Directory string `json:"directory"`
			DryRun    bool   `json:"dry_run"`
			Ready     bool   `json:"ready"`
		}{dir, false, true})
	}
	_, err = fmt.Fprintf(cmd.OutOrStdout(), "artifact cache ready: %s\n", dir)
	return err
}

func pruneCache(cmd *cobra.Command, args []string) error {
	started := time.Now()
	defer timing(cmd, "cache prune", started)
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	explicit, _ := cmd.Flags().GetString("config")
	c, _, err := config.Discover(explicit, cwd)
	if err != nil {
		return err
	}
	if _, err := selectedCluster(cmd, c); err != nil {
		return err
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	root, _ := cmd.Flags().GetString("isolated-root")
	if root == "" {
		return fmt.Errorf("cache error: --isolated-root is required for pruning")
	}
	root = config.ExpandPath(root, cwd, home)
	if err := rejectActiveOverlap(c, cwd, home, root); err != nil {
		return err
	}
	b, err := os.ReadFile(config.ExpandPath(c.Management.LockFile, cwd, home))
	if err != nil {
		return err
	}
	return pruneFromInventory(cmd, root, b)
}

func pruneFromInventory(cmd *cobra.Command, root string, b []byte) error {
	inv, err := cache.ReadInventory(b)
	if err != nil {
		return err
	}
	dry, _ := cmd.Flags().GetBool("dry-run")
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)
	ids, err := cache.PruneContext(cmd.Context(), root, inv.Digest, dry)
	if err != nil {
		return err
	}
	if jsonMode {
		return json.NewEncoder(cmd.OutOrStdout()).Encode(struct {
			DryRun      bool     `json:"dry_run"`
			Generations []string `json:"generations"`
		}{dry, ids})
	}
	for _, id := range ids {
		verb := "removed"
		if dry {
			verb = "would remove"
		}
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s locks/%s\n", verb, id); err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "no stale cache generations under %s\n", filepath.Join(root, "locks")); err != nil {
			return err
		}
	}
	return nil
}

// Isolated writes must never target or contain the configured active cache.
func rejectActiveOverlap(c config.Config, cwd, home, root string) error {
	active := c.Global.CacheRoot
	if c.Management.CacheRoot != "" {
		active = c.Management.CacheRoot
	}
	active = config.ExpandPath(active, cwd, home)
	active, err := resolvePossible(active)
	if err != nil {
		return err
	}
	root, err = resolvePossible(root)
	if err != nil {
		return err
	}
	inside := func(a, b string) bool {
		rel, err := filepath.Rel(a, b)
		return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
	}
	if inside(active, root) || inside(root, active) {
		return fmt.Errorf("cache error: isolated root overlaps configured active cache")
	}
	return nil
}

func resolvePossible(p string) (string, error) {
	p = filepath.Clean(p)
	var suffix []string
	for {
		r, err := filepath.EvalSymlinks(p)
		if err == nil {
			for _, s := range slices.Backward(suffix) {
				r = filepath.Join(r, s)
			}
			return r, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", err
		}
		suffix = append(suffix, filepath.Base(p))
		p = parent
	}
}
