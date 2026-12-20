package network

import (
	"context"
	"errors"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBridgeArgvMatchesDocumentedCommands(t *testing.T) {
	spec := testSpec()

	assertArgs(t, spec.LinkAddArgs(), []string{wantLink, wantAdd, testBridgeName, wantType, wantBridge})
	assertArgs(t, spec.AddrAddArgs(), []string{
		wantAddr, wantAdd, testGatewayCIDR, wantDev, testBridgeName,
	})
	assertArgs(t, spec.LinkUpArgs(), []string{wantLink, wantSet, testBridgeName, wantUp})
	assertArgs(t, spec.LinkDeleteArgs(), []string{
		wantLink, wantDelete, testBridgeName, wantType, wantBridge,
	})
	assertArgs(t, spec.LinkShowArgs(), []string{wantLink, wantShow, testBridgeName})
	assertArgs(t, spec.LinkMasterArgs(), []string{wantLink, wantShow, wantMaster, testBridgeName})
	assertArgs(t, spec.NATListArgs(), []string{wantList, wantTable, wantInet, testNATTable})
	assertArgs(t, spec.NATTableArgs(), []string{
		wantAdd, wantTable, wantInet, testNATTable, wantSemicolon,
		wantAdd, wantChain, wantInet, testNATTable, wantPostrouting,
		wantOpenBrace, wantType, wantNat, wantHook, wantPostrouting,
		wantPriority, "100", wantSemicolon, wantCloseBrace,
	})
	assertArgs(t, spec.NATRuleArgs(testWAN), []string{
		wantAdd, wantRule, wantInet, testNATTable, wantPostrouting,
		wantIP, wantSaddr, testCIDR, wantOifname, testWAN, wantMasquerade,
	})
	assertArgs(t, spec.NATDeleteArgs(), []string{wantDelete, wantTable, wantInet, testNATTable})

	if got := spec.GatewayCIDR(); got != testGatewayCIDR {
		t.Fatalf("GatewayCIDR() = %q, want %q", got, testGatewayCIDR)
	}

	if got := spec.Prefix(); got != 24 {
		t.Fatalf("Prefix() = %d, want 24", got)
	}

	if !spec.NATEnabled() {
		t.Fatal("NAT should be enabled")
	}

	if got := spec.String(); got != testBridgeName+" ("+testGatewayCIDR+")" {
		t.Fatalf("String() = %q", got)
	}
}

func TestEmptyNATTableDisablesNAT(t *testing.T) {
	for _, table := range []string{"", "   \t\n"} {
		spec := testSpec()
		spec.NATTable = table

		if spec.NATEnabled() {
			t.Fatalf("NAT enabled for table %q", table)
		}
	}
}

func TestBridgeSpecFromNetworkConfig(t *testing.T) {
	spec, err := NewBridgeSpec(testNetworkConfig())
	if err != nil {
		t.Fatal(err)
	}

	if spec.Name != testBridgeName || spec.CIDR != testCIDR || spec.Gateway != netip.MustParseAddr(testGateway) {
		t.Fatalf("spec = %+v", spec)
	}

	if spec.WANInterface != testWAN {
		t.Fatalf("WANInterface = %q", spec.WANInterface)
	}

	if err := spec.Validate(); err != nil {
		t.Fatalf("valid spec rejected: %v", err)
	}
}

func TestBridgeSpecRejectsUnusableNetworkConfig(t *testing.T) {
	tests := []struct {
		name string
		edit func(*BridgeSpec)
		want string
	}{
		{
			name: "invalid CIDR",
			edit: func(spec *BridgeSpec) { spec.CIDR = testInvalidCIDR },
			want: wantInvalidCIDR,
		},
		{
			name: "IPv6 CIDR",
			edit: func(spec *BridgeSpec) { spec.CIDR = testIPv6CIDR },
			want: wantInvalidCIDR,
		},
		{
			name: "prefix too long",
			edit: func(spec *BridgeSpec) { spec.CIDR = testBadPrefixCIDR },
			want: wantInvalidCIDR,
		},
		{
			name: "invalid gateway",
			edit: func(spec *BridgeSpec) { spec.Gateway = netip.Addr{} },
			want: "is not an IPv4 address",
		},
		{
			name: "IPv6 gateway",
			edit: func(spec *BridgeSpec) { spec.Gateway = netip.MustParseAddr(testIPv6Gateway) },
			want: "is not an IPv4 address",
		},
		{
			name: "gateway outside CIDR",
			edit: func(spec *BridgeSpec) { spec.Gateway = netip.MustParseAddr(testOutsideGateway) },
			want: "is outside",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec := testSpec()
			test.edit(&spec)

			err := spec.Validate()
			requireErrorContains(t, err, test.want)
		})
	}

	t.Run("config invalid CIDR", func(t *testing.T) {
		cfg := testNetworkConfig()
		cfg.CIDR = testInvalidCIDR

		_, err := NewBridgeSpec(cfg)
		requireErrorContains(t, err, wantInvalidCIDR)
	})

	t.Run("config invalid gateway", func(t *testing.T) {
		cfg := testNetworkConfig()
		cfg.Gateway = testInvalidGateway

		_, err := NewBridgeSpec(cfg)
		requireErrorContains(t, err, "is not an IPv4 address")
	})

	t.Run("config IPv6 gateway", func(t *testing.T) {
		cfg := testNetworkConfig()
		cfg.Gateway = testIPv6Gateway

		_, err := NewBridgeSpec(cfg)
		requireErrorContains(t, err, "is not an IPv4 address")
	})

	t.Run("config gateway outside", func(t *testing.T) {
		cfg := testNetworkConfig()
		cfg.Gateway = testOutsideGateway

		_, err := NewBridgeSpec(cfg)
		requireErrorContains(t, err, "is outside")
	})

	t.Run("config invalid CIDR wins over invalid gateway", func(t *testing.T) {
		cfg := testNetworkConfig()
		cfg.CIDR = testInvalidCIDR
		cfg.Gateway = testInvalidGateway

		_, err := NewBridgeSpec(cfg)
		requireErrorContains(t, err, wantInvalidCIDR)
	})
}

