// Command migration-capture regenerates offline synthetic migration fixtures.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/syntheticgen"
	"github.com/moeryomenko/k8labs/internal/lockfile"
	"github.com/moeryomenko/k8labs/internal/tempfile"
)

const (
	base       = "5ac6e73eefbca7cbc8e2a3cbe3230c07e311fbed"
	lockDigest = "8d907f91dadb3a50ecc4142f253a6036201ffd50e7713bce78b8779f2a6fd9af"
)

func jsonBytes(value any) ([]byte, error) {
	b, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return nil, err
	}

	return append(b, '\n'), nil
}

type revisionLookup func(context.Context, string) (string, error)

func gitRevision(ctx context.Context, root string) (string, error) {
	probe, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	// #nosec G702 -- The command is fixed to git rev-parse and root is passed as one -C argument.
	head, err := exec.CommandContext(probe, "git", "-C", root, "rev-parse", "HEAD").Output()
	if err != nil {
		return "", fmt.Errorf("inspect checkout: %w", err)
	}

	return strings.TrimSpace(string(head)), nil
}

func capture(ctx context.Context, checkout, out string, lookup revisionLookup) error {
	root, err := filepath.Abs(checkout)
	if err != nil {
		return err
	}

	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}

	head, err := lookup(ctx, root)
	if err != nil {
		return err
	}

	if head != base {
		return fmt.Errorf("checkout is not the pinned base revision")
	}

	return generate(ctx, root, out)
}

// generate is independent of Git, so the complete artifact comparison also
// runs in source archives without a .git directory.
func generate(ctx context.Context, root, out string) (result error) {
	out, err := freshOutputPath(out)
	if err != nil {
		return err
	}

	checkout, err := os.OpenRoot(root)
	if err != nil {
		return err
	}

	defer func() { result = closeJoined(result, checkout) }()

	artifacts, err := collectArtifacts(ctx, checkout)
	if err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	staging, cleanup, stage, err := openStaging(out)
	if err != nil {
		return err
	}

	defer func() { result = errors.Join(result, cleanup.Close()) }()
	defer func() { result = closeJoined(result, stage) }()

	if err := writeStagedArtifacts(ctx, stage, artifacts); err != nil {
		return err
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err = unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, out, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("publish fresh output: %w", err)
	}

	cleanup.Published()

	return nil
}

func closeJoined(result error, closer interface{ Close() error }) error {
	if err := closer.Close(); err != nil {
		return errors.Join(result, err)
	}

	return result
}

func freshOutputPath(out string) (string, error) {
	out, err := filepath.Abs(out)
	if err != nil {
		return "", err
	}
	// #nosec G703 -- The caller selects the exact new output path.
	if _, err = os.Lstat(out); err == nil {
		return "", fmt.Errorf("output already exists")
	} else if !os.IsNotExist(err) {
		return "", err
	}

	return out, nil
}

func collectArtifacts(ctx context.Context, checkout *os.Root) (map[string][]byte, error) {
	canonical, digest, err := readLockCanonical(checkout)
	if err != nil {
		return nil, err
	}

	artifacts := map[string][]byte{}
	if err := addArtifactJSON(artifacts, "lock.json", map[string]any{"lock_version": 2, "canonical_json_bytes": len(canonical), "sha256": digest}); err != nil {
		return nil, err
	}

	if err := addPlanArtifacts(artifacts); err != nil {
		return nil, err
	}

	if err := addFindingArtifacts(ctx, artifacts); err != nil {
		return nil, err
	}

	if err := addLinuxArtifacts(artifacts); err != nil {
		return nil, err
	}

	if err := addCPUArtifacts(artifacts); err != nil {
		return nil, err
	}

	if len(artifacts) != 22 {
		return nil, fmt.Errorf("internal capture expected 22 files, got %d", len(artifacts))
	}

	return artifacts, nil
}

func readLockCanonical(checkout *os.Root) (canonicalData []byte, canonicalDigest string, resultErr error) {
	raw, err := checkout.ReadFile("tests/cli-fixtures/versions.lock.yaml")
	if err != nil {
		return nil, "", err
	}

	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		return nil, "", err
	}

	digest := fmt.Sprintf("%x", sha256.Sum256(canonical))
	if digest != lockDigest {
		return nil, "", fmt.Errorf("lock digest differs from frozen capture")
	}

	return canonical, digest, nil
}

func addArtifactJSON(artifacts map[string][]byte, name string, v any) error {
	b, e := jsonBytes(v)
	if e == nil {
		artifacts[name] = b
	}

	return e
}

func addJSONMap(artifacts map[string][]byte, prefix string, values map[string]any) error {
	for name, v := range values {
		if err := addArtifactJSON(artifacts, prefix+name, v); err != nil {
			return err
		}
	}

	return nil
}

func addPlanArtifacts(artifacts map[string][]byte) error {
	plans, err := syntheticgen.LegacyPlans()
	if err != nil {
		return err
	}

	return addJSONMap(artifacts, "plans/", plans)
}

func addFindingArtifacts(ctx context.Context, artifacts map[string][]byte) error {
	findings, err := syntheticgen.Findings(ctx)
	if err != nil {
		return err
	}

	return addJSONMap(artifacts, "findings/", findings)
}

func addLinuxArtifacts(artifacts map[string][]byte) error {
	for _, tc := range []struct {
		name           string
		injected, full bool
	}{{"null", false, false}, {"injected", true, false}, {"full", true, true}} {
		data, err := syntheticgen.LinuxArtifact(tc.injected, tc.full)
		if err != nil {
			return err
		}

		artifacts["synthetic/linux-"+tc.name+".json"] = data
	}

	return nil
}

func addCPUArtifacts(artifacts map[string][]byte) error {
	cpu, err := syntheticgen.CPUArtifacts()
	if err != nil {
		return err
	}

	for name, data := range cpu {
		artifacts["synthetic/cpu-limits/"+name] = data
	}

	return nil
}

func openStaging(out string) (string, *tempfile.Cleanup, *os.Root, error) {
	staging, err := os.MkdirTemp(filepath.Dir(out), ".migration-capture-")
	if err != nil {
		return "", nil, nil, err
	}

	cleanup, err := tempfile.New(staging, true)
	if err != nil {
		return "", nil, nil, err
	}

	stage, err := os.OpenRoot(staging)
	if err != nil {
		return "", nil, nil, errors.Join(err, cleanup.Close())
	}

	return staging, cleanup, stage, nil
}

func writeStagedArtifacts(ctx context.Context, stage *os.Root, artifacts map[string][]byte) error {
	for name, data := range artifacts {
		if err := ctx.Err(); err != nil {
			return err
		}

		path := filepath.FromSlash(name)
		if err := stage.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return err
		}

		if err := stage.WriteFile(path, data, 0o600); err != nil {
			return err
		}
	}

	return nil
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: migration-capture CHECKOUT NEW_OUTPUT")
		os.Exit(2)
	}

	if err := capture(context.Background(), os.Args[1], os.Args[2], gitRevision); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	fmt.Println("generated 22 offline synthetic reference artifacts")
}
