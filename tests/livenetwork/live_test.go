//go:build linux

package livenetwork

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/config"
	"github.com/moeryomenko/k8labs/internal/execx"
	"github.com/moeryomenko/k8labs/internal/network"
)

const (
	liveIPProgram      = "ip"
	liveNFTProgram     = "nft"
	liveBridgeName     = "k8sbr0"
	liveCIDR           = "192.168.124.0/24"
	liveGateway        = "192.168.124.1"
	liveGatewayCIDR    = "192.168.124.1/24"
	liveNATTable       = "k8slab"
	liveUplink         = "uplink0"
	liveWANInterface   = "uplink0"
	liveWANCIDR        = "198.51.100.1/24"
	liveWANPeer        = "198.51.100.2"
	liveMemberName     = "dummy0"
	liveIPLink         = "link"
	liveIPAdd          = "add"
	liveIPSet          = "set"
	liveIPDev          = "dev"
	liveCommandTimeout = 20 * time.Second
	liveCleanupTimeout = 10 * time.Second
)

type liveRunner struct {
	ip       string
	nft      string
	socket   string
	active   bool
	listener net.Listener
}

func (r *liveRunner) Run(ctx context.Context, command network.Command) (string, error) {
	if command.Program == network.SystemctlProgram {
		return r.systemctl(command.Args)
	}

	path := ""

	switch command.Program {
	case network.IPProgram:
		path = r.ip
	case network.NFTProgram:
		path = r.nft
	default:
		return "", fmt.Errorf("unexpected live command %s", command)
	}

	result, err := execx.Run(ctx, execx.Request{
		Path:        path,
		Args:        command.Args,
		Env:         []string{"PATH=/usr/bin:/bin"},
		OutputLimit: 1 << 20,
	})
	if err != nil {
		return string(result.Stdout), fmt.Errorf("%s: %w: %s", command, err, strings.TrimSpace(string(result.Stderr)))
	}

	return string(result.Stdout), nil
}

func (r *liveRunner) systemctl(args []string) (string, error) {
	if len(args) < 3 || args[0] != "--user" {
		return "", fmt.Errorf("unexpected live systemctl args: %v", args)
	}

	switch args[1] {
	case "start":
		if r.active {
			return "", nil
		}

		listener, err := net.Listen("unix", r.socket)
		if err != nil {
			return "", err
		}

		r.listener = listener
		r.active = true

		return "", nil
	case "stop":
		r.closeListener()

		if err := os.Remove(r.socket); err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", err
		}

		r.active = false

		return "", nil
	case "is-active":
		if r.active {
			return "", nil
		}

		return "", errors.New("inactive")
	default:
		return "", fmt.Errorf("unexpected live systemctl verb: %v", args)
	}
}

func (r *liveRunner) closeListener() {
	if r.listener != nil {
		_ = r.listener.Close()
		r.listener = nil
	}
}

func liveProgram(t *testing.T, name string) string {
	t.Helper()

	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}

	absolute, err := filepath.Abs(path)
	if err != nil {
		t.Fatal(err)
	}

	return absolute
}

func requireIsolatedNetNS(t *testing.T) {
	t.Helper()

	parent := os.Getenv("K8LABS_NETWORK_PARENT_NETNS")
	if parent == "" {
		t.Fatal("K8LABS_NETWORK_PARENT_NETNS is required; run tests/livenetwork/run.sh")
	}

	current, err := os.Readlink("/proc/self/ns/net")
	if err != nil {
		t.Fatal(err)
	}

	if current == parent {
		t.Fatal("live network test must run inside an isolated network namespace")
	}
}