func TestBridgeSpecAcceptsHostBits(t *testing.T) {
	spec := testSpec()
	spec.CIDR = "192.168.124.9/24"

	if err := spec.Validate(); err != nil {
		t.Fatalf("host-bit CIDR rejected: %v", err)
	}

	if got := spec.GatewayCIDR(); got != testGatewayCIDR {
		t.Fatalf("GatewayCIDR() = %q, want %q", got, testGatewayCIDR)
	}
}

func TestBridgeSpecPrefixFallback(t *testing.T) {
	spec := testSpec()
	spec.CIDR = testInvalidCIDR

	if got := spec.Prefix(); got != 24 {
		t.Fatalf("Prefix() = %d, want 24", got)
	}
}

func TestParseDefaultInterfaceVariants(t *testing.T) {
	tests := []struct {
		name   string
		routes string
		want   string
		ok     bool
	}{
		{name: "IPv4 default", routes: testDefaultRoute, want: testWAN, ok: true},
		{
			name:   "IPv6 default with nexthop",
			routes: "default via fe80::1 dev wg1 proto ra\n    nexthop dev enp8s0\n",
			want:   testWG,
			ok:     true,
		},
		{name: "metric", routes: "default via 192.0.2.1 dev wg1 metric 50\n", want: testWG, ok: true},
		{name: "tabs", routes: "default\tvia\t192.0.2.1\tdev\tenp8s0\n", want: testWAN, ok: true},
		{
			name:   "second line",
			routes: "default unreachable\n   default via 192.0.2.1 dev wg1 proto static\n",
			want:   testWG,
			ok:     true,
		},
		{name: "empty", routes: ""},
		{name: "whitespace", routes: "   \n\t\n"},
		{name: "non-default route", routes: "192.168.1.0/24 via 192.168.1.1\n"},
		{name: "default without dev", routes: "default\n"},
		{name: "trailing dev", routes: "default dev\n"},
		{name: "continuation line", routes: "default via fe80::1\n    nexthop dev enp8s0\n", want: testWAN, ok: true},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, ok := ParseDefaultInterface(test.routes)
			if ok != test.ok || got != test.want {
				t.Fatalf("ParseDefaultInterface() = %q, %v; want %q, %v", got, ok, test.want, test.ok)
			}
		})
	}
}

