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
	info, err := os.Lstat(source)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() != 32<<20 {
		return fmt.Errorf("source must be a 32 MiB regular file")
	}
	in, err := os.Open(source)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, in.Close()) }()
	opened, err := in.Stat()
	if err != nil || !os.SameFile(info, opened) {
		return fmt.Errorf("source changed while opening")
	}
	out, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if e := out.Close(); err == nil {
			err = e
		}
		if err != nil {
			_ = os.Remove(destination)
		}
	}()
	if err = qcow.Encode(ctx, in, info.Size(), out); err != nil {
		return err
	}
	return out.Sync()
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: encode SOURCE.raw DESTINATION.qcow2")
		os.Exit(2)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := encode(ctx, os.Args[1], os.Args[2]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
