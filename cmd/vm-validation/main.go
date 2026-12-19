package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/vmvalidation"
)

func main() {
	asJSON := flag.Bool("json", false, "emit JSON report")
	run := flag.Bool("run-vm", false, "run a qualified disposable VM")
	root := flag.String("repo-root", ".", "repository root")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	path, err := filepath.Abs(*root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	_, kvmErr := os.Stat("/dev/kvm")
	_, hypervisorErr := exec.LookPath("cloud-hypervisor")

	report := vmvalidation.Preflight(path, kvmErr == nil, hypervisorErr == nil)
	if *run {
		report.Status = "FAIL"
		report.Errors = append(
			report.Errors,
			"live VM dispatch requires a qualified namespace, pinned inputs and serial witness adapter; not configured",
		)
	}

	switch {
	case *asJSON:
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		err = encoder.Encode(report)
	case len(report.Errors) > 0:
		for _, e := range report.Errors {
			fmt.Fprintln(os.Stderr, "FAIL:", e)
		}
	default:
		fmt.Println("validation prerequisites OK")
	}

	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if report.Status != "PASS" {
		os.Exit(1)
	}
}