func TestDiscoverWAN(t *testing.T) {
	t.Run("discovers interface", func(t *testing.T) {
		runner := newFakeRunner().withStdout(wantIP, testDefaultRoute)

		wan, err := DiscoverWAN(context.Background(), runner)
		if err != nil {
			t.Fatal(err)
		}

		if wan != testWAN {
			t.Fatalf("wan = %q, want %q", wan, testWAN)
		}

		assertCalls(t, runner, wantIP, [][]string{{
			wantRoute, wantShow, wantDefault,
		}})
	})

	t.Run("missing default route", func(t *testing.T) {
		runner := newFakeRunner().withStdout(wantIP, "")

		_, err := DiscoverWAN(context.Background(), runner)
		requireErrorContains(t, err, testNoRouteError, "clusters.<name>.network.wan_interface")
	})

	t.Run("runner failure", func(t *testing.T) {
		runner := newFakeRunner().failing(wantIP, testReasonDenied)

		_, err := DiscoverWAN(context.Background(), runner)
		requireErrorContains(t, err, "failed to read the default route", testReasonDenied)
	})
}

func TestParseAttachmentListing(t *testing.T) {
	tests := []struct {
		name    string
		listing string
		want    []string
	}{
		{name: "empty", listing: "", want: []string{}},
		{name: "whitespace", listing: " \n\t\n", want: []string{}},
		{name: "malformed", listing: "garbage\n6 v2\n1: \n", want: []string{}},
		{
			name: "peer suffix sorted",
			listing: "6: v1@v0: <BROADCAST,MULTICAST,M-DOWN> mtu 1500 master k8sbr0 state disabled\n" +
				"5: v0@v1: <BROADCAST,MULTICAST,M-DOWN> mtu 1500 master k8sbr0 state disabled\n",
			want: []string{"v0", "v1"},
		},
		{
			name:    "duplicates removed and sorted",
			listing: "3: vnet1@x: state\n1: vnet0@x: state\n2: vnet1@y: state\n",
			want:    []string{testMember0, testMember1},
		},
		{
			name:    "leading whitespace",
			listing: "   6: v1@v0: <flags>\n",
			want:    []string{"v1"},
		},
		{
			name:    "master token skipped",
			listing: "7: master foo: flags\n",
			want:    []string{},
		},
		{
			name:    "name without peer",
			listing: "8: v3: flags\n",
			want:    []string{"v3"},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got := ParseAttachmentListing(test.listing)
			if got == nil {
				t.Fatal("ParseAttachmentListing returned a nil slice")
			}

			assertArgs(t, got, test.want)
		})
	}
}

func TestReadAttachmentsFromSysfs(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName, testMember1, testMember0)

	attachments, err := ReadAttachments(testBridgeName, root)
	if err != nil {
		t.Fatal(err)
	}

	if attachments.Bridge != testBridgeName {
		t.Fatalf("bridge = %q", attachments.Bridge)
	}

	assertArgs(t, attachments.Members, []string{testMember0, testMember1})

	if attachments.Source != filepath.Join(root, testBridgeName, "brif") {
		t.Fatalf("source = %q", attachments.Source)
	}

	if attachments.IsEmpty() || !attachments.DirectoryExists {
		t.Fatalf("attachments = %+v", attachments)
	}

	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	if !bridge.Exists() {
		t.Fatal("bridge should exist")
	}

	runner := newFakeRunner()

	got, err := bridge.Attachments(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.Equal(got.Members, attachments.Members) {
		t.Fatalf("members = %q, want %q", got.Members, attachments.Members)
	}

	if len(runner.calls) != 0 {
		t.Fatalf("sysfs read invoked runner: %v", runner.calls)
	}
}

