package host

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

const K8netdService = "k8netd.service"

type K8netdState struct {
	Service     ServiceState
	SocketPath  string
	SocketReady bool
}

// InspectK8netd checks the user unit and control-socket type without writes.
func InspectK8netd(
	ctx context.Context,
	run Runner,
	systemctl string,
	env []string,
	runtimeRoot string,
) (K8netdState, error) {
	var state K8netdState
	if !filepath.IsAbs(runtimeRoot) {
		return state, errors.New("absolute runtime root required")
	}

	svc, err := inspectService(ctx, run, systemctl, env, K8netdService)
	if err != nil {
		return state, err
	}

	state.Service = svc
	state.SocketPath = filepath.Join(runtimeRoot, "k8snet", "control.sock")

	info, err := os.Lstat(state.SocketPath)
	if errors.Is(err, os.ErrNotExist) {
		return state, nil
	}

	if err != nil {
		return state, err
	}

	state.SocketReady = info.Mode()&os.ModeSocket != 0

	return state, nil
}
