package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/moeryomenko/k8labs/internal/cli"
)

func main() { os.Exit(mainExit()) }

func mainExit() int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := cli.Execute(ctx, cli.New(os.Stdout, os.Stderr), os.Args[1:]); err != nil {
		code := cli.ExitCode(err)
		if code == 1 {
			fmt.Fprintln(os.Stderr, "error:", err)
		} else {
			fmt.Fprintln(os.Stderr, err)
		}

		return code
	}

	return 0
}
