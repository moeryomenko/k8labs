package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

func main() {
	path := flag.String("lock", "versions.lock.yaml", "lock file")
	asJSON := flag.Bool("json", false, "emit canonical JSON")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	raw, err := os.ReadFile(*path)
	if err == nil {
		err = lockfile.Validate(raw)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}

	if *asJSON {
		raw, err = lockfile.Canonical(raw)
		if err == nil {
			_, err = os.Stdout.Write(raw)
		}
	} else {
		var d string

		d, err = lockfile.Digest(raw)
		if err == nil {
			_, err = fmt.Println("lock_sha256=" + d)
		}
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