func TestReadAttachmentsErrors(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, testBridgeName), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, testBridgeName, "brif"), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}

	_, err := ReadAttachments(testBridgeName, root)
	requireErrorContains(t, err, "read bridge attachments", "brif")
}

func TestAttachmentsFallbackToIP(t *testing.T) {
	root := t.TempDir()
	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	listing := "6: vnet1@v0: <BROADCAST,MULTICAST,M-DOWN> mtu 1500 master k8sbr0 state disabled\n" +
		"5: vnet0@v1: <BROADCAST,MULTICAST,M-DOWN> mtu 1500 master k8sbr0 state disabled\n" +
		"7: vnet1@v2: duplicate entry\n\n   \nmalformed line\n"

	runner := newFakeRunner().withStdout(wantIP, listing)

	attachments, err := bridge.Attachments(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	assertArgs(t, attachments.Members, []string{testMember0, testMember1})

	if attachments.Source != "ip link show master "+testBridgeName {
		t.Fatalf("source = %q", attachments.Source)
	}

	if attachments.DirectoryExists || attachments.IsEmpty() {
		t.Fatalf("attachments = %+v", attachments)
	}

	assertCalls(t, runner, wantIP, [][]string{{wantLink, wantShow, wantMaster, testBridgeName}})
}

func TestAttachmentsFallbackEmptyAndErrors(t *testing.T) {
	tests := []struct {
		name    string
		runner  *fakeRunner
		wantErr string
	}{
		{
			name:   "empty listing",
			runner: newFakeRunner().withStdout(wantIP, "\n  \n"),
		},
		{
			name:   "device does not exist",
			runner: newFakeRunner().failing(wantIP, testDeviceMissing),
		},
		{
			name:   "cannot find device",
			runner: newFakeRunner().failing(wantIP, testCannotFind),
		},
		{
			name:    "other failure propagates",
			runner:  newFakeRunner().failing(wantIP, testReasonDenied),
			wantErr: testReasonDenied,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			bridge := NewBridge(testSpec()).WithSysClassNet(t.TempDir())

			attachments, err := bridge.Attachments(context.Background(), test.runner)
			if test.wantErr != "" {
				requireErrorContains(t, err, test.wantErr)

				return
			}

			if err != nil {
				t.Fatal(err)
			}

			if !attachments.IsEmpty() || attachments.Members == nil || attachments.DirectoryExists {
				t.Fatalf("attachments = %+v", attachments)
			}
		})
	}
}

func TestMissingBridgeHasNoAttachments(t *testing.T) {
	root := t.TempDir()

	attachments, err := ReadAttachments(testBridgeName, root)
	if err != nil {
		t.Fatal(err)
	}

	if !attachments.IsEmpty() || attachments.Members == nil || attachments.DirectoryExists {
		t.Fatalf("attachments = %+v", attachments)
	}

	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	if bridge.Exists() {
		t.Fatal("missing bridge reported present")
	}
}

func TestRequireDetachable(t *testing.T) {
	attachments := BridgeAttachments{
		Bridge:          testBridgeName,
		Members:         []string{testMember0, testMember1},
		Source:          testBridgeName,
		DirectoryExists: true,
	}

	err := RequireDetachable(attachments)
	requireErrorContains(t, err, "still has 2 attached interface(s)", "vnet0, vnet1", "--force")

	empty := BridgeAttachments{
		Bridge:          testBridgeName,
		Members:         []string{},
		Source:          testBridgeName,
		DirectoryExists: true,
	}
	if err := RequireDetachable(empty); err != nil {
		t.Fatalf("empty bridge refused: %v", err)
	}
}

