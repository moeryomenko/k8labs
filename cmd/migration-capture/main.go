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
	out, err := filepath.Abs(out)
	if err != nil {
		return err
	}
	// #nosec G703 -- The caller selects the exact new output path.
	if _, err = os.Lstat(out); err == nil {
		return fmt.Errorf("output already exists")
	} else if !os.IsNotExist(err) {
		return err
	}
	checkout, err := os.OpenRoot(root)
	if err != nil {
		return err
	}
	defer func() {
		if e := checkout.Close(); e != nil {
			result = errors.Join(result, e)
		}
	}()
	raw, err := checkout.ReadFile("versions.lock.yaml")
	if err != nil {
		return err
	}
	canonical, err := lockfile.Canonical(raw)
	if err != nil {
		return err
	}
	digest := fmt.Sprintf("%x", sha256.Sum256(canonical))
	if digest != lockDigest {
		return fmt.Errorf("lock digest differs from frozen capture")
	}
	artifacts := map[string][]byte{}
	addJSON := func(name string, v any) error {
		b, e := jsonBytes(v)
		if e == nil {
			artifacts[name] = b
		}
		return e
	}
	if err := addJSON("lock.json", map[string]any{"lock_version": 2, "canonical_json_bytes": len(canonical), "sha256": digest}); err != nil {
		return err
	}
	plans, err := syntheticgen.LegacyPlans()
	if err != nil {
		return err
	}
	for name, v := range plans {
		if err := addJSON("plans/"+name, v); err != nil {
			return err
		}
	}
	findings, err := syntheticgen.Findings(ctx)
	if err != nil {
		return err
	}
	for name, v := range findings {
		if err := addJSON("findings/"+name, v); err != nil {
			return err
		}
	}
	for _, tc := range []struct {
		name           string
		injected, full bool
	}{{"null", false, false}, {"injected", true, false}, {"full", true, true}} {
		artifacts["synthetic/linux-"+tc.name+".json"], err = syntheticgen.LinuxArtifact(tc.injected, tc.full)
		if err != nil {
			return err
		}
	}
	cpu, err := syntheticgen.CPUArtifacts()
	if err != nil {
		return err
	}
	for name, data := range cpu {
		artifacts["synthetic/cpu-limits/"+name] = data
	}
	if len(artifacts) != 22 {
		return fmt.Errorf("internal capture expected 22 files, got %d", len(artifacts))
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	staging, err := os.MkdirTemp(filepath.Dir(out), ".migration-capture-")
	if err != nil {
		return err
	}
	cleanup, err := tempfile.New(staging, true)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, cleanup.Close()) }()
	stage, err := os.OpenRoot(staging)
	if err != nil {
		return err
	}
	defer func() {
		if e := stage.Close(); e != nil {
			result = errors.Join(result, e)
		}
	}()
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
	if err := ctx.Err(); err != nil {
		return err
	}
	if err = unix.Renameat2(unix.AT_FDCWD, staging, unix.AT_FDCWD, out, unix.RENAME_NOREPLACE); err != nil {
		return fmt.Errorf("publish fresh output: %w", err)
	}
	cleanup.Published()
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
