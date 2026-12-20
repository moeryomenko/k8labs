//go:build linux

package hostagent

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/execx"
)

// ExecSystemdRunner runs the explicitly selected systemctl executable with a
// fixed environment. Callers must retain the unit guard and fence throughout.
type ExecSystemdRunner struct {
	path string
	env  []string
}

func NewExecSystemdRunner(path string, env []string) (*ExecSystemdRunner, error) {
	if !filepath.IsAbs(path) || env == nil {
		return nil, errors.New("absolute executable and explicit environment required")
	}

	return &ExecSystemdRunner{path: path, env: append([]string{}, env...)}, nil
}

func (r *ExecSystemdRunner) Run(ctx context.Context, args []string) error {
	if err := requireLiveDeadline(ctx); err != nil {
		return err
	}

	_, err := execx.Run(ctx, execx.Request{Path: r.path, Args: args, Env: r.env, OutputLimit: 4096})

	return err
}
