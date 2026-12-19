package network

import (
	"context"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/moeryomenko/k8labs/internal/config"
)

const (
	testBridgeName       = "k8sbr0"
	testCIDR             = "192.168.124.0/24"
	testGateway          = "192.168.124.1"
	testGatewayCIDR      = "192.168.124.1/24"
	testNATTable         = "k8slab"
	testWAN              = "enp8s0"
	testDNS              = "192.168.124.1"
	testUnit             = "k8netd.service"
	testCustomUnit       = "k8netd-lab.service"
	testMember0          = "vnet0"
	testMember1          = "vnet1"
	testWG               = "wg1"
	testRuntimeBase      = "runtime"
	testInvalidCIDR      = "not-a-cidr"
	testIPv6CIDR         = "fd00::/64"
	testBadPrefixCIDR    = "192.168.124.0/33"
	testInvalidGateway   = "not-an-address"
	testIPv6Gateway      = "fd00::1"
	testOutsideGateway   = "10.0.0.1"
	testReasonFileExists = "RTNETLINK answers: File exists"
	testReasonDenied     = "RTNETLINK answers: Operation not permitted"
	testDeviceMissing    = "Error: argument \"k8sbr0\" is wrong: Device does not exist"
	testCannotFind       = "Cannot find device \"k8sbr0\""
	testNoSuchTable      = "No such file or directory"
	testNftDenied        = "netlink: Error: cache initialization failed: Operation not permitted"
	testSystemctlExit3   = "exit code 3"
	testNotLoaded        = "Unit k8netd.service is not loaded"
	testRuntime1000      = "/run/user/1000"
	testCustomRuntimeDir = "/tmp/k8labs-runtime"
	wantInvalidCIDR      = "is not an IPv4 CIDR"
	testPlainNotLoaded   = "not loaded"
	testDefaultRoute     = "default via 192.0.2.1 dev enp8s0 proto dhcp metric 100\n"
	testNoRouteError     = "no default route"
)

const (
	wantLink        = "link"
	wantAdd         = "add"
	wantAddr        = "addr"
	wantDev         = "dev"
	wantType        = "type"
	wantBridge      = "bridge"
	wantSet         = "set"
	wantUp          = "up"
	wantDelete      = "delete"
	wantShow        = "show"
	wantMaster      = "master"
	wantTable       = "table"
	wantInet        = "inet"
	wantList        = "list"
	wantRule        = "rule"
	wantChain       = "chain"
	wantPostrouting = "postrouting"
	wantPriority    = "priority"
	wantNat         = "nat"
	wantHook        = "hook"
	wantSaddr       = "saddr"
	wantOifname     = "oifname"
	wantMasquerade  = "masquerade"
	wantIP          = "ip"
	wantNft         = "nft"
	wantSystemctl   = "systemctl"
	wantUser        = "--user"
	wantStart       = "start"
	wantStop        = "stop"
	wantIsActive    = "is-active"
	wantQuiet       = "--quiet"
	wantRoute       = "route"
	wantDefault     = "default"
	wantSemicolon   = ";"
	wantOpenBrace   = "{"
	wantCloseBrace  = "}"
)

type fakeRunner struct {
	calls        []Command
	stdout       map[string]string
	failures     map[string]string
	failuresOnce map[string]string
	verbFailures map[string]string
	onCall       func(Command)
}

func newFakeRunner() *fakeRunner {
	return &fakeRunner{
		stdout:       make(map[string]string),
		failures:     make(map[string]string),
		failuresOnce: make(map[string]string),
		verbFailures: make(map[string]string),
	}
}

func (r *fakeRunner) withStdout(program, stdout string) *fakeRunner {
	r.stdout[program] = stdout

	return r
}

func (r *fakeRunner) failing(program, reason string) *fakeRunner {
	r.failures[program] = reason

	return r
}

func (r *fakeRunner) failingOnce(program, reason string) *fakeRunner {
	r.failuresOnce[program] = reason

	return r
}

