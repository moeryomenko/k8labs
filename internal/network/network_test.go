package network

import (
	"context"
	"errors"
	"net/netip"
	"path/filepath"
	"slices"
	"testing"
)

func TestSetupCreatesBridgeStartsK8netdAndReportsStatus(t *testing.T) {
	root := t.TempDir()
	manager := newTestManager(t, root)
	runner := newFakeRunner().failingOnce(wantNft, testNoSuchTable)

	report, err := manager.Setup(context.Background(), runner, false)
	if err != nil {
		t.Fatal(err)
	}

	if report.State != BridgeStateCreated {
		t.Fatalf("state = %q, want created", report.State)
	}

	if report.Status.Bridge.Present {
		t.Fatal("sysfs bridge should remain absent with a recording runner")
	}

	if !report.Status.Bridge.NAT {
		t.Fatal("NAT table should be reported loaded after creation")
	}

	if !report.Status.K8netd.Active || !report.Status.K8netd.SocketPresent {
		t.Fatalf("k8netd status = %+v", report.Status.K8netd)
	}

	if report.Status.Healthy() {
		t.Fatal("status cannot be healthy without a visible bridge")
	}

	spec := testSpec()
	assertCalls(t, runner, wantIP, [][]string{
		spec.LinkMasterArgs(),
		spec.LinkAddArgs(),
		spec.LinkUpArgs(),
		spec.AddrAddArgs(),
		spec.LinkMasterArgs(),
	})
	assertCalls(t, runner, wantNft, [][]string{
		spec.NATListArgs(),
		spec.NATTableArgs(),
		spec.NATRuleArgs(testWAN),
		spec.NATListArgs(),
	})
	assertCalls(t, runner, wantSystemctl, [][]string{
		{wantUser, wantStart, testUnit},
		{wantUser, wantIsActive, wantQuiet, testUnit},
	})

	ruleIndex := callIndex(runner.calls, wantNft, spec.NATRuleArgs(testWAN))
	startIndex := callIndex(runner.calls, wantSystemctl, []string{wantUser, wantStart, testUnit})
	activeIndex := callIndex(
		runner.calls,
		wantSystemctl,
		[]string{wantUser, wantIsActive, wantQuiet, testUnit},
	)

	if ruleIndex < 0 || startIndex < 0 || activeIndex < 0 {
		t.Fatalf("setup order = rule %d, start %d, active %d", ruleIndex, startIndex, activeIndex)
	}

	if ruleIndex >= startIndex || startIndex >= activeIndex {
		t.Fatalf("setup order = rule %d, start %d, active %d", ruleIndex, startIndex, activeIndex)
	}
}

func TestSetupReportsFailingBridgeStep(t *testing.T) {
	manager := newTestManager(t, t.TempDir())
	runner := newFakeRunner().failing(wantIP, testReasonDenied)

	_, err := manager.Setup(context.Background(), runner, false)
	requireErrorContains(t, err, testReasonDenied)

	if calls := runner.argvOf(wantSystemctl); len(calls) != 0 {
		t.Fatalf("k8netd started after bridge failure: %q", calls)
	}
}

func TestSetupWithForceRecreatesBridge(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName)

	manager := newTestManager(t, root)
	runner := newFakeRunner()

	report, err := manager.Setup(context.Background(), runner, true)
	if err != nil {
		t.Fatal(err)
	}

	if report.State != BridgeStateReconciled {
		t.Fatalf("state = %q, want reconciled", report.State)
	}

	if !report.Status.Healthy() {
		t.Fatalf("status = %+v, want healthy", report.Status)
	}

	spec := testSpec()
	assertCalls(t, runner, wantIP, [][]string{
		spec.LinkDeleteArgs(),
		spec.LinkAddArgs(),
		spec.LinkUpArgs(),
		spec.AddrAddArgs(),
	})
}