func TestLiveNetworkManager(t *testing.T) {
	if os.Getenv("K8LABS_NETWORK_LIVE") != "1" {
		t.Skip("set K8LABS_NETWORK_LIVE=1 through tests/livenetwork/run.sh")
	}

	requireIsolatedNetNS(t)

	ctx, cancel := context.WithTimeout(context.Background(), liveCommandTimeout)
	defer cancel()

	runtimeDir := t.TempDir()

	socketDir := filepath.Join(runtimeDir, network.RuntimeDirectory)
	if err := os.MkdirAll(socketDir, 0o700); err != nil {
		t.Fatal(err)
	}

	runner := &liveRunner{
		ip:     liveProgram(t, liveIPProgram),
		nft:    liveProgram(t, liveNFTProgram),
		socket: filepath.Join(socketDir, network.ControlSocket),
	}
	t.Cleanup(runner.closeListener)

	for _, args := range [][]string{
		{liveIPLink, liveIPAdd, liveUplink, "type", "dummy"},
		{liveIPLink, liveIPSet, liveUplink, "up"},
		{"addr", liveIPAdd, liveWANCIDR, liveIPDev, liveUplink},
		{"route", liveIPAdd, "default", "via", liveWANPeer, liveIPDev, liveUplink},
	} {
		if _, err := runner.Run(ctx, network.Command{Program: network.IPProgram, Args: args}); err != nil {
			t.Fatal(err)
		}
	}

	manager, err := network.NewNetworkManager(
		config.Network{
			BridgeName: liveBridgeName,
			CIDR:       liveCIDR,
			Gateway:    liveGateway,
			NATTable:   liveNATTable,
		},
		network.NewK8netd(runtimeDir),
	)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), liveCleanupTimeout)
		defer cleanupCancel()

		_, _ = manager.Teardown(cleanupCtx, runner, true)
		_, _ = runner.Run(
			cleanupCtx,
			network.Command{Program: network.IPProgram, Args: []string{liveIPLink, "delete", liveMemberName}},
		)
		_, _ = runner.Run(
			cleanupCtx,
			network.Command{Program: network.IPProgram, Args: []string{liveIPLink, "delete", liveUplink}},
		)
		runner.closeListener()
	})

	initial, err := manager.Status(ctx, runner)
	if err != nil {
		t.Fatal(err)
	}

	if initial.Bridge.Present || initial.Bridge.NAT || initial.Healthy() || len(initial.Bridge.Members) != 0 {
		t.Fatalf("unexpected initial network status: %+v", initial)
	}

	report, err := manager.Setup(ctx, runner, false)
	if err != nil {
		t.Fatal(err)
	}

	if report.State != network.BridgeStateCreated || !report.Status.Healthy() ||
		report.Status.Bridge.Bridge != liveBridgeName ||
		report.Status.Bridge.Gateway != liveGatewayCIDR ||
		!report.Status.Bridge.Present || !report.Status.Bridge.NAT ||
		len(report.Status.Bridge.Members) != 0 ||
		report.Status.K8netd.Unit != network.DefaultK8netdUnit ||
		!report.Status.K8netd.Active || !report.Status.K8netd.SocketPresent {
		t.Fatalf("unexpected setup report: %+v", report)
	}

	addr, err := runner.Run(
		ctx,
		network.Command{Program: network.IPProgram, Args: []string{"-4", "addr", "show", "dev", liveBridgeName}},
	)
	if err != nil || !strings.Contains(addr, liveGatewayCIDR) {
		t.Fatalf("bridge address missing: %q err=%v", addr, err)
	}

	table, err := runner.Run(
		ctx,
		network.Command{Program: network.NFTProgram, Args: []string{"list", "table", "inet", liveNATTable}},
	)
	if err != nil || !strings.Contains(table, liveCIDR) || !strings.Contains(table, liveWANInterface) ||
		!strings.Contains(table, "masquerade") {
		t.Fatalf("NAT table missing: %q err=%v", table, err)
	}

	verifyRepeatedSetup(t, ctx, manager, runner)

	for _, args := range [][]string{
		{liveIPLink, liveIPAdd, liveMemberName, "type", "dummy"},
		{liveIPLink, liveIPSet, liveMemberName, "up"},
		{liveIPLink, liveIPSet, liveMemberName, "master", liveBridgeName},
	} {
		if _, err := runner.Run(ctx, network.Command{Program: network.IPProgram, Args: args}); err != nil {
			t.Fatal(err)
		}
	}

	attachments, err := manager.Bridge().Attachments(ctx, runner)
	if err != nil || len(attachments.Members) != 1 || attachments.Members[0] != liveMemberName ||
		!attachments.DirectoryExists {
		t.Fatalf("attachments=%+v err=%v", attachments, err)
	}

	if err := network.RequireDetachable(attachments); err == nil || !strings.Contains(err.Error(), liveMemberName) {
		t.Fatalf("attached bridge accepted teardown: %v", err)
	}

	if _, err := manager.Teardown(ctx, runner, false); err == nil || !strings.Contains(err.Error(), liveMemberName) {
		t.Fatalf("teardown with attachment returned %v", err)
	}

	if status, err := manager.Status(ctx, runner); err != nil || !status.Healthy() || len(status.Bridge.Members) != 1 {
		t.Fatalf("status after refused teardown=%+v err=%v", status, err)
	}

	if _, err := runner.Run(ctx, network.Command{Program: network.IPProgram, Args: []string{liveIPLink, liveIPSet, liveMemberName, "nomaster"}}); err != nil {
		t.Fatal(err)
	}

	teardown, err := manager.Teardown(ctx, runner, false)
	if err != nil {
		t.Fatal(err)
	}

	if teardown.Bridge != liveBridgeName || teardown.K8netd != network.DefaultK8netdUnit || len(teardown.Detached) != 0 {
		t.Fatalf("unexpected teardown report: %+v", teardown)
	}

	final, err := manager.Status(ctx, runner)
	if err != nil {
		t.Fatal(err)
	}

	if final.Bridge.Present || final.Bridge.NAT || final.K8netd.Active || final.K8netd.SocketPresent || final.Healthy() {
		t.Fatalf("network still present after teardown: %+v", final)
	}
}

func verifyRepeatedSetup(t *testing.T, ctx context.Context, manager *network.NetworkManager, runner *liveRunner) {
	t.Helper()

	if _, err := manager.Setup(ctx, runner, false); err != nil {
		t.Fatal(err)
	}

	table, err := runner.Run(ctx, network.Command{
		Program: network.NFTProgram,
		Args:    []string{"list", "table", "inet", liveNATTable},
	})
	if err != nil || strings.Count(table, "masquerade") != 1 {
		t.Fatalf("expected one masquerade rule after repeated setup: %q err=%v", table, err)
	}
}
