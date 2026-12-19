// Test-only adapter for the production qcow2 encoder.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/moeryomenko/k8labs/internal/qcow"
)

func encode(ctx context.Context, source, destination string) (err error) {
	in, size, err := openVerifiedSource(source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	// #nosec G703 -- DESTINATION is caller-selected and must not already exist.
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if e := out.Close(); err == nil {
			err = e
		}

		if err != nil {
			// #nosec G703 -- Clean up the caller-selected destination after failed encoding.
			_ = os.Remove(destination)
		}
	}()

	if err := qcow.Encode(ctx, in, size, out); err != nil {
		return err
	}

	return out.Sync()
}

func openVerifiedSource(source string) (*os.File, int64, error) {
	// #nosec G703 -- SOURCE is the exact image path selected by the caller.
	info, err := os.Lstat(source)
	if err != nil {
		return nil, 0, err
	}

	if !info.Mode().IsRegular() || info.Size() != 32<<20 {
		return nil, 0, fmt.Errorf("source must be a 32 MiB regular file")
	}
	// #nosec G703 -- SOURCE is caller-selected and the opened file is checked against Lstat.
	in, err := os.Open(source)
	if err != nil {
		return nil, 0, err
	}

	opened, err := in.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return nil, 0, errors.Join(fmt.Errorf("source changed while opening"), in.Close())
	}

	return in, info.Size(), nil
}

func main() { os.Exit(mainExit()) }

func mainExit() int {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: encode SOURCE.raw DESTINATION.qcow2")
		return 2
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	if err := encode(ctx, os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	return 0
}
