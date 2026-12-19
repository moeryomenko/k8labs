//go:build linux

// Package execx runs bounded local tools without a shell.
package execx

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

type Request struct {
	Path        string
	Args        []string
	Env         []string
	Dir         string
	OutputLimit int
	Stdin       []byte
}
type Result struct {
	Stdout, Stderr []byte
	ExitCode       int
}
type bounded struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	remaining int
	overflow  bool
}

func (b *bounded) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	n := len(p)
	if len(p) > b.remaining {
		p = p[:b.remaining]
		b.overflow = true
	}

	b.buf.Write(p)
	b.remaining -= len(p)

	return n, nil
}

func (b *bounded) snapshot() ([]byte, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()

	return bytes.Clone(b.buf.Bytes()), b.overflow
}

// Run requires an absolute executable and an already bounded context. It does
// not inherit the environment. It kills the process group on cancellation; it
// does not replace an external watchdog if this host process disappears.
func Run(ctx context.Context, req Request) (Result, error) {
	var out Result
	if _, ok := ctx.Deadline(); !ok {
		return out, errors.New("process requires deadline")
	}

	if !filepath.IsAbs(req.Path) || req.OutputLimit <= 0 {
		return out, errors.New("absolute executable and positive output limit required")
	}

	return runProcess(ctx, req)
}

func runProcess(ctx context.Context, req Request) (Result, error) {
	var out Result
	if req.Dir != "" && !filepath.IsAbs(req.Dir) {
		return out, errors.New("working directory must be absolute")
	}

	if err := ctx.Err(); err != nil {
		return out, err
	}

	cmd := exec.CommandContext(
		ctx,
		req.Path,
		req.Args...) // #nosec G204 -- executing the caller-selected absolute path is this API's purpose.
	cmd.Env = append([]string{}, req.Env...)
	cmd.Dir = req.Dir
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.WaitDelay = time.Second
	stdout := &bounded{remaining: req.OutputLimit}
	stderr := &bounded{remaining: req.OutputLimit}
	cmd.Stdin = bytes.NewReader(req.Stdin)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}

		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}

		return err
	}
	err := cmd.Run()

	var over1, over2 bool

	out.Stdout, over1 = stdout.snapshot()

	out.Stderr, over2 = stderr.snapshot()
	if cmd.ProcessState != nil {
		out.ExitCode = cmd.ProcessState.ExitCode()
	} else {
		out.ExitCode = -1
	}

	if ctx.Err() != nil {
		return out, ctx.Err()
	}

	if over1 || over2 {
		return out, fmt.Errorf("process output exceeded limit")
	}

	return out, err
}
