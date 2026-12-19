// Package host contains bounded, explicit host inspection adapters.
package host

import (
	"context"
	"errors"
	"strings"

	"github.com/moeryomenko/k8labs/internal/execx"
)

const HostAgentService = "k8labs-hypervisor-agent.service"

type (
	Runner       func(context.Context, execx.Request) (execx.Result, error)
	ServiceState struct {
		LoadState   string
		ActiveState string
		SubState    string
	}
)

// InspectAgent observes the user service without starting or repairing it.
func InspectAgent(ctx context.Context, run Runner, systemctl string, env []string) (ServiceState, error) {
	return inspectService(ctx, run, systemctl, env, HostAgentService)
}

func inspectService(
	ctx context.Context,
	run Runner,
	systemctl string,
	env []string,
	unit string,
) (ServiceState, error) {
	var state ServiceState
	if run == nil {
		return state, errors.New("missing process runner")
	}

	res, err := run(
		ctx,
		execx.Request{
			Path:        systemctl,
			Args:        []string{"--user", "show", "--property=LoadState,ActiveState,SubState", "--", unit},
			Env:         env,
			OutputLimit: 4096,
		},
	)
	if err != nil {
		return state, err
	}

	return parseServiceState(state, res)
}

func parseServiceState(state ServiceState, res execx.Result) (ServiceState, error) {
	if res.ExitCode != 0 {
		return state, errors.New("systemctl failed")
	}

	seen := map[string]bool{}

	for line := range strings.SplitSeq(strings.TrimSpace(string(res.Stdout)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok || seen[key] || value == "" {
			return state, errors.New("invalid systemd response")
		}

		seen[key] = true
		switch key {
		case "LoadState":
			state.LoadState = value
		case "ActiveState":
			state.ActiveState = value
		case "SubState":
			state.SubState = value
		default:
			return state, errors.New("unexpected systemd property")
		}
	}

	if len(seen) != 3 {
		return state, errors.New("incomplete systemd response")
	}

	return state, nil
}
