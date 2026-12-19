// linux-sched-observer-gate checks local observer inputs without cluster access.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

type result struct {
	Manifest  bool `json:"manifest_present"`
	Validator bool `json:"validator_present"`
}

func regular(path string) bool { s, err := os.Stat(path); return err == nil && s.Mode().IsRegular() }

func check(root string) result {
	return result{
		regular(filepath.Join(root, "research", "linux-sched", "observers", "observer-daemonset.yaml")),
		regular(filepath.Join(root, "cmd", "linux-sched-observer-validate", "main.go")),
	}
}

func main() {
	root := flag.String("root", ".", "repository root")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	r := check(*root)
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if !r.Manifest || !r.Validator {
		fmt.Fprintln(os.Stderr, "observer gate: missing inputs")
		os.Exit(1)
	}

	fmt.Println("observer gate OK")
}
