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

func run(ctx context.Context, args []string, out, errout io.Writer) int {
	f := flag.NewFlagSet("cpu-limits-phase8-loadgen", flag.ContinueOnError)
	f.SetOutput(errout)
	var c loadgen.Config
	var duration, warmup, timeout int
	var output string
	f.StringVar(&c.URL, "url", "", "target base URL")
	f.StringVar(&c.Mode, "mode", "open", "open or closed")
	f.StringVar(&c.Mix, "mix", "balanced", "request mix")
	f.Float64Var(&c.Rate, "rate", 50, "offered requests per second")
	f.IntVar(&c.Concurrency, "concurrency", 8, "closed-loop workers")
	f.IntVar(&duration, "duration-secs", 60, "measurement seconds")
	f.IntVar(&warmup, "warmup-secs", 10, "warmup seconds")
	f.IntVar(&timeout, "timeout-ms", 5000, "request timeout")
	f.StringVar(&output, "output", "", "optional new report file")
	if err := f.Parse(args); err != nil || f.NArg() != 0 || duration < 1 || duration > 86400 || warmup < 0 ||
		warmup > 86400 ||
		timeout < 1 ||
		timeout > 300000 {
		_, _ = fmt.Fprintln(errout, "invalid flags or duration")
		return 2
	}
	c.Duration = time.Duration(duration) * time.Second
	c.Warmup = time.Duration(warmup) * time.Second
	c.Timeout = time.Duration(timeout) * time.Millisecond
	if err := c.Validate(); err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 2
	}
	if output != "" {
		if _, err := os.Lstat(output); err == nil || !os.IsNotExist(err) {
			_, _ = fmt.Fprintln(errout, "report destination already exists or is inaccessible")
			return 1
		}
	}
	report, err := loadgen.Run(
		ctx,
		c,
		&http.Client{Transport: &http.Transport{MaxIdleConnsPerHost: max(c.Concurrency, 64)}},
	)
	if err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}
	data = append(data, '\n')
	if output != "" {
		dst, err := os.OpenFile(output, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err != nil {
			_, _ = fmt.Fprintln(errout, err)
			return 1
		}
		_, writeErr := dst.Write(data)
		closeErr := dst.Close()
		if writeErr != nil || closeErr != nil {
			_, _ = fmt.Fprintln(errout, "cannot write report:", writeErr, closeErr)
			return 1
		}
	}
	if _, err = out.Write(data); err != nil {
		_, _ = fmt.Fprintln(errout, err)
		return 1
	}
	if !report.Valid {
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
