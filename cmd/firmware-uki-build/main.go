package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/firmware"
)

func main() {
	root := flag.String("root", ".", "repository root")
	manifest := flag.String("manifest", "", "firmware manifest")

	flag.Bool("check", false, "validate metadata")
	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	if *manifest == "" {
		*manifest = filepath.Join(*root, "firmware_uki_manifest.yaml")
	}

	issues, err := firmware.Check(*manifest, *root)
	if err != nil {
		fmt.Println("ERROR:", err)
		os.Exit(1)
	}

	if len(issues) > 0 {
		for _, issue := range issues {
			fmt.Println("ERROR:", issue)
		}

		os.Exit(1)
	}

	fmt.Println("firmware/UKI metadata OK")
}