func TestEnsureCreatesThenReusesBridge(t *testing.T) {
	root := t.TempDir()
	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	runner := newFakeRunner()

	state, err := bridge.Ensure(context.Background(), runner, false)
	if err != nil {
		t.Fatal(err)
	}

	if state != BridgeStateCreated {
		t.Fatalf("state = %q, want created", state)
	}

	assertCalls(t, runner, wantIP, [][]string{
		{wantLink, wantShow, wantMaster, testBridgeName},
		{wantLink, wantAdd, testBridgeName, wantType, wantBridge},
		{wantLink, wantSet, testBridgeName, wantUp},
		{wantAddr, wantAdd, testGatewayCIDR, wantDev, testBridgeName},
	})
	assertCalls(t, runner, wantNft, [][]string{
		{wantList, wantTable, wantInet, testNATTable},
		testSpec().NATRuleArgs(testWAN),
	})

	if err := os.MkdirAll(filepath.Join(root, testBridgeName), 0o700); err != nil {
		t.Fatal(err)
	}

	runner = newFakeRunner()

	state, err = bridge.Ensure(context.Background(), runner, false)
	if err != nil {
		t.Fatal(err)
	}

	if state != BridgeStateReconciled {
		t.Fatalf("state = %q, want reconciled", state)
	}

	assertCalls(t, runner, wantIP, [][]string{
		{wantLink, wantSet, testBridgeName, wantUp},
		{wantAddr, wantAdd, testGatewayCIDR, wantDev, testBridgeName},
	})
}

func TestEnsureInstallsNATTableAndRule(t *testing.T) {
	root := t.TempDir()
	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	runner := newFakeRunner().failingOnce(wantNft, testNoSuchTable)

	if _, err := bridge.Ensure(context.Background(), runner, false); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, runner, wantNft, [][]string{
		{wantList, wantTable, wantInet, testNATTable},
		testSpec().NATTableArgs(),
		testSpec().NATRuleArgs(testWAN),
	})
}

func TestEnsureSkipsTableCreationWhenPresent(t *testing.T) {
	root := t.TempDir()
	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	runner := newFakeRunner().withStdout(wantNft, "table inet k8slab {\n}\n")

	if _, err := bridge.Ensure(context.Background(), runner, false); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, runner, wantNft, [][]string{
		{wantList, wantTable, wantInet, testNATTable},
		testSpec().NATRuleArgs(testWAN),
	})
}

func TestEnsureReusesExistingMasquerade(t *testing.T) {
	listing := `table inet k8slab {
	chain postrouting {
		type nat hook postrouting priority srcnat; policy accept;
		ip saddr 192.168.124.0/24 oifname "eth0" masquerade
	}
}`
	runner := newFakeRunner().withStdout(wantNft, listing)
	spec := testSpec()
	spec.WANInterface = "eth0"
	bridge := NewBridge(spec).WithSysClassNet(t.TempDir())

	if _, err := bridge.Ensure(context.Background(), runner, false); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, runner, wantNft, [][]string{spec.NATListArgs()})
}

func TestEnsureRefusesFailedNATObservation(t *testing.T) {
	runner := newFakeRunner().failing(wantNft, testNftDenied)
	spec := testSpec()
	bridge := NewBridge(spec).WithSysClassNet(t.TempDir())

	_, err := bridge.Ensure(context.Background(), runner, false)
	requireErrorContains(t, err, testNftDenied)
	assertCalls(t, runner, wantNft, [][]string{spec.NATListArgs()})
}

func TestEnsureDiscoversWANWhenUnset(t *testing.T) {
	spec := testSpec()
	spec.WANInterface = ""

	root := t.TempDir()
	bridge := NewBridge(spec).WithSysClassNet(root)
	runner := newFakeRunner().
		withStdout(wantIP, "default via 192.0.2.1 dev wg1 proto static\n").
		withStdout(wantNft, "table inet k8slab {}")

	if _, err := bridge.Ensure(context.Background(), runner, false); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, runner, wantNft, [][]string{
		{wantList, wantTable, wantInet, testNATTable},
		testSpec().NATRuleArgs(testWG),
	})
}

func TestEnsurePropagatesWANDiscoveryFailure(t *testing.T) {
	spec := testSpec()
	spec.WANInterface = ""

	root := t.TempDir()
	bridge := NewBridge(spec).WithSysClassNet(root)
	runner := newFakeRunner().failingVerb(wantIP, wantRoute, "default route unavailable")

	_, err := bridge.Ensure(context.Background(), runner, false)
	requireErrorContains(t, err, "failed to read the default route", "default route unavailable")

	if calls := runner.argvOf(wantNft); len(calls) != 0 {
		t.Fatalf("nft invoked after discovery failure: %q", calls)
	}
}

