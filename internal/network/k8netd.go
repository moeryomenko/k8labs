package network

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const (
	// DefaultK8netdUnit is the default k8netd user unit.
	DefaultK8netdUnit = "k8netd.service"
	// ControlSocket is the socket k8netd publishes in its runtime directory.
	ControlSocket = "control.sock"
	// RuntimeDirectory is the directory beneath XDG_RUNTIME_DIR owned by k8netd.
	RuntimeDirectory = "k8snet"

	tokenUser     = "--user"
	tokenStart    = "start"
	tokenStop     = "stop"
	tokenIsActive = "is-active"
	tokenQuiet    = "--quiet"
)

// K8netd identifies the k8netd user unit and the runtime directory it owns.
type K8netd struct {
	// Unit is the systemd user unit name.
	Unit string
	// RuntimeDir is the base runtime directory, normally XDG_RUNTIME_DIR.
	RuntimeDir string
}

// NewK8netd returns the default unit rooted at runtimeDir.
func NewK8netd(runtimeDir string) K8netd {
	return K8netd{Unit: DefaultK8netdUnit, RuntimeDir: runtimeDir}
}

// K8netdFromEnvironment resolves the unit and runtime directory from the
// environment, honoring XDG_RUNTIME_DIR and a unit override.
func K8netdFromEnvironment(unit string) K8netd {
	if unit == "" {
		unit = DefaultK8netdUnit
	}

	runtimeDir := os.Getenv("XDG_RUNTIME_DIR")
	if runtimeDir == "" {
		runtimeDir = defaultRuntimeDir()
	}

	return K8netd{Unit: unit, RuntimeDir: runtimeDir}
}

func defaultRuntimeDir() string {
	if uid, ok := canonicalUID(os.Getenv("UID")); ok {
		return "/run/user/" + uid
	}

	if runtimeDir := os.Getenv("XDG_RUNTIME_DIR"); runtimeDir != "" {
		if uid, ok := canonicalUID(lastPathSegment(runtimeDir)); ok {
			return "/run/user/" + uid
		}
	}

	return "/run/user/1000"
}

func canonicalUID(raw string) (string, bool) {
	if raw == "" {
		return "", false
	}

	parsed, err := strconv.ParseUint(raw, 10, 32)
	if err != nil {
		return "", false
	}

	return strconv.FormatUint(parsed, 10), true
}

func lastPathSegment(value string) string {
	if index := strings.LastIndexByte(value, '/'); index >= 0 {
		return value[index+1:]
	}

	return value
}

func (k K8netd) unitName() string {
	if k.Unit == "" {
		return DefaultK8netdUnit
	}

	return k.Unit
}

// Directory returns the k8netd runtime directory.
func (k K8netd) Directory() string {
	return filepath.Join(k.RuntimeDir, RuntimeDirectory)
}

// Socket returns the k8netd control socket path.
func (k K8netd) Socket() string {
	return filepath.Join(k.Directory(), ControlSocket)
}

// StartArgs renders the systemctl user start argv.
func (k K8netd) StartArgs() []string {
	return []string{tokenUser, tokenStart, k.unitName()}
}

// StopArgs renders the systemctl user stop argv.
func (k K8netd) StopArgs() []string {
	return []string{tokenUser, tokenStop, k.unitName()}
}

// IsActiveArgs renders the systemctl user is-active argv.
func (k K8netd) IsActiveArgs() []string {
	return []string{tokenUser, tokenIsActive, tokenQuiet, k.unitName()}
}

// Start starts the k8netd user unit.
func (k K8netd) Start(ctx context.Context, runner Runner) error {
	if err := runProgram(ctx, runner, SystemctlProgram, k.StartArgs()); err != nil {
		return fmt.Errorf(
			"failed to start %s: %w; is k8netd installed as a user unit?",
			k.unitName(),
			err,
		)
	}

	return nil
}

// Stop stops the k8netd user unit, treating a unit that is not loaded as
// already stopped.
func (k K8netd) Stop(ctx context.Context, runner Runner) error {
	err := runProgram(ctx, runner, SystemctlProgram, k.StopArgs())
	if err == nil || strings.Contains(err.Error(), "not loaded") {
		return nil
	}

	return fmt.Errorf("failed to stop %s: %w", k.unitName(), err)
}

// IsActive reports whether systemctl reports the unit active.
func (k K8netd) IsActive(ctx context.Context, runner Runner) bool {
	return runProgram(ctx, runner, SystemctlProgram, k.IsActiveArgs()) == nil
}

// SocketPresent reports whether a control socket path exists.
func (k K8netd) SocketPresent() bool {
	_, err := os.Stat(k.Socket())

	return err == nil
}

// Status inspects the k8netd unit and control socket.
func (k K8netd) Status(ctx context.Context, runner Runner) K8netdStatus {
	return K8netdStatus{
		Unit:          k.unitName(),
		Active:        k.IsActive(ctx, runner),
		Socket:        k.Socket(),
		SocketPresent: k.SocketPresent(),
	}
}

// K8netdStatus is the observed k8netd state.
type K8netdStatus struct {
	// Unit is the systemd user unit name.
	Unit string
	// Active reports whether the unit is active.
	Active bool
	// Socket is the control socket path.
	Socket string
	// SocketPresent reports whether the socket path exists.
	SocketPresent bool
}

// Healthy reports whether the unit is active and its socket exists.
func (s K8netdStatus) Healthy() bool {
	return s.Active && s.SocketPresent
}

// Directory returns the parent directory of the control socket.
func (s K8netdStatus) Directory() string {
	return filepath.Dir(s.Socket)
}
