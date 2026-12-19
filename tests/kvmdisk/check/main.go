//go:build linux

// check validates that a qemu-img-checked snapshot is standalone and hashes it.
package main

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"

	"github.com/moeryomenko/k8labs/internal/snapshot"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "expected image path")
		os.Exit(2)
	}
	// #nosec G703 -- The caller selects the exact image to validate.
	f, e := os.Open(os.Args[1])
	if e != nil {
		fail(e)
	}
	defer func() { _ = f.Close() }()

	var magic [4]byte
	if _, e = io.ReadFull(f, magic[:]); e != nil || string(magic[:]) != "QFI\xfb" {
		fail(fmt.Errorf("not qcow2"))
	}

	backing, e := snapshot.ReadBacking(os.Args[1])
	if e != nil || backing != "" {
		fail(fmt.Errorf("invalid standalone image: %w", e))
	}

	if _, e = f.Seek(0, 0); e != nil {
		fail(e)
	}

	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		fail(e)
	}

	fmt.Printf("%x\n", h.Sum(nil))
}
func fail(e error) { fmt.Fprintln(os.Stderr, e); os.Exit(1) }
