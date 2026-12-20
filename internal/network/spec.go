package network

import (
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/moeryomenko/k8labs/internal/config"
)

const (
	tokenLink       = "link"
	tokenAdd        = "add"
	tokenAddr       = "addr"
	tokenDev        = "dev"
	tokenType       = "type"
	tokenBridge     = "bridge"
	tokenSet        = "set"
	tokenUp         = "up"
	tokenDelete     = "delete"
	tokenShow       = "show"
	tokenMaster     = "master"
	tokenTable      = "table"
	tokenChain      = "chain"
	tokenList       = "list"
	tokenRule       = "rule"
	tokenIP         = "ip"
	tokenSaddr      = "saddr"
	tokenOifname    = "oifname"
	tokenMasquerade = "masquerade"
	tokenNat        = "nat"
	tokenHook       = "hook"
	tokenPriority   = "priority"
	tokenRoute      = "route"
	tokenDefault    = "default"
)

// BridgeSpec describes one workload bridge, its addressing, and its NAT table.
type BridgeSpec struct {
	// Name is the bridge interface name.
	Name string
	// CIDR is the IPv4 network assigned to the bridge.
	CIDR string
	// Gateway is the bridge address and must fall inside CIDR.
	Gateway netip.Addr
	// NATTable names the nftables table; whitespace only disables NAT.
	NATTable string
	// WANInterface overrides default-route discovery when non-empty.
	WANInterface string
}

// NewBridgeSpec validates and adapts a cluster network configuration.
func NewBridgeSpec(network config.Network) (BridgeSpec, error) {
	if _, err := parseIPv4Prefix(network.CIDR); err != nil {
		return BridgeSpec{}, fmt.Errorf("network.cidr %q is not an IPv4 CIDR", network.CIDR)
	}

	gateway, err := netip.ParseAddr(network.Gateway)
	if err != nil || !gateway.Is4() {
		return BridgeSpec{}, fmt.Errorf("network.gateway %q is not an IPv4 address", network.Gateway)
	}

	spec := BridgeSpec{
		Name:         network.BridgeName,
		CIDR:         network.CIDR,
		Gateway:      gateway,
		NATTable:     network.NATTable,
		WANInterface: network.WANInterface,
	}
	if err := spec.Validate(); err != nil {
		return BridgeSpec{}, err
	}

	return spec, nil
}

// Validate reports an unusable CIDR or gateway.
func (s BridgeSpec) Validate() error {
	prefix, err := parseIPv4Prefix(s.CIDR)
	if err != nil {
		return fmt.Errorf("network.cidr %q is not an IPv4 CIDR", s.CIDR)
	}

	if !s.Gateway.Is4() {
		return fmt.Errorf("network.gateway %s is not an IPv4 address", s.Gateway)
	}

	if !prefix.Contains(s.Gateway) {
		return fmt.Errorf("network.gateway %s is outside %s", s.Gateway, s.CIDR)
	}

	return nil
}

// GatewayCIDR renders the gateway with the bridge prefix length.
func (s BridgeSpec) GatewayCIDR() string {
	return s.Gateway.String() + "/" + strconv.Itoa(s.Prefix())
}

// Prefix returns the CIDR prefix length, defaulting to 24 for an invalid CIDR.
func (s BridgeSpec) Prefix() int {
	prefix, err := parseIPv4Prefix(s.CIDR)
	if err != nil {
		return 24
	}

	return prefix.Bits()
}

// NATEnabled reports whether a NAT table is configured.
func (s BridgeSpec) NATEnabled() bool {
	return strings.TrimSpace(s.NATTable) != ""
}

// LinkAddArgs renders the bridge creation argv.
func (s BridgeSpec) LinkAddArgs() []string {
	return []string{tokenLink, tokenAdd, s.Name, tokenType, tokenBridge}
}

// AddrAddArgs renders the gateway address argv.
func (s BridgeSpec) AddrAddArgs() []string {
	return []string{tokenAddr, tokenAdd, s.GatewayCIDR(), tokenDev, s.Name}
}

// AddrShowArgs renders a one-line IPv4 address listing for this interface.
func (s BridgeSpec) AddrShowArgs() []string {
	return []string{"-o", "-4", tokenAddr, tokenShow, tokenDev, s.Name}
}

// LinkUpArgs renders the link activation argv.
func (s BridgeSpec) LinkUpArgs() []string {
	return []string{tokenLink, tokenSet, s.Name, tokenUp}
}

// LinkDeleteArgs renders the bridge removal argv.
func (s BridgeSpec) LinkDeleteArgs() []string {
	return []string{tokenLink, tokenDelete, s.Name, tokenType, tokenBridge}
}

// LinkShowArgs renders the bridge existence argv.
func (s BridgeSpec) LinkShowArgs() []string {
	return []string{tokenLink, tokenShow, s.Name}
}

// LinkMasterArgs renders the attached-interface listing argv.
func (s BridgeSpec) LinkMasterArgs() []string {
	return []string{tokenLink, tokenShow, tokenMaster, s.Name}
}

// NATListArgs renders the table status argv.
func (s BridgeSpec) NATListArgs() []string {
	return []string{tokenList, tokenTable, NFTFamily, s.NATTable}
}

// NATTableArgs renders the table and postrouting chain creation argv.
func (s BridgeSpec) NATTableArgs() []string {
	return []string{
		tokenAdd, tokenTable, NFTFamily, s.NATTable, ";",
		tokenAdd, tokenChain, NFTFamily, s.NATTable, NFTChain,
		"{", tokenType, tokenNat, tokenHook, NFTChain, tokenPriority, NFTPriority, ";", "}",
	}
}

// NATRuleArgs renders the masquerade rule argv for wan.
func (s BridgeSpec) NATRuleArgs(wan string) []string {
	return []string{
		tokenAdd, tokenRule, NFTFamily, s.NATTable, NFTChain,
		tokenIP, tokenSaddr, s.CIDR, tokenOifname, wan, tokenMasquerade,
	}
}

// hasNATRule matches nft's canonical rule in the managed chain. Rules in
// other chains and rules with additional expressions cannot satisfy setup.
func (s BridgeSpec) hasNATRule(listing, wan string) bool {
	source := strings.TrimSuffix(s.CIDR, "/32")
	quotedWAN := strconv.Quote(wan)
	inPostrouting := false

	for line := range strings.SplitSeq(listing, "\n") {
		fields := strings.Fields(line)
		switch {
		case len(fields) == 3 && fields[0] == tokenChain && fields[2] == "{":
			inPostrouting = fields[1] == NFTChain
		case len(fields) == 1 && fields[0] == "}":
			inPostrouting = false
		case inPostrouting:
			if slices.Equal(fields, []string{tokenIP, tokenSaddr, source, tokenOifname, quotedWAN, tokenMasquerade}) {
				return true
			}
		}
	}

	return false
}

// NATDeleteArgs renders the table deletion argv.
func (s BridgeSpec) NATDeleteArgs() []string {
	return []string{tokenDelete, tokenTable, NFTFamily, s.NATTable}
}

// String summarizes the bridge and its gateway.
func (s BridgeSpec) String() string {
	return fmt.Sprintf("%s (%s)", s.Name, s.GatewayCIDR())
}

func parseIPv4Prefix(cidr string) (netip.Prefix, error) {
	prefix, err := netip.ParsePrefix(cidr)
	if err != nil {
		return netip.Prefix{}, err
	}

	if !prefix.Addr().Is4() {
		return netip.Prefix{}, errors.New("not an IPv4 prefix")
	}

	return prefix, nil
}
