//go:build linux

package hostcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/host"
)

type systemProbes struct {
	Run         func(context.Context, string, ...string) (execx.Result, error)
	LookPath    func(string) (string, error)
	SysClassNet string
	RuntimeRoot string
}

func load(o Options) (config.Config, string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return config.Config{}, "", err
	}

	c, _, err := config.Discover(o.ConfigPath, cwd)
	if err != nil {
		return c, cwd, err
	}

	name := o.Cluster
	if name == "" && o.ClusterExplicit {
		return c, cwd, errors.New("validation error: explicit cluster is empty")
	}

	if name == "" {
		name = c.DefaultCluster
	}

	if _, ok := c.Clusters[name]; !ok {
		names := make([]string, 0, len(c.Clusters))
		for n := range c.Clusters {
			names = append(names, n)
		}

		sort.Strings(names)

		return c, cwd, fmt.Errorf(
			"validation error: unknown cluster %q; defined clusters: %s",
			name,
			strings.Join(names, ", "),
		)
	}

	return c, cwd, nil
}

func (s systemProbes) executable(name string) (string, error) {
	if s.LookPath != nil {
		return s.LookPath(name)
	}

	path, err := exec.LookPath(name)
	if err != nil {
		return "", err
	}

	return filepath.Abs(path)
}

func (s systemProbes) run(ctx context.Context, path string, args ...string) (execx.Result, error) {
	if s.Run != nil {
		return s.Run(ctx, path, args...)
	}

	bounded, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	return execx.Run(bounded, execx.Request{Path: path, Args: args, Env: os.Environ(), OutputLimit: 1 << 20})
}