func TestEnsureToleratesAlreadyAssignedAddress(t *testing.T) {
	for _, reason := range []string{testReasonFileExists, "Error: ipv4: Address already assigned."} {
		t.Run(reason, func(t *testing.T) {
			root := t.TempDir()
			writeSysfs(t, root, testBridgeName)

			bridge := NewBridge(testSpec()).WithSysClassNet(root)
			runner := newFakeRunner().failingVerb(wantIP, wantAddr, reason).
				withStdout(wantIP, "4: "+testBridgeName+" inet "+testGatewayCIDR+" scope global")

			state, err := bridge.Ensure(context.Background(), runner, false)
			if err != nil {
				t.Fatal(err)
			}

			if state != BridgeStatePresent {
				t.Fatalf("state = %q, want present", state)
			}

			assertCalls(t, runner, wantIP, [][]string{
				{wantLink, wantSet, testBridgeName, wantUp},
				{wantAddr, wantAdd, testGatewayCIDR, wantDev, testBridgeName},
				testSpec().AddrShowArgs(),
			})
		})
	}
}

func TestEnsurePropagatesAddressFailure(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName)

	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	runner := newFakeRunner().failingVerb(wantIP, wantAddr, testReasonDenied)

	_, err := bridge.Ensure(context.Background(), runner, false)
	requireErrorContains(t, err, testReasonDenied)

	if calls := runner.argvOf(wantNft); len(calls) != 0 {
		t.Fatalf("nft invoked after address failure: %q", calls)
	}
}

func TestEnsureRefusesDifferentAddressPrefix(t *testing.T) {
	spec := testSpec()
	bridge := NewBridge(spec).WithSysClassNet(t.TempDir())
	runner := newFakeRunner().failingVerb(wantIP, wantAddr, testReasonFileExists).
		withStdout(wantIP, "4: "+testBridgeName+" inet 192.168.124.1/25 scope global")

	_, err := bridge.Ensure(context.Background(), runner, false)
	requireErrorContains(t, err, testGatewayCIDR)

	if calls := runner.argvOf(wantNft); len(calls) != 0 {
		t.Fatalf("nft invoked with wrong gateway prefix: %q", calls)
	}
}

func TestEnsureForceRecreatesBridge(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName)

	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	runner := newFakeRunner().withStdout(wantNft, "table inet k8slab {}")

	state, err := bridge.Ensure(context.Background(), runner, true)
	if err != nil {
		t.Fatal(err)
	}

	if state != BridgeStateReconciled {
		t.Fatalf("state = %q, want reconciled", state)
	}

	assertCalls(t, runner, wantIP, [][]string{
		{wantLink, wantDelete, testBridgeName, wantType, wantBridge},
		{wantLink, wantAdd, testBridgeName, wantType, wantBridge},
		{wantLink, wantSet, testBridgeName, wantUp},
		{wantAddr, wantAdd, testGatewayCIDR, wantDev, testBridgeName},
	})

	nft := runner.argvOf(wantNft)
	if len(nft) == 0 || !slices.Equal(nft[0], []string{wantDelete, wantTable, wantInet, testNATTable}) {
		t.Fatalf("forced setup did not delete NAT first: %q", nft)
	}
}

func TestEnsureForceWithAttachmentsDoesNotRecreate(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName, testMember0)

	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	runner := newFakeRunner()

	state, err := bridge.Ensure(context.Background(), runner, true)
	if err != nil {
		t.Fatal(err)
	}

	if state != BridgeStateReconciled {
		t.Fatalf("state = %q, want reconciled", state)
	}

	assertCalls(t, runner, wantIP, [][]string{
		{wantLink, wantSet, testBridgeName, wantUp},
		{wantAddr, wantAdd, testGatewayCIDR, wantDev, testBridgeName},
	})
}

