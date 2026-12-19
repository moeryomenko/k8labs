//go:build linux

package hostcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/config"
)

// openHealthDir rejects links in every component and keeps the selected
// directory pinned while its inputs are opened.
func openHealthDir(path string) (*os.File, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, errors.New("invalid HostAgent root")
	}

	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		next, e := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
		_ = unix.Close(fd)

		if e != nil {
			return nil, e
		}

		fd = next
	}

	return os.NewFile(uintptr(fd), path), nil
}

func readHealthFile(dir *os.File, name string, private bool) ([]byte, error) {
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}

	f := os.NewFile(uintptr(fd), name)
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	if !info.Mode().IsRegular() {
		return nil, errors.New("health input is not a regular file")
	}

	if private && info.Mode().Perm()&0o077 != 0 {
		return nil, errors.New("manager key must not permit group or world access")
	}

	data, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil {
		return nil, err
	}

	if len(data) > 65536 {
		return nil, errors.New("health input too large")
	}

	return data, nil
}

// AgentRPC performs only the explicit typed, authenticated Health request.
func (s systemProbes) AgentRPC(ctx context.Context, o Options) (string, error) {
	c, cwd, err := load(o)
	if err != nil {
		return "", err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}

	root := config.ExpandPath(c.Global.AgentConfigDir, cwd, home)
	if root == "/" || !filepath.IsAbs(root) {
		return "", errors.New("invalid HostAgent root")
	}

	return queryHostAgent(ctx, root)
}

func queryHostAgent(ctx context.Context, root string) (string, error) {
	rootDir, err := openHealthDir(root)
	if err != nil {
		return "", err
	}
	defer func() { _ = rootDir.Close() }()

	raw, err := readHealthFile(rootDir, "settings.json", false)
	if err != nil {
		return "", err
	}

	var settings settings
	if err := json.Unmarshal(raw, &settings); err != nil {
		return "", err
	}

	if settings.ServerName != agent.HostAgentServerName || settings.Manager != agent.ManagerIdentity {
		return "", errors.New("unexpected HostAgent identity settings")
	}

	ip, err := netip.ParseAddr(settings.Address)
	if err != nil || !ip.Is4() || ip.IsUnspecified() {
		return "", errors.New("HostAgent address must be numeric IPv4")
	}

	return queryAgentAddress(ctx, rootDir, ip)
}

func queryAgentAddress(ctx context.Context, rootDir *os.File, ip netip.Addr) (string, error) {
	tlsFD, err := unix.Openat(int(rootDir.Fd()), "tls", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return "", err
	}

	tlsDir := os.NewFile(uintptr(tlsFD), "tls")
	defer func() { _ = tlsDir.Close() }()

	data := make([][]byte, 3)
	for i, name := range []string{"ca.crt", "manager.crt", "manager.key"} {
		data[i], err = readHealthFile(tlsDir, name, name == "manager.key")
		if err != nil {
			return "", err
		}
	}

	cfg, err := agent.ClientTLS(data[0], data[1], data[2], agent.HostAgentServerName)
	if err != nil {
		return "", err
	}

	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	response, err := agent.Health(bounded, net.JoinHostPort(ip.String(), "9444"), cfg)
	if err != nil {
		return "", fmt.Errorf("agent error: %w", err)
	}

	return fmt.Sprintf(
		"HostAgent RPC: healthy (%s, Cloud Hypervisor path %s)\n",
		response.GetNodeId(),
		response.GetCloudHypervisor(),
	), nil
}