func TestTeardownRefusesWhileAttached(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName, testMember0, testMember1)

	manager := newTestManager(t, root)
	runner := newFakeRunner()

	_, err := manager.Teardown(context.Background(), runner, false)
	requireErrorContains(t, err, "still has 2 attached interface(s)", "vnet0, vnet1", "--force")

	if len(runner.calls) != 0 {
		t.Fatalf("refused teardown invoked runner: %v", runner.calls)
	}
}

func TestTeardownWithForceStopsK8netdThenRemovesBridge(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName, testMember0)

	manager := newTestManager(t, root)
	runner := newFakeRunner()

	report, err := manager.Teardown(context.Background(), runner, true)
	if err != nil {
		t.Fatal(err)
	}

	if report.Bridge != testBridgeName || report.K8netd != testUnit {
		t.Fatalf("report = %+v", report)
	}

	assertArgs(t, report.Detached, []string{testMember0})

	spec := testSpec()
	stopIndex := callIndex(runner.calls, wantSystemctl, []string{wantUser, wantStop, testUnit})
	nftDeleteIndex := callIndex(runner.calls, wantNft, spec.NATDeleteArgs())
	linkDeleteIndex := callIndex(runner.calls, wantIP, spec.LinkDeleteArgs())

	if stopIndex < 0 || nftDeleteIndex < 0 || linkDeleteIndex < 0 {
		t.Fatalf("teardown order = stop %d, nft %d, link %d", stopIndex, nftDeleteIndex, linkDeleteIndex)
	}

	if stopIndex >= nftDeleteIndex || nftDeleteIndex >= linkDeleteIndex {
		t.Fatalf("teardown order = stop %d, nft %d, link %d", stopIndex, nftDeleteIndex, linkDeleteIndex)
	}
}

func TestTeardownDetachedBridgeRemovesEverything(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName)

	manager := newTestManager(t, root)
	runner := newFakeRunner()

	report, err := manager.Teardown(context.Background(), runner, false)
	if err != nil {
		t.Fatal(err)
	}

	if report.Detached == nil || len(report.Detached) != 0 {
		t.Fatalf("detached = %#v", report.Detached)
	}

	spec := testSpec()

	assertCalls(t, runner, wantSystemctl, [][]string{
		{wantUser, wantStop, testUnit},
	})
	assertCalls(t, runner, wantNft, [][]string{spec.NATDeleteArgs()})
	assertCalls(t, runner, wantIP, [][]string{spec.LinkDeleteArgs()})
}

