package compat

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/config"
)

type cacheVerifyReport struct {
	OK        bool     `json:"ok"`
	CacheDir  string   `json:"cache_dir"`
	LockSHA   string   `json:"lock_sha256"`
	Artifacts int      `json:"artifacts"`
	Images    int      `json:"oci_images"`
	Problems  []string `json:"problems"`
}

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

	return runVerifyCache(cmd, c, cwd)
}

func runVerifyCache(cmd *cobra.Command, c config.Config, cwd string) error {
	cacheRoot, err := resolveCacheRoot(c, cwd)
	if err != nil {
		return err
	}

	data, err := readConfiguredCacheLock(c, cwd)
	if err != nil {
		return err
	}

	inv, err := cache.ReadInventory(data)
	if err != nil {
		return fmt.Errorf("cache error: %w", err)
	}

	directory := inv.Directory(cacheRoot)

	problems, err := verifyCacheProblems(cacheRoot, directory, inv)
	if err != nil {
		return err
	}

	report := cacheVerifyReport{
		OK:        len(problems) == 0,
		CacheDir:  directory,
		LockSHA:   inv.Digest,
		Artifacts: len(inv.Artifacts),
		Images:    len(inv.Images),
		Problems:  problems,
	}
	output, _ := cmd.Flags().GetString("output")

	wantJSON, _ := cmd.Flags().GetBool(jsonFormat)
	if output != "" && output != tableFormat && output != jsonFormat {
		return fmt.Errorf("invalid output %q", output)
	}

	return writeCacheVerifyReport(cmd, report, output, wantJSON)
}

func resolveCacheRoot(c config.Config, base string) (string, error) {
	cacheRoot := c.Global.CacheRoot
	if c.Management.CacheRoot != "" {
		cacheRoot = c.Management.CacheRoot
	}

	return resolveLegacyPath(cacheRoot, base)
}

func verifyCacheProblems(cacheRoot, directory string, inv cache.Inventory) ([]string, error) {
	var problems []string

	_, statErr := os.Stat(directory) // #nosec G703 -- configured cache root; inventory validates the digest.
	switch {
	case os.IsNotExist(statErr) || errors.Is(statErr, syscall.ENOTDIR):
		problems = []string{fmt.Sprintf("cache directory is missing: %s", directory)}
	case statErr != nil:
		return nil, statErr
	default:
		var err error

		problems, err = inv.VerifyDetailed(cacheRoot)
		if err != nil {
			return nil, err
		}
	}

	if problems == nil {
		problems = []string{}
	}

	return problems, nil
}

func writeCacheVerifyReport(cmd *cobra.Command, report cacheVerifyReport, output string, wantJSON bool) error {
	reportErr := cacheVerifyReportError(report)
	if output == jsonFormat || wantJSON {
		if err := writeCacheVerifyJSON(cmd, report, reportErr); err != nil {
			return err
		}

		return reportErr
	}

	if report.OK {
		return writeCacheReadyLine(cmd, report)
	}

	for _, p := range report.Problems {
		_, _ = fmt.Fprintf(cmd.ErrOrStderr(), "ERROR: %s\n", p)
	}

	return reportErr
}

func cacheVerifyReportError(report cacheVerifyReport) error {
	if report.OK {
		return nil
	}

	return fmt.Errorf("cache error: cache %s is not usable: %d problem(s)", report.CacheDir, len(report.Problems))
}

func writeCacheVerifyJSON(cmd *cobra.Command, report cacheVerifyReport, reportErr error) error {
	encoder := json.NewEncoder(cmd.OutOrStdout())
	encoder.SetIndent("", "  ")
	encoder.SetEscapeHTML(false)

	if err := encoder.Encode(report); err != nil {
		return errors.Join(reportErr, err)
	}

	return nil
}

