package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/firmware"
)

func main() {
	root := flag.String("edk2-root", "", "EDK2 checkout")
	driver := flag.String("driver-dir", "", "enrollment driver")

	flag.Parse()

	if *root == "" || *driver == "" || flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "--edk2-root and --driver-dir are required")
		os.Exit(2)
	}

	a, e := filepath.Abs(*root)
	if e == nil {
		var b string

		b, e = filepath.Abs(*driver)
		if e == nil {
			e = firmware.Wire(a, b)
		}
	}

	if e != nil {
		fmt.Fprintln(os.Stderr, e)
		os.Exit(1)
	}

	fmt.Println("wired k8labs Secure Boot enrollment driver")
}
