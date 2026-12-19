package main

import (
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
	raw, err := os.ReadFile(*lock)
	if err == nil {
		err = lockfile.Validate(raw)
	}
	var inventory cache.Inventory
	if err == nil {
		inventory, err = cache.ReadInventory(raw)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	provided := false
	flag.Visit(func(f *flag.Flag) {
		if f.Name == "lock-digest" {
			provided = true
		}
	})
	if provided && *digest != inventory.Digest {
		fmt.Fprintln(os.Stderr, "offline lock digest does not match the supplied lock")
		os.Exit(1)
	}
	problems := inventory.Verify(*root)
	if len(problems) > 0 {
		fmt.Fprintf(
			os.Stderr,
			"offline cache is incomplete for lock %s: %s\n",
			inventory.Digest,
			strings.Join(problems, "; "),
		)
		os.Exit(1)
	}
	fmt.Println(inventory.Directory(*root))
}
