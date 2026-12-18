package main

import (
	"errors"
	"flag"
	"io"
	"os"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/experiment/cpulimitsworkload"
)

// renderCommand writes a manifest only to stdout. It does not apply the Pod.
func renderCommand(args []string, out io.Writer) error {
	f := flag.NewFlagSet("render", flag.ContinueOnError)
	f.SetOutput(io.Discard)
	path := f.String("manifest", "", "")
	workload := f.String("workload", "", "")
	policy := f.String("policy", "", "")
	node := f.String("node", "", "")
	runID := f.String("run-id", "", "")
	fit := f.String("fit-cpu", "", "")
	low := f.String("low-cpu", "", "")
	if err := f.Parse(args); err != nil {
		return err
	}
	if f.NArg() != 0 || *path == "" {
		return errors.New("manifest and workload parameters are required")
	}
	fd, err := unix.Open(*path, unix.O_RDONLY|unix.O_NONBLOCK|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(fd), *path)
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("manifest must be a regular file")
	}
	source, err := io.ReadAll(io.LimitReader(file, (4<<20)+1))
	if err != nil {
		return err
	}
	rendered, err := cpulimitsworkload.Render(source, *workload, *policy, *node, *runID, *fit, *low)
	if err != nil {
		return err
	}
	n, err := out.Write(rendered)
	if err == nil && n != len(rendered) {
		return io.ErrShortWrite
	}
	return err
}