func TestStatusAndHealthSummarizeNetwork(t *testing.T) {
	root := t.TempDir()
	manager := newTestManager(t, root)
	runner := newFakeRunner()

	status, err := manager.Status(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	spec := testSpec()
	assertCalls(t, runner, wantIP, [][]string{spec.LinkMasterArgs()})
	assertCalls(t, runner, wantNft, [][]string{spec.NATListArgs()})
	assertCalls(t, runner, wantSystemctl, [][]string{
		{wantUser, wantIsActive, wantQuiet, testUnit},
	})

	if status.Healthy() {
		t.Fatal("absent bridge reported healthy")
	}

	assertArgs(t, status.Lines(), []string{
		"bridge k8sbr0: absent",
		"NAT rules: loaded",
		"attached interfaces: none",
		"k8netd k8netd.service: active",
	})

	healthy, err := manager.Healthy(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if healthy {
		t.Fatal("absent bridge reported healthy by manager")
	}

	writeSysfs(t, root, testBridgeName, testMember0)

	runner = newFakeRunner()

	status, err = manager.Status(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if !status.Bridge.Present || !slices.Equal(status.Bridge.Members, []string{testMember0}) {
		t.Fatalf("bridge status = %+v", status.Bridge)
	}

	if !status.Healthy() {
		t.Fatalf("status = %+v, want healthy", status)
	}

	assertArgs(t, status.Lines(), []string{
		"bridge k8sbr0: present with gateway " + testGatewayCIDR,
		"NAT rules: loaded",
		"attached interfaces: vnet0",
		"k8netd k8netd.service: active",
	})

	healthy, err = manager.Healthy(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if !healthy {
		t.Fatal("healthy network reported unhealthy")
	}

	runner = newFakeRunner().failing(wantNft, testNoSuchTable)

	status, err = manager.Status(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if status.Healthy() || status.Lines()[1] != "NAT rules: missing" {
		t.Fatalf("status = %+v lines=%q", status, status.Lines())
	}

	runner = newFakeRunner().failing(wantSystemctl, testSystemctlExit3)

	status, err = manager.Status(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if status.K8netd.Active || status.Healthy() || status.Lines()[3] != "k8netd k8netd.service: inactive" {
		t.Fatalf("status = %+v lines=%q", status, status.Lines())
	}
}

func TestNetworkStatusHealthyMatrix(t *testing.T) {
	base := NetworkStatus{
		Bridge: BridgeStatus{Bridge: testBridgeName, Present: true, NAT: true},
		K8netd: K8netdStatus{Unit: testUnit, Active: true, SocketPresent: true},
	}

	tests := []struct {
		name string
		edit func(*NetworkStatus)
		want bool
	}{
		{name: "all ready", edit: func(*NetworkStatus) {}, want: true},
		{name: "bridge absent", edit: func(s *NetworkStatus) { s.Bridge.Present = false }, want: false},
		{name: "NAT missing", edit: func(s *NetworkStatus) { s.Bridge.NAT = false }, want: false},
		{name: "unit inactive", edit: func(s *NetworkStatus) { s.K8netd.Active = false }, want: false},
		{name: "socket missing", edit: func(s *NetworkStatus) { s.K8netd.SocketPresent = false }, want: false},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			status := base
			test.edit(&status)

			if got := status.Healthy(); got != test.want {
				t.Fatalf("Healthy() = %v, want %v", got, test.want)
			}
		})
	}
}

func TestNetworkStatusLinesVariants(t *testing.T) {
	status := NetworkStatus{
		Bridge: BridgeStatus{
			Bridge:  testBridgeName,
			Gateway: testGatewayCIDR,
			Members: []string{testMember0, testMember1},
		},
		K8netd: K8netdStatus{Unit: testUnit},
	}

	assertArgs(t, status.Lines(), []string{
		"bridge k8sbr0: absent",
		"NAT rules: missing",
		"attached interfaces: vnet0, vnet1",
		"k8netd k8netd.service: inactive",
	})
}

func TestManagerRejectsUnusableNetwork(t *testing.T) {
	cfg := testNetworkConfig()
	cfg.CIDR = testInvalidCIDR

	_, err := NewNetworkManager(cfg, NewK8netd(t.TempDir()))
	requireErrorContains(t, err, wantInvalidCIDR)

	cfg = testNetworkConfig()
	cfg.Gateway = testInvalidGateway

	_, err = NewNetworkManager(cfg, NewK8netd(t.TempDir()))
	requireErrorContains(t, err, "is not an IPv4 address")

	cfg = testNetworkConfig()
	cfg.Gateway = testOutsideGateway

	_, err = NewNetworkManager(cfg, NewK8netd(t.TempDir()))
	requireErrorContains(t, err, "is outside")

	spec := testSpec()
	spec.Gateway = netip.MustParseAddr(testOutsideGateway)

	_, err = NewNetworkManagerWithSpec(spec, NewK8netd(t.TempDir()))
	requireErrorContains(t, err, "is outside")

	manager, err := NewNetworkManager(testNetworkConfig(), NewK8netd(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}

	if manager.Bridge().Spec().Name != testBridgeName || manager.K8netd().Unit != testUnit {
		t.Fatalf("manager accessors = %+v", manager)
	}

	explicit, err := NewNetworkManagerWithSpec(testSpec(), NewK8netd(t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}

	if explicit.Bridge().Spec().GatewayCIDR() != testGatewayCIDR {
		t.Fatalf("explicit manager spec = %+v", explicit.Bridge().Spec())
	}
}

func TestManagerTeardownPropagatesErrors(t *testing.T) {
	t.Run("attachment discovery", func(t *testing.T) {
		manager := newTestManager(t, t.TempDir())
		runner := newFakeRunner().failing(wantIP, testReasonDenied)

		_, err := manager.Teardown(context.Background(), runner, false)
		requireErrorContains(t, err, testReasonDenied)

		if calls := runner.argvOf(wantSystemctl); len(calls) != 0 {
			t.Fatalf("k8netd stopped after discovery failure: %q", calls)
		}
	})

	t.Run("k8netd stop", func(t *testing.T) {
		root := t.TempDir()
		writeSysfs(t, root, testBridgeName)

		manager := newTestManager(t, root)
		runner := newFakeRunner().failing(wantSystemctl, testSystemctlExit3)

		_, err := manager.Teardown(context.Background(), runner, false)
		requireErrorContains(t, err, "failed to stop "+testUnit)

		if calls := runner.argvOf(wantNft); len(calls) != 0 {
			t.Fatalf("NAT removed after stop failure: %q", calls)
		}

		if calls := runner.argvOf(wantIP); len(calls) != 0 {
			t.Fatalf("bridge removed after stop failure: %q", calls)
		}
	})

	t.Run("bridge removal", func(t *testing.T) {
		root := t.TempDir()
		writeSysfs(t, root, testBridgeName)

		manager := newTestManager(t, root)
		runner := newFakeRunner().failing(wantNft, "syntax error")

		_, err := manager.Teardown(context.Background(), runner, false)
		requireErrorContains(t, err, "syntax error")

		if calls := runner.argvOf(wantSystemctl); len(calls) != 1 {
			t.Fatalf("k8netd stop calls = %q", calls)
		}

		if calls := runner.argvOf(wantIP); len(calls) != 0 {
			t.Fatalf("link removed after NAT failure: %q", calls)
		}
	})
}

func TestManagerCancellation(t *testing.T) {
	t.Run("setup before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		manager := newTestManager(t, t.TempDir())
		runner := newFakeRunner()

		_, err := manager.Setup(ctx, runner, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}

		if len(runner.calls) != 0 {
			t.Fatalf("cancelled setup invoked runner: %v", runner.calls)
		}
	})

	t.Run("setup between probe and create", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		runner := newFakeRunner()
		runner.onCall = func(Command) { cancel() }

		manager := newTestManager(t, t.TempDir())

		_, err := manager.Setup(ctx, runner, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}

		assertCalls(t, runner, wantIP, [][]string{testSpec().LinkMasterArgs()})

		if calls := runner.argvOf(wantSystemctl); len(calls) != 0 {
			t.Fatalf("cancelled setup started k8netd: %q", calls)
		}
	})

	t.Run("teardown before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		manager := newTestManager(t, t.TempDir())
		runner := newFakeRunner()

		_, err := manager.Teardown(ctx, runner, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}

		if len(runner.calls) != 0 {
			t.Fatalf("cancelled teardown invoked runner: %v", runner.calls)
		}
	})
}

func TestManagerWithSysClassNetDoesNotMutateOriginal(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName)

	manager, err := NewNetworkManager(testNetworkConfig(), NewK8netd(filepath.Join(root, "runtime")))
	if err != nil {
		t.Fatal(err)
	}

	copied := manager.WithSysClassNet(root)
	if manager.Bridge().SysClassNet() == root {
		t.Fatal("original manager sysfs root was mutated")
	}

	if copied.Bridge().SysClassNet() != root {
		t.Fatalf("copied sysfs root = %q", copied.Bridge().SysClassNet())
	}
}
