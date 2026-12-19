package main

import (
	"fmt"
	"os"
	"path/filepath"
	"unicode/utf8"

	"github.com/moeryomenko/k8labs/internal/manifest"
)

func normalize(data []byte) []byte { return manifest.Normalize(data) }

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: normalize-manifest SOURCE DESTINATION")
		os.Exit(2)
	}
	// #nosec G703 -- SOURCE is the exact input path chosen by the caller.
	data, err := os.ReadFile(os.Args[1])
	if err == nil && !utf8.Valid(data) {
		err = fmt.Errorf("invalid UTF-8 input")
	}

	if err == nil {
		// #nosec G703 -- DESTINATION is the exact output path chosen by the caller.
		err = os.MkdirAll(filepath.Dir(os.Args[2]), 0o755)
	}

	if err == nil {
		// #nosec G703 -- DESTINATION is the exact output path chosen by the caller.
		err = os.WriteFile(os.Args[2], normalize(data), 0o600)
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
