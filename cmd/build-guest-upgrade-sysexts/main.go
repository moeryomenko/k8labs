package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	"github.com/moeryomenko/k8labs/internal/guestupgrade"
)

func main() {
	lock := flag.String("lock", "versions.lock.yaml", "lock file")
	cache := flag.String("cache-root", "", "cache directory")
	repo := flag.String("repo-root", ".", "repository root")
	out := flag.String("output-dir", "", "new output directory")
	version := flag.String("kubernetes-version", "", "optional upgrade version")

	flag.Parse()

	if *cache == "" || *out == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "--cache-root and --output-dir are required")
		os.Exit(2)
	}

	raw, err := os.ReadFile(*lock)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if _, err = exec.LookPath("mksquashfs"); err != nil {
		fmt.Fprintln(os.Stderr, "mksquashfs is required")
		os.Exit(1)
	}

	cachePath, err := filepath.Abs(*cache)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	repoPath, err := filepath.Abs(*repo)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	outputPath, err := filepath.Abs(*out)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	ctx, cancel := context.WithTimeout(context.Background(), time.Hour)

	err = func() error {
		defer cancel()

		return guestupgrade.Build(
			ctx,
			raw,
			cachePath,
			repoPath,
			outputPath,
			*version,
			func(ctx context.Context, script, repo, source, name string) error {
				cmd := exec.CommandContext(ctx, "sh", script, "sysext", source, name)
				cmd.Dir = repo
				cmd.Stdout = os.Stderr
				cmd.Stderr = os.Stderr

				return cmd.Run()
			},
		)
	}()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	fmt.Println("built Kubernetes stage(s) under", outputPath)
}
