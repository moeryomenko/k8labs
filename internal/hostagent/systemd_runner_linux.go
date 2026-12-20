//go:build linux

package hostagent

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/host"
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
	_, err := r.run(ctx, args)
	return err
}

func (r *ExecSystemdRunner) run(ctx context.Context, args []string) (execx.Result, error) {
	if err := requireLiveDeadline(ctx); err != nil {
		return execx.Result{}, err
	}

	return execx.Run(ctx, execx.Request{Path: r.path, Args: args, Env: r.env, OutputLimit: 4096})
}

// NewOwnedSystemdStartBackend also verifies the service loaded by the user
// manager before restart and observation. The supplied guard must verify the
// published Quadlet and hold the host fence over the entire operation.
func NewOwnedSystemdStartBackend(
	runner *ExecSystemdRunner, guard UnitGuard, unitSource, runtimeDir string,
) (*SystemdBackend, error) {
	if runner == nil || !validSocketRootPath(unitSource) || filepath.Base(unitSource) != prepareUnitFileName ||
		!validSocketRootPath(runtimeDir) {
		return nil, errors.New("absolute Quadlet source and user runtime paths required")
	}

	backend, err := NewSystemdBackend(runner, guard)
	if err != nil {
		return nil, err
	}

	want := map[string]string{
		"Id":               host.HostAgentService,
		"LoadState":        "loaded",
		"SourcePath":       unitSource,
		"FragmentPath":     filepath.Join(runtimeDir, "systemd", "generator", host.HostAgentService),
		"DropInPaths":      "",
		"NeedDaemonReload": "no",
	}
	backend.checkLoaded = func(ctx context.Context) error {
		return runner.checkLoadedUnit(ctx, want)
	}

	return backend, nil
}

func (r *ExecSystemdRunner) checkLoadedUnit(ctx context.Context, want map[string]string) error {
	args := []string{
		userFlag, "show", "--property=Id,LoadState,SourcePath,FragmentPath,DropInPaths,NeedDaemonReload",
		"--", host.HostAgentService,
	}

	result, err := r.run(ctx, args)
	if err != nil {
		return err
	}

	seen := make(map[string]bool, len(want))

	for line := range strings.SplitSeq(strings.TrimSuffix(string(result.Stdout), "\n"), "\n") {
		key, value, found := strings.Cut(line, "=")

		expected, known := want[key]
		if !found || !known || seen[key] {
			return errors.New("invalid loaded HostAgent unit identity")
		}

		if value != expected && !allowedSystemdServicePolicy(key, value) {
			return fmt.Errorf("loaded HostAgent unit differs from the approved Quadlet (%s)", key)
		}

		seen[key] = true
	}

	if len(seen) != len(want) {
		return errors.New("incomplete loaded HostAgent unit identity")
	}

	return nil
}

const fedoraAbortPolicy = "/usr/lib/systemd/user/service.d/10-timeout-abort.conf"

// Fedora supplies this policy for every user service. It may affect the
// response to a stop timeout only; refuse any other path or directive.
func allowedSystemdServicePolicy(key, path string) bool {
	if key != "DropInPaths" || path != fedoraAbortPolicy {
		return false
	}

	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || resolved != path {
		return false
	}

	if !isRootOwnedSystemdPolicy(path) {
		return false
	}

	raw, err := os.ReadFile(path)

	return err == nil && isTimeoutAbortPolicy(string(raw))
}

func isRootOwnedSystemdPolicy(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o022 != 0 || info.Size() > 4096 {
		return false
	}

	stat, ok := info.Sys().(*syscall.Stat_t)

	return ok && stat.Uid == 0
}

func isTimeoutAbortPolicy(raw string) bool {
	var directives []string

	for line := range strings.SplitSeq(raw, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") && !strings.HasPrefix(line, ";") {
			directives = append(directives, line)
		}
	}

	return len(directives) == 2 && directives[0] == "[Service]" && directives[1] == "TimeoutStopFailureMode=abort"
}
