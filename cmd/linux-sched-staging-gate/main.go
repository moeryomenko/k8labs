// linux-sched-staging-gate checks local scheduler staging inputs without executing them.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func requiredSchedulers() []string { return []string{"scx_mavd", "scx_mlfq", "scx_nitosis"} }

type result struct {
	StagingScript bool            `json:"staging_script"`
	Binaries      map[string]bool `json:"binaries"`
}

func regular(path string) bool { s, err := os.Stat(path); return err == nil && s.Mode().IsRegular() }

func check(root, scx string) (result, bool) {
	r := result{
		StagingScript: regular(filepath.Join(root, "research", "linux-sched", "experiments", "stage-scx.sh")),
		Binaries:      map[string]bool{},
	}

	ok := r.StagingScript
	for _, name := range requiredSchedulers() {
		r.Binaries[name] = regular(filepath.Join(scx, "target", "release", name))
		ok = ok && r.Binaries[name]
	}

	return r, ok
}

func main() {
	root := flag.String("root", ".", "repository root")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	scx, set := os.LookupEnv("LINUX_SCHED_SCX_ROOT")
	if !set {
		scx = filepath.Join(*root, "..", "scx")
	}

	r, ok := check(*root, scx)
	if err := json.NewEncoder(os.Stdout).Encode(r); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if !ok {
		fmt.Fprintln(os.Stderr, "staging gate: missing inputs")
		os.Exit(1)
	}

	fmt.Println("staging gate OK")
}