func TestEnsureSkipsNATWhenDisabled(t *testing.T) {
	spec := testSpec()
	spec.NATTable = " \t"

	root := t.TempDir()
	writeSysfs(t, root, testBridgeName)

	bridge := NewBridge(spec).WithSysClassNet(root)
	runner := newFakeRunner()

	state, err := bridge.Ensure(context.Background(), runner, false)
	if err != nil {
		t.Fatal(err)
	}

	if state != BridgeStateReconciled {
		t.Fatalf("state = %q, want reconciled", state)
	}

	if calls := runner.argvOf(wantNft); len(calls) != 0 {
		t.Fatalf("nft invoked with NAT disabled: %q", calls)
	}

	runner = newFakeRunner()

	status, err := bridge.Status(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if status.NAT {
		t.Fatal("status reported NAT loaded while disabled")
	}

	if calls := runner.argvOf(wantNft); len(calls) != 0 {
		t.Fatalf("status invoked nft while NAT disabled: %q", calls)
	}

	if err := bridge.Remove(context.Background(), runner); err != nil {
		t.Fatal(err)
	}

	if calls := runner.argvOf(wantNft); len(calls) != 0 {
		t.Fatalf("remove invoked nft while NAT disabled: %q", calls)
	}
}

func TestEnsurePropagatesStepErrors(t *testing.T) {
	t.Run("link up", func(t *testing.T) {
		root := t.TempDir()
		writeSysfs(t, root, testBridgeName)

		bridge := NewBridge(testSpec()).WithSysClassNet(root)
		runner := newFakeRunner().failingVerb(wantIP, wantLink, testReasonDenied)

		_, err := bridge.Ensure(context.Background(), runner, false)
		requireErrorContains(t, err, testReasonDenied)

		if calls := runner.argvOf(wantNft); len(calls) != 0 {
			t.Fatalf("nft invoked after link up failure: %q", calls)
		}
	})

	t.Run("NAT table create", func(t *testing.T) {
		root := t.TempDir()
		bridge := NewBridge(testSpec()).WithSysClassNet(root)
		runner := newFakeRunner().
			failingOnce(wantNft, testNoSuchTable).
			failingVerb(wantNft, wantAdd, "syntax error")

		_, err := bridge.Ensure(context.Background(), runner, false)
		requireErrorContains(t, err, "syntax error")

		assertCalls(t, runner, wantNft, [][]string{
			{wantList, wantTable, wantInet, testNATTable},
			testSpec().NATTableArgs(),
		})
	})

	t.Run("NAT rule", func(t *testing.T) {
		root := t.TempDir()
		bridge := NewBridge(testSpec()).WithSysClassNet(root)
		runner := newFakeRunner().
			withStdout(wantNft, "table inet k8slab {}").
			failingVerb(wantNft, wantAdd, "syntax error")

		_, err := bridge.Ensure(context.Background(), runner, false)
		requireErrorContains(t, err, "syntax error")

		assertCalls(t, runner, wantNft, [][]string{
			{wantList, wantTable, wantInet, testNATTable},
			testSpec().NATRuleArgs(testWAN),
		})
	})
}

func TestRemoveDeletesTableAndLink(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName)

	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	runner := newFakeRunner()

	if err := bridge.Remove(context.Background(), runner); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, runner, wantNft, [][]string{
		{wantDelete, wantTable, wantInet, testNATTable},
	})
	assertCalls(t, runner, wantIP, [][]string{
		{wantLink, wantDelete, testBridgeName, wantType, wantBridge},
	})
}

func TestRemoveMissingBridgeSucceeds(t *testing.T) {
	for _, reason := range []string{testCannotFind, testDeviceMissing} {
		t.Run(reason, func(t *testing.T) {
			bridge := NewBridge(testSpec()).WithSysClassNet(t.TempDir())
			runner := newFakeRunner().failing(wantIP, reason)

			if err := bridge.Remove(context.Background(), runner); err != nil {
				t.Fatal(err)
			}

			assertCalls(t, runner, wantIP, [][]string{
				{wantLink, wantDelete, testBridgeName, wantType, wantBridge},
			})
		})
	}
}

