package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/moeryomenko/k8labs/internal/cache"
	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func main() {
	root := flag.String("cache-root", "", "cache root")
	lock := flag.String("lock", "versions.lock.yaml", "lock file")
	digest := flag.String("lock-digest", "", "expected lock digest")
	network := flag.Bool("network-operation", false, "network operation")

	flag.Parse()

	if *root == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "--cache-root is required")
		os.Exit(2)
	}

	if os.Getenv("OFFLINE") != "1" {
		return
	}

	if *network {
		fmt.Fprintln(os.Stderr, "OFFLINE=1 forbids network access; use verified local cache and registry artifacts")
		os.Exit(1)
	}

	provided := flagProvided("lock-digest")

	path, err := runOffline(*root, *lock, *digest, provided)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	fmt.Println(path)
}

func flagProvided(name string) bool {
	provided := false

	flag.Visit(func(f *flag.Flag) {
		if f.Name == name {
			provided = true
		}
	})

	return provided
}

func runOffline(root, lock, digest string, digestProvided bool) (string, error) {
	inventory, err := loadOfflineInventory(lock)
	if err != nil {
		return "", err
	}

	if digestProvided && digest != inventory.Digest {
		return "", errors.New("offline lock digest does not match the supplied lock")
	}

	problems := inventory.Verify(root)
	if len(problems) > 0 {
		return "", fmt.Errorf(
			"offline cache is incomplete for lock %s: %s",
			inventory.Digest,
			strings.Join(problems, "; "),
		)
	}

	return inventory.Directory(root), nil
}

func loadOfflineInventory(lock string) (cache.Inventory, error) {
	raw, err := os.ReadFile(lock)
	if err != nil {
		return cache.Inventory{}, err
	}

	if err := lockfile.Validate(raw); err != nil {
		return cache.Inventory{}, err
	}

	inventory, err := cache.ReadInventory(raw)
	if err != nil {
		return cache.Inventory{}, err
	}

	return inventory, nil
}