func (r *fakeRunner) failingVerb(program, verb, reason string) *fakeRunner {
	r.verbFailures[program+" "+verb] = reason

	return r
}

func (r *fakeRunner) Run(ctx context.Context, command Command) (string, error) {
	recorded := Command{Program: command.Program, Args: slices.Clone(command.Args)}
	r.calls = append(r.calls, recorded)

	if err := ctx.Err(); err != nil {
		return "", err
	}

	if reason, ok := r.failures[command.Program]; ok {
		return "", fmt.Errorf("%s: %s", command, reason)
	}

	verb := ""
	if len(command.Args) > 0 {
		verb = command.Args[0]
	}

	if reason, ok := r.verbFailures[command.Program+" "+verb]; ok {
		return "", fmt.Errorf("%s: %s", command, reason)
	}

	if reason, ok := r.failuresOnce[command.Program]; ok {
		delete(r.failuresOnce, command.Program)

		return "", fmt.Errorf("%s: %s", command, reason)
	}

	if r.onCall != nil {
		r.onCall(recorded)
	}

	return r.stdout[command.Program], nil
}

func (r *fakeRunner) argvOf(program string) [][]string {
	result := make([][]string, 0)

	for _, call := range r.calls {
		if call.Program == program {
			result = append(result, slices.Clone(call.Args))
		}
	}

	return result
}

func callIndex(calls []Command, program string, args []string) int {
	for index, call := range calls {
		if call.Program == program && slices.Equal(call.Args, args) {
			return index
		}
	}

	return -1
}

func testNetworkConfig() config.Network {
	return config.Network{
		BridgeName:   testBridgeName,
		CIDR:         testCIDR,
		Gateway:      testGateway,
		DNS:          testDNS,
		NATTable:     testNATTable,
		WANInterface: testWAN,
	}
}

func testSpec() BridgeSpec {
	return BridgeSpec{
		Name:         testBridgeName,
		CIDR:         testCIDR,
		Gateway:      netip.MustParseAddr(testGateway),
		NATTable:     testNATTable,
		WANInterface: testWAN,
	}
}

func writeSysfs(t *testing.T, root, bridge string, members ...string) {
	t.Helper()

	brif := filepath.Join(root, bridge, "brif")
	if err := os.MkdirAll(brif, 0o700); err != nil {
		t.Fatal(err)
	}

	for _, member := range members {
		if err := os.WriteFile(filepath.Join(brif, member), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func newTestManager(t *testing.T, root string) *NetworkManager {
	t.Helper()

	runtimeRoot := filepath.Join(root, testRuntimeBase)
	runtimeDir := filepath.Join(runtimeRoot, RuntimeDirectory)

	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(runtimeDir, ControlSocket), nil, 0o600); err != nil {
		t.Fatal(err)
	}

	manager, err := NewNetworkManager(testNetworkConfig(), NewK8netd(runtimeRoot))
	if err != nil {
		t.Fatal(err)
	}

	return manager.WithSysClassNet(root)
}

func assertArgs(t *testing.T, got, want []string) {
	t.Helper()

	if !slices.Equal(got, want) {
		t.Fatalf("args = %q, want %q", got, want)
	}
}

func assertCalls(t *testing.T, runner *fakeRunner, program string, want [][]string) {
	t.Helper()

	got := runner.argvOf(program)
	if len(got) != len(want) {
		t.Fatalf("%s calls = %q, want %q", program, got, want)
	}

	for index := range want {
		if !slices.Equal(got[index], want[index]) {
			t.Fatalf("%s call %d = %q, want %q", program, index, got[index], want[index])
		}
	}
}

func requireErrorContains(t *testing.T, err error, parts ...string) {
	t.Helper()

	if err == nil {
		t.Fatal("expected error, got nil")
	}

	for _, part := range parts {
		if !strings.Contains(err.Error(), part) {
			t.Fatalf("error = %q, want substring %q", err, part)
		}
	}
}
