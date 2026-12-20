//go:build linux

package cluster

import (
	"context"
	"errors"
	"fmt"
	"os/exec"

	"github.com/moeryomenko/k8labs/internal/execx"
)

// ProcessRunner executes commands with an explicit environment and output cap.
type ProcessRunner struct {
	Env         []string
	OutputLimit int
}

// Run executes a command within the supplied timeout and parent context.
func (r ProcessRunner) Run(ctx context.Context, spec CommandSpec, options CommandOptions) (string, error) {
	if options.Timeout <= 0 {
		return "", errors.New("positive command timeout required")
	}

	ctx, cancel := context.WithTimeout(ctx, options.Timeout)
	defer cancel()

	result, err := execx.Run(
		ctx,
		execx.Request{Path: spec.Program, Args: spec.Args, Env: r.Env, OutputLimit: r.OutputLimit},
	)

	output := string(result.Stdout)
	if err == nil {
		return output, nil
	}

	var exit *exec.ExitError
	if errors.As(err, &exit) && result.ExitCode > 0 {
		return output, &ExitError{Command: spec.String(), Code: result.ExitCode, Output: string(result.Stderr)}
	}

	return output, fmt.Errorf("run %s: %w", spec.Program, err)
}
