// Command cpu-limits-phase8-loadgen runs an HTTP load measurement.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/moeryomenko/k8labs/internal/phase8/loadgen"
)

func validLoadgenFlags(f *flag.FlagSet, duration, warmup, timeout int) bool {
	return f.NArg() == 0 && duration >= 1 && duration <= 86400 &&
		warmup >= 0 && warmup <= 86400 &&
		timeout >= 1 && timeout <= 300000
}

func parseLoadgenArgs(args []string, errout io.Writer) (config loadgen.Config, output string, ok bool) {
	f := flag.NewFlagSet("cpu-limits-phase8-loadgen", flag.ContinueOnError)
	f.SetOutput(errout)

	var duration, warmup, timeout int

	f.StringVar(&config.URL, "url", "", "target base URL")
	f.StringVar(&config.Mode, "mode", "open", "open or closed")
	f.StringVar(&config.Mix, "mix", "balanced", "request mix")
	f.Float64Var(&config.Rate, "rate", 50, "offered requests per second")
	f.IntVar(&config.Concurrency, "concurrency", 8, "closed-loop workers")
	f.IntVar(&duration, "duration-secs", 60, "measurement seconds")
	f.IntVar(&warmup, "warmup-secs", 10, "warmup seconds")
	f.IntVar(&timeout, "timeout-ms", 5000, "request timeout")
	f.StringVar(&output, "output", "", "optional new report file")

	if err := f.Parse(args); err != nil || !validLoadgenFlags(f, duration, warmup, timeout) {
		_, _ = fmt.Fprintln(errout, "invalid flags or duration")
		return loadgen.Config{}, "", false
	}

	config.Duration = time.Duration(duration) * time.Second
	config.Warmup = time.Duration(warmup) * time.Second

	config.Timeout = time.Duration(timeout) * time.Millisecond
	if err := config.Validate(); err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return loadgen.Config{}, "", false
	}

	return config, output, true
}

func loadgenOutputAvailable(path string) bool {
	if path == "" {
		return true
	}

	_, err := os.Lstat(path)

	return os.IsNotExist(err)
}

func collectLoadgenReport(ctx context.Context, config loadgen.Config) (data []byte, valid bool, err error) {
	report, err := loadgen.Run(
		ctx,
		config,
		&http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: max(config.Concurrency, 64)}},
	)
	if err != nil {
		return nil, false, err
	}

	data, err = json.MarshalIndent(report, "", "  ")
	if err != nil {
		return nil, false, err
	}

	return append(data, '\n'), report.Valid, nil
}

func writeLoadgenReportFile(path string, data []byte, errout io.Writer) bool {
	dst, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return false
	}

	_, writeErr := dst.Write(data)

	closeErr := dst.Close()
	if writeErr != nil || closeErr != nil {
		_, _ = fmt.Fprintln(errout, "cannot write report:", writeErr, closeErr)
		return false
	}

	return true
}

func run(ctx context.Context, args []string, out, errout io.Writer) int {
	config, output, ok := parseLoadgenArgs(args, errout)
	if !ok {
		return 2
	}

	if !loadgenOutputAvailable(output) {
		_, _ = fmt.Fprintln(errout, "report destination already exists or is inaccessible")
		return 1
	}

	data, valid, err := collectLoadgenReport(ctx, config)
	if err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}

	if output != "" && !writeLoadgenReportFile(output, data, errout) {
		return 1
	}

	if _, err = out.Write(data); err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}

	if !valid {
		return 3
	}

	return 0
}
func main() { os.Exit(mainExit()) }

func mainExit() int {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	return run(ctx, os.Args[1:], os.Stdout, os.Stderr)
}
