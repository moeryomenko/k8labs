package main

import (
	"context"
	"flag"
	"fmt"
	"os"

	"github.com/moeryomenko/k8labs/internal/kernelsource"
)

func main() {
	root := flag.String("source-root", "", "kernel source directory")
	pin := flag.String("pinned-file", "", "alternate pin file")
	printValue := flag.Bool("print-pinned", false, "print built-in pin")

	flag.Parse()

	if flag.NArg() != 0 {
		fmt.Fprintln(os.Stderr, "unexpected arguments")
		os.Exit(2)
	}

	if *printValue {
		fmt.Println(kernelsource.Commit, kernelsource.Tag)
		return
	}

	p, err := kernelsource.Load(*pin)
	if err != nil {
		fmt.Fprintln(os.Stderr, "FAIL:", err)
		os.Exit(1)
	}

	if *root == "" {
		*root = os.Getenv("KERNEL_SOURCE_ROOT")
		if *root == "" {
			*root = os.Getenv("LINUX_SOURCE_ROOT")
		}
	}

	issues := kernelsource.Check(context.Background(), *root, p)
	if len(issues) > 0 {
		for _, issue := range issues {
			fmt.Fprintln(os.Stderr, "FAIL:", issue)
		}

		os.Exit(1)
	}

	fmt.Println("kernel source gate OK")
}