func TestRemoveToleratesAbsentTable(t *testing.T) {
	spec := testSpec()
	bridge := NewBridge(spec).WithSysClassNet(t.TempDir())
	runner := newFakeRunner().failing(wantNft, testNoSuchTable)

	if err := bridge.Remove(context.Background(), runner); err != nil {
		t.Fatal(err)
	}

	assertCalls(t, runner, wantNft, [][]string{spec.NATDeleteArgs()})
	assertCalls(t, runner, wantIP, [][]string{spec.LinkDeleteArgs()})
}

func TestRemoveStopsWhenNATDeletionIsDenied(t *testing.T) {
	spec := testSpec()
	bridge := NewBridge(spec).WithSysClassNet(t.TempDir())
	runner := newFakeRunner().failing(wantNft, testNftDenied)

	err := bridge.Remove(context.Background(), runner)
	requireErrorContains(t, err, testNftDenied)
	assertCalls(t, runner, wantNft, [][]string{spec.NATDeleteArgs()})
	assertCalls(t, runner, wantIP, nil)

	if tableAlreadyAbsent(os.ErrNotExist) {
		t.Fatal("missing executable treated as absent table")
	}
}

func TestRemovePropagatesUnexpectedErrors(t *testing.T) {
	t.Run("nft", func(t *testing.T) {
		bridge := NewBridge(testSpec()).WithSysClassNet(t.TempDir())
		runner := newFakeRunner().failing(wantNft, "syntax error")

		err := bridge.Remove(context.Background(), runner)
		requireErrorContains(t, err, "syntax error")

		if calls := runner.argvOf(wantIP); len(calls) != 0 {
			t.Fatalf("link delete invoked after nft failure: %q", calls)
		}
	})

	t.Run("ip", func(t *testing.T) {
		bridge := NewBridge(testSpec()).WithSysClassNet(t.TempDir())
		runner := newFakeRunner().failing(wantIP, testReasonDenied)

		err := bridge.Remove(context.Background(), runner)
		requireErrorContains(t, err, testReasonDenied)
	})
}

func TestStatusReportsBridgeMembershipAndNAT(t *testing.T) {
	root := t.TempDir()
	writeSysfs(t, root, testBridgeName, testMember0)

	bridge := NewBridge(testSpec()).WithSysClassNet(root)
	runner := newFakeRunner().withStdout(wantNft, "table inet k8slab {}")

	status, err := bridge.Status(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if status.Bridge != testBridgeName || !status.Present || status.Gateway != testGatewayCIDR {
		t.Fatalf("status = %+v", status)
	}

	assertArgs(t, status.Members, []string{testMember0})

	if !status.NAT {
		t.Fatal("NAT not reported")
	}

	runner = newFakeRunner().failing(wantNft, testNoSuchTable)

	status, err = bridge.Status(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if status.NAT {
		t.Fatal("missing NAT table reported loaded")
	}

	missingRoot := t.TempDir()
	missing := NewBridge(testSpec()).WithSysClassNet(missingRoot)
	runner = newFakeRunner().withStdout(wantIP, "")

	status, err = missing.Status(context.Background(), runner)
	if err != nil {
		t.Fatal(err)
	}

	if status.Present || status.Members == nil || len(status.Members) != 0 {
		t.Fatalf("missing bridge status = %+v", status)
	}
}

func TestBridgeCancellation(t *testing.T) {
	t.Run("before start", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()

		bridge := NewBridge(testSpec()).WithSysClassNet(t.TempDir())
		runner := newFakeRunner()

		_, err := bridge.Ensure(ctx, runner, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}

		if len(runner.calls) != 0 {
			t.Fatalf("cancelled ensure invoked runner: %v", runner.calls)
		}
	})

	t.Run("between probe and create", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		runner := newFakeRunner()
		runner.onCall = func(Command) { cancel() }

		bridge := NewBridge(testSpec()).WithSysClassNet(t.TempDir())

		_, err := bridge.Ensure(ctx, runner, false)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}

		assertCalls(t, runner, wantIP, [][]string{
			{wantLink, wantShow, wantMaster, testBridgeName},
		})
	})
}