func writeCacheReadyLine(cmd *cobra.Command, report cacheVerifyReport) error {
	_, err := fmt.Fprintf(
		cmd.OutOrStdout(),
		"artifact cache ready: %s\n  lock %s pins %d artifact(s) and %d OCI image(s)\n",
		report.CacheDir,
		report.LockSHA,
		report.Artifacts,
		report.Images,
	)

	return err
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

	if err := rejectOfflineCachePopulation(cmd); err != nil {
		return err
	}

	root, err := isolatedRootFor(cmd, c, cwd, "local population")
	if err != nil {
		return err
	}

	mirror, _ := cmd.Flags().GetString("source-dir")
	if mirror != "" {
		mirror, err = resolveLegacyPath(mirror, cwd)
		if err != nil {
			return err
		}
	}

	b, err := readConfiguredCacheLock(c, cwd)
	if err != nil {
		return err
	}

	return populateFromInventory(cmd, mirror, b, root)
}

// rejectOfflineCachePopulation refuses before any cache path is touched so
// offline runs never create roots or generations.
func rejectOfflineCachePopulation(cmd *cobra.Command) error {
	offline, _ := cmd.Flags().GetBool("offline")
	if offline || os.Getenv("OFFLINE") == "1" {
		return fmt.Errorf("cache error: OFFLINE=1 forbids cache population from the network")
	}

	return nil
}

func isolatedRootFor(
	cmd *cobra.Command,
	c config.Config,
	cwd, reason string,
) (root string, resultErr error) {
	root, _ = cmd.Flags().GetString("isolated-root")
	if root == "" {
		return "", fmt.Errorf("cache error: --isolated-root is required for %s", reason)
	}

	root, err := resolveLegacyPath(root, cwd)
	if err != nil {
		return "", err
	}

	if err := rejectActiveOverlap(c, cwd, root); err != nil {
		return "", err
	}

	return root, nil
}

func readConfiguredCacheLock(c config.Config, cwd string) ([]byte, error) {
	lockPath, err := resolveLegacyPath(c.Management.LockFile, cwd)
	if err != nil {
		return nil, err
	}

	return readCacheLock(lockPath)
}

func populateFromInventory(cmd *cobra.Command, mirror string, b []byte, root string) error {
	dry, _ := cmd.Flags().GetBool("dry-run")
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)

	force, _ := cmd.Flags().GetBool("force")
	if force {
		return fmt.Errorf("cache error: force replacement is not supported for immutable generations")
	}

	if _, err := cache.ReadInventory(b); err != nil {
		return fmt.Errorf("cache error: %w", err)
	}

	if dry {
		dir, reused, err := cache.PreviewPopulation(cmd.Context(), root, mirror, b)
		if err != nil {
			return err
		}

		if jsonMode {
			encoder := json.NewEncoder(cmd.OutOrStdout())
			encoder.SetEscapeHTML(false)

			return encoder.Encode(struct {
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
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetEscapeHTML(false)

		return encoder.Encode(struct {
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

	root, err := isolatedRootFor(cmd, c, cwd, "pruning")
	if err != nil {
		return err
	}

	b, err := readConfiguredCacheLock(c, cwd)
	if err != nil {
		return err
	}

	return pruneFromInventory(cmd, root, b)
}

func pruneFromInventory(cmd *cobra.Command, root string, b []byte) error {
	inv, err := cache.ReadInventory(b)
	if err != nil {
		return fmt.Errorf("cache error: %w", err)
	}

	dry, _ := cmd.Flags().GetBool("dry-run")
	jsonMode, _ := cmd.Flags().GetBool(jsonFormat)

	ids, err := cache.PruneContext(cmd.Context(), root, inv.Digest, dry)
	if err != nil {
		return err
	}

	if jsonMode {
		encoder := json.NewEncoder(cmd.OutOrStdout())
		encoder.SetEscapeHTML(false)

		return encoder.Encode(struct {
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
func rejectActiveOverlap(c config.Config, cwd, root string) error {
	active, err := resolveCacheRoot(c, cwd)
	if err != nil {
		return err
	}

	active, err = resolvePossible(active)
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

func readCacheLock(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("lock file error: failed to read %s", path)
	}

	if err := validateLockBytes(path, data); err != nil {
		return nil, err
	}

	return data, nil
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
