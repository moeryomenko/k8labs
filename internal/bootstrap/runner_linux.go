//go:build linux

package bootstrap

import (
	"context"
	"errors"
	"path/filepath"

	"github.com/moeryomenko/k8labs/internal/execx"
)

// KubectlProcess uses the caller's explicit environment and kubeconfig.
// The target guard must retain the lease over that file until Run returns.
type KubectlProcess struct {
	binary, kubeconfig string
	env                []string
}

func NewKubectlProcess(binary, kubeconfig string, env []string) (*KubectlProcess, error) {
	if !absoluteFilePath(binary) || !absoluteFilePath(kubeconfig) || env == nil {
		return nil, errors.New("absolute kubectl and kubeconfig paths and explicit environment required")
	}

	return &KubectlProcess{binary: binary, kubeconfig: kubeconfig, env: append([]string{}, env...)}, nil
}

func absoluteFilePath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && path != "/"
}

func (r *KubectlProcess) Run(ctx context.Context, args []string, input []byte) ([]byte, error) {
	if err := requireDeadline(ctx); err != nil {
		return nil, err
	}

	result, err := execx.Run(ctx, execx.Request{
		Path:        r.binary,
		Args:        append([]string{"--kubeconfig", r.kubeconfig}, args...),
		Env:         r.env,
		Stdin:       input,
		OutputLimit: 1 << 20,
	})

	return result.Stdout, err
}