func regular(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

type settings struct {
	Address    string `json:"agent_address"`
	ServerName string `json:"server_name"`
	Manager    string `json:"manager_identity"`
	Unit       string `json:"unit"`
	TLSDir     string `json:"tls_dir"`
	SSHKey     string `json:"ssh_public_key"`
	SocketRoot string `json:"socket_root"`
}

func (s systemProbes) Agent(ctx context.Context, o Options) (AgentReport, error) {
	var r AgentReport

	c, cwd, err := load(o)
	if err != nil {
		return r, err
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return r, err
	}

	root := config.ExpandPath(c.Global.AgentConfigDir, cwd, home)
	if root == "/" || !filepath.IsAbs(root) {
		return r, errors.New("invalid HostAgent root")
	}

	f, err := os.Open(filepath.Join(root, "settings.json"))
	if err != nil {
		return r, fmt.Errorf(
			"agent error: HostAgent settings are missing: %s; run `k8labs agent install` first",
			filepath.Join(root, "settings.json"),
		)
	}

	data, err := io.ReadAll(io.LimitReader(f, 1<<20+1))
	_ = f.Close()

	if err != nil {
		return r, err
	}

	return inspectAgentSettings(&s, ctx, r, &c, root, data)
}

func inspectAgentSettings(
	s *systemProbes,
	ctx context.Context,
	r AgentReport,
	c *config.Config,
	root string,
	data []byte,
) (AgentReport, error) {
	if len(data) > 1<<20 {
		return r, errors.New("HostAgent settings too large")
	}

	var cfgSettings settings
	if err := parseAgentSettings(data, &cfgSettings); err != nil {
		return r, err
	}

	r.Address = cfgSettings.Address
	r.Unit = &cfgSettings.Unit
	r.Problems = []string{}
	r.Certificate = true

	for _, name := range []string{"ca.crt", "server.crt", "server.key"} {
		path := filepath.Join(root, "tls", name)
		if !regular(path) {
			r.Certificate = false
			r.Problems = append(r.Problems, "missing HostAgent input: "+path)
		}
	}

	if st, e := os.Stat(cfgSettings.SocketRoot); e != nil || !st.IsDir() {
		r.Problems = append(
			r.Problems,
			fmt.Sprintf(
				"the HostAgent API socket root %s is missing; `k8labs agent start` recreates it",
				cfgSettings.SocketRoot,
			),
		)
	}

	manifest := filepath.Join(root, "state", "manifest.json")
	e := agent.VerifyStaged(ctx, filepath.Join(root, "state"))

	r.Manifest = e == nil
	if !r.Manifest {
		r.Problems = append(r.Problems, "missing HostAgent input: "+manifest)
	}

	tool, e := s.executable(c.Global.Tools.Systemctl)
	if e == nil {
		state, probeErr := host.InspectAgent(
			ctx,
			func(ctx context.Context, q execx.Request) (execx.Result, error) { return s.run(ctx, q.Path, q.Args...) },
			tool,
			os.Environ(),
		)
		if probeErr == nil {
			r.Active = state.ActiveState == "active"
		} else {
			e = probeErr
		}
	}

	return finalizeAgentHealth(ctx, r, e)
}

func parseAgentSettings(data []byte, cfgSettings *settings) error {
	if err := json.Unmarshal(data, cfgSettings); err != nil {
		return err
	}

	if cfgSettings.Address == "" || cfgSettings.ServerName == "" || cfgSettings.Manager == "" || cfgSettings.Unit == "" ||
		cfgSettings.TLSDir == "" ||
		cfgSettings.SSHKey == "" {
		return errors.New("agent error: invalid HostAgent settings")
	}

	if cfgSettings.SocketRoot == "" {
		cfgSettings.SocketRoot = "/tmp/ch-capi"
	}

	return nil
}

func finalizeAgentHealth(ctx context.Context, r AgentReport, e error) (AgentReport, error) {
	if err := ctx.Err(); err != nil {
		return r, err
	}

	if !r.Active {
		if e == nil {
			e = errors.New("inactive")
		}

		r.Problems = append(r.Problems, fmt.Sprintf("k8labs-hypervisor-agent is not active: %v", e))
	}

	r.Healthy = r.Active && r.Certificate && r.Manifest && len(r.Problems) == 0

	return r, nil
}

func (s systemProbes) Logs(ctx context.Context, o Options, lines int) ([]byte, error) {
	if _, _, err := load(o); err != nil {
		return nil, err
	}

	path, err := s.executable("journalctl")
	if err != nil {
		return nil, err
	}

	result, err := s.run(
		ctx,
		path,
		"--user",
		"-u",
		"k8labs-hypervisor-agent.service",
		"--lines",
		strconv.Itoa(lines),
		"--no-pager",
	)
	if err != nil {
		return nil, fmt.Errorf("failed to read k8labs-hypervisor-agent logs: %w", err)
	}

	return result.Stdout, nil
}

func (s systemProbes) Network(ctx context.Context, o Options) (NetworkReport, error) {
	var r NetworkReport

	c, _, err := load(o)
	if err != nil {
		return r, err
	}

	name := o.Cluster
	if name == "" {
		name = c.DefaultCluster
	}

	cl, ok := c.Clusters[name]
	if !ok {
		return r, fmt.Errorf("unknown cluster %q", name)
	}

	n := cl.Network

	prefix, err := netip.ParsePrefix(n.CIDR)
	if err != nil {
		return r, err
	}

	r.Bridge = n.BridgeName
	r.Gateway = fmt.Sprintf("%s/%d", n.Gateway, prefix.Bits())
	r.Attached = []string{}

	sysroot := s.SysClassNet
	if sysroot == "" {
		sysroot = "/sys/class/net"
	}

	r.Present, r.Attached, err = inspectNetworkBridge(sysroot, n.BridgeName, r.Attached)
	if err != nil {
		return r, err
	}

	if !r.Present {
		r.Attached, err = s.attachFromIP(ctx, n.BridgeName, r.Attached)
		if err != nil {
			return r, err
		}
	}

	finalizeAttachedInterfaces(&r)
	r.NAT = s.natLoaded(ctx, n.NATTable)

	return finishNetworkReport(&s, ctx, r, &c)
}

func inspectNetworkBridge(
	sysroot, bridgeName string,
	attached []string,
) (present bool, members []string, resultErr error) {
	bridgePath := filepath.Join(sysroot, bridgeName)
	if st, e := os.Stat(bridgePath); e == nil {
		present = st.IsDir()
	} else if !errors.Is(e, os.ErrNotExist) {
		return present, attached, e
	}

	entries, e := os.ReadDir(filepath.Join(bridgePath, "brif"))
	if e == nil {
		for _, entry := range entries {
			attached = append(attached, entry.Name())
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		return present, attached, e
	}

	return present, attached, nil
}

func (s systemProbes) attachFromIP(ctx context.Context, bridgeName string, attached []string) ([]string, error) {
	ip, err := s.executable("ip")
	if err != nil {
		return attached, err
	}

	result, err := s.run(ctx, ip, "link", "show", "master", bridgeName)
	if err != nil {
		msg := string(result.Stderr)
		if !strings.Contains(msg, "Device does not exist") && !strings.Contains(msg, "Cannot find device") {
			return attached, err
		}

		return attached, nil
	}

	return appendIPMembers(attached, string(result.Stdout)), nil
}

func appendIPMembers(attached []string, stdout string) []string {
	for line := range strings.SplitSeq(stdout, "\n") {
		_, rest, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok {
			continue
		}

		member, _, _ := strings.Cut(strings.SplitN(rest, "@", 2)[0], ":")
		if member != "" && !strings.HasPrefix(member, "master ") {
			attached = append(attached, strings.TrimSpace(member))
		}
	}

	return attached
}

func finalizeAttachedInterfaces(r *NetworkReport) {
	sort.Strings(r.Attached)
	r.Present = r.Present || len(r.Attached) > 0
}

func (s systemProbes) natLoaded(ctx context.Context, table string) bool {
	if table == "" {
		return false
	}

	nft, err := s.executable("nft")
	if err != nil {
		return false
	}

	_, err = s.run(ctx, nft, "list", "table", "inet", table)

	return err == nil
}

func finishNetworkReport(
	s *systemProbes,
	ctx context.Context,
	r NetworkReport,
	c *config.Config,
) (NetworkReport, error) {
	if err := ctx.Err(); err != nil {
		return r, err
	}

	return inspectNetworkServices(s, ctx, r, c)
}

func inspectNetworkServices(
	s *systemProbes,
	ctx context.Context,
	r NetworkReport,
	c *config.Config,
) (NetworkReport, error) {
	runtimeRoot := s.RuntimeRoot
	if runtimeRoot == "" {
		runtimeRoot = os.Getenv("XDG_RUNTIME_DIR")
	}

	if runtimeRoot == "" {
		runtimeRoot = fmt.Sprintf("/run/user/%d", os.Getuid())
	}

	r.K8netdUnit = host.K8netdService

	r.K8netdSocket = filepath.Join(runtimeRoot, "k8snet", "control.sock")
	if info, e := os.Stat(r.K8netdSocket); e == nil { // #nosec G703 -- runtime root is explicitly selected by the caller or environment.
		r.K8netdSocketPresent = info.Mode()&os.ModeSocket != 0
	}

	if tool, e := s.executable(c.Global.Tools.Systemctl); e == nil {
		state, e := host.InspectK8netd(
			ctx,
			func(ctx context.Context, q execx.Request) (execx.Result, error) { return s.run(ctx, q.Path, q.Args...) },
			tool,
			os.Environ(),
			runtimeRoot,
		)
		if e == nil {
			r.K8netdActive = state.Service.ActiveState == "active"
		}
	}

	if err := ctx.Err(); err != nil {
		return r, err
	}

	r.Healthy = r.Present && r.NAT && r.K8netdActive && r.K8netdSocketPresent

	return r, nil
}
