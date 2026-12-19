//go:build linux

// k8labs-guest handles typed, identity-bound guest operations.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/guest"
	"github.com/moeryomenko/k8labs/internal/release"
)

type identityHandler struct{}

func (identityHandler) Handle(_ context.Context, r guest.Request) (string, error) {
	if r.Method != guest.Inspect {
		return "", errors.New("identity only supports inspect")
	}

	return "ready", nil
}

func bootID(context.Context) (string, error) {
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}

	id := strings.TrimSpace(string(b))
	if id == "" {
		return "", errors.New("missing boot identity")
	}

	return id, nil
}

func run(
	ctx context.Context,
	in io.Reader,
	out io.Writer,
	boot func(context.Context) (string, error),
	now func() time.Time,
) error {
	return runConfigured(ctx, in, out, boot, now, nil)
}

func runConfigured(
	ctx context.Context,
	in io.Reader,
	out io.Writer,
	boot func(context.Context) (string, error),
	now func() time.Time,
	load func() (guest.CPUService, error),
) error {
	data, err := io.ReadAll(io.LimitReader(in, 1<<20+1))
	if err != nil {
		return err
	}

	if len(data) > 1<<20 {
		return errors.New("request too large")
	}

	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()

	var req guest.Request
	if err := dec.Decode(&req); err != nil {
		return err
	}

	var extra any
	if err = dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("request must contain one object")
	}

	operations := map[string]guest.Handler{"identity": identityHandler{}}

	if req.Operation == "cpu-burn" && load != nil {
		service, e := load()
		if e != nil {
			return e
		}

		operations["cpu-burn"] = service
	}

	server := guest.Server{BootID: boot, Now: now, Operations: operations}

	resp, err := server.Handle(ctx, req)
	if err != nil {
		return err
	}

	return json.NewEncoder(out).Encode(resp)
}

func main() {
	if len(os.Args) == 2 && os.Args[1] == "--version" {
		if err := printVersion(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		return
	}

	if len(os.Args) == 3 && os.Args[1] == "--monitor" {
		if err := monitor(os.Args[2]); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}

		return
	}

	if len(os.Args) != 1 {
		fmt.Fprintln(os.Stderr, "invalid arguments")
		os.Exit(2)
	}

	if err := runConfigured(context.Background(), os.Stdin, os.Stdout, bootID, time.Now, func() (guest.CPUService, error) { return loadService(configPath) }); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func printVersion() error {
	data, err := release.JSON()
	if err != nil {
		return err
	}

	if _, err := os.Stdout.Write(data); err != nil {
		return err
	}

	return nil
}

func monitor(dest string) error {
	s, err := loadService(configPath)
	if err != nil {
		return err
	}

	return s.Monitor(context.Background(), dest)
}
