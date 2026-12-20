package network

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// DefaultSysClassNet is the host sysfs network class directory.
const DefaultSysClassNet = "/sys/class/net"

const missingNFTTable = "No such file or directory"

// BridgeAttachments is the interface membership read for a bridge.
type BridgeAttachments struct {
	// Bridge is the bridge whose membership was read.
	Bridge string
	// Members are the sorted unique attached interface names.
	Members []string
	// Source names the sysfs path or ip listing used for the read.
	Source string
	// DirectoryExists reports whether the bridge is visible under sysfs.
	DirectoryExists bool
}

// IsEmpty reports whether no interface is attached.
func (a BridgeAttachments) IsEmpty() bool {
	return len(a.Members) == 0
}

// BridgeState is what Bridge.Ensure observed and did.
type BridgeState string

const (
	// BridgeStateCreated means the bridge did not exist and was created.
	BridgeStateCreated BridgeState = "created"
	// BridgeStatePresent means the bridge existed and was reused as-is.
	BridgeStatePresent BridgeState = "present"
	// BridgeStateReconciled means the bridge existed and its state was applied.
	BridgeStateReconciled BridgeState = "reconciled"
)

// BridgeStatus is the observed bridge state.
type BridgeStatus struct {
	// Bridge is the bridge name.
	Bridge string
	// Present reports whether the bridge exists.
	Present bool
	// Gateway is the configured gateway with prefix length.
	Gateway string
	// Members are the sorted unique attached interfaces.
	Members []string
	// NAT reports whether the configured NAT table is loaded.
	NAT bool
}

// Bridge reads, creates, reconciles, and removes one workload bridge.
type Bridge struct {
	spec        BridgeSpec
	sysClassNet string
}

// NewBridge returns a bridge backed by the host sysfs root.
func NewBridge(spec BridgeSpec) Bridge {
	return Bridge{spec: spec, sysClassNet: DefaultSysClassNet}
}

// WithSysClassNet returns a copy reading bridge membership from root.
func (b Bridge) WithSysClassNet(root string) Bridge {
	b.sysClassNet = root

	return b
}

// Spec returns the bridge specification.
func (b Bridge) Spec() BridgeSpec {
	return b.spec
}

// SysClassNet returns the sysfs network class root.
func (b Bridge) SysClassNet() string {
	return b.sysClassNet
}

// Exists reports whether the bridge directory is visible under sysfs.
func (b Bridge) Exists() bool {
	info, err := os.Stat(filepath.Join(b.sysClassNet, b.spec.Name))

	return err == nil && info.IsDir()
}

// ReadAttachments reads bridge membership from sysfs without touching the
// network stack.
func ReadAttachments(bridge, sysClassNet string) (BridgeAttachments, error) {
	source := filepath.Join(sysClassNet, bridge, "brif")

	members := make([]string, 0)

	entries, err := os.ReadDir(source)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return BridgeAttachments{}, fmt.Errorf("read bridge attachments %s: %w", source, err)
	}

	if err == nil {
		for _, entry := range entries {
			members = append(members, entry.Name())
		}
	}

	directoryExists := false

	if info, statErr := os.Stat(filepath.Join(sysClassNet, bridge)); statErr == nil {
		directoryExists = info.IsDir()
	}

	return BridgeAttachments{
		Bridge:          bridge,
		Members:         sortedUnique(members),
		Source:          source,
		DirectoryExists: directoryExists,
	}, nil
}

// Attachments reads bridge membership from sysfs and falls back to the ip
// master listing when the bridge is not visible in this namespace.
func (b Bridge) Attachments(ctx context.Context, runner Runner) (BridgeAttachments, error) {
	if err := ctx.Err(); err != nil {
		return BridgeAttachments{}, err
	}

	attachments, err := ReadAttachments(b.spec.Name, b.sysClassNet)
	if err != nil || attachments.DirectoryExists {
		return attachments, err
	}

	return b.fallbackAttachments(ctx, runner)
}

func (b Bridge) fallbackAttachments(ctx context.Context, runner Runner) (BridgeAttachments, error) {
	listing, err := execute(ctx, runner, Command{Program: IPProgram, Args: b.spec.LinkMasterArgs()})
	if err != nil {
		if deviceMissing(err.Error()) {
			return BridgeAttachments{
				Bridge:  b.spec.Name,
				Members: make([]string, 0),
				Source:  masterSource(b.spec.Name),
			}, nil
		}

		return BridgeAttachments{}, err
	}

	return BridgeAttachments{
		Bridge:  b.spec.Name,
		Members: ParseAttachmentListing(listing),
		Source:  masterSource(b.spec.Name),
	}, nil
}

func masterSource(bridge string) string {
	return fmt.Sprintf("%s link show master %s", IPProgram, bridge)
}

// ParseAttachmentListing extracts sorted unique interface names from
// `ip link show master <bridge>` output.
func ParseAttachmentListing(listing string) []string {
	members := make([]string, 0)

	for line := range strings.SplitSeq(listing, "\n") {
		if member, ok := parseAttachmentLine(line); ok {
			members = append(members, member)
		}
	}

	return sortedUnique(members)
}

func parseAttachmentLine(line string) (string, bool) {
	_, rest, ok := strings.Cut(strings.TrimSpace(line), ": ")
	if !ok {
		return "", false
	}

	name, _, _ := strings.Cut(rest, "@")
	name, _, _ = strings.Cut(name, ":")
	name = strings.TrimSpace(name)

	if name == "" || strings.HasPrefix(name, "master ") {
		return "", false
	}

	return name, true
}

// ParseDefaultInterface extracts the egress device from `ip route show
// default` output.
func ParseDefaultInterface(routes string) (string, bool) {
	for line := range strings.SplitSeq(routes, "\n") {
		fields := strings.Fields(line)
		for index, field := range fields {
			if field == tokenDev && index+1 < len(fields) {
				return fields[index+1], true
			}
		}
	}

	return "", false
}

// DiscoverWAN finds the interface carrying the default route.
func DiscoverWAN(ctx context.Context, runner Runner) (string, error) {
	output, err := execute(ctx, runner, Command{
		Program: IPProgram,
		Args:    []string{tokenRoute, tokenShow, tokenDefault},
	})
	if err != nil {
		return "", fmt.Errorf("failed to read the default route: %w", err)
	}

	wan, ok := ParseDefaultInterface(output)
	if !ok {
		return "", errors.New(
			"no default route found; set clusters.<name>.network.wan_interface to name the NAT egress interface",
		)
	}

	return wan, nil
}

// Ensure creates or reconciles the bridge, its gateway address, and its NAT
// table and rule.
func (b Bridge) Ensure(ctx context.Context, runner Runner, force bool) (BridgeState, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}

	attachments, err := b.Attachments(ctx, runner)
	if err != nil {
		return "", err
	}

	existed, attached := bridgePresence(attachments)
	removeFirst, create := ensurePlan(existed, attached, force)

	if removeFirst {
		if err := b.Remove(ctx, runner); err != nil {
			return "", err
		}
	}

	if err := b.ensureLink(ctx, runner, create); err != nil {
		return "", err
	}

	state := BridgeStatePresent
	if !existed {
		state = BridgeStateCreated
	}

	state, err = b.ensureAddress(ctx, runner, state)
	if err != nil {
		return "", err
	}

	if err := b.ensureNAT(ctx, runner); err != nil {
		return "", err
	}

	return state, nil
}

func bridgePresence(attachments BridgeAttachments) (existed, attached bool) {
	attached = !attachments.IsEmpty()

	return attachments.DirectoryExists || attached, attached
}

func ensurePlan(existed, attached, force bool) (removeFirst, create bool) {
	recreate := force && !attached

	return existed && recreate, !existed || recreate
}

func (b Bridge) ensureLink(ctx context.Context, runner Runner, create bool) error {
	if create {
		if err := runProgram(ctx, runner, IPProgram, b.spec.LinkAddArgs()); err != nil {
			return err
		}
	}

	return runProgram(ctx, runner, IPProgram, b.spec.LinkUpArgs())
}

func (b Bridge) ensureAddress(
	ctx context.Context,
	runner Runner,
	state BridgeState,
) (BridgeState, error) {
	err := runProgram(ctx, runner, IPProgram, b.spec.AddrAddArgs())
	if err != nil {
		if addressAlreadyAssigned(err) {
			return state, b.verifyAddress(ctx, runner)
		}

		return state, err
	}

	if state == BridgeStatePresent {
		return BridgeStateReconciled, nil
	}

	return state, nil
}

func (b Bridge) verifyAddress(ctx context.Context, runner Runner) error {
	listing, err := execute(ctx, runner, Command{Program: IPProgram, Args: b.spec.AddrShowArgs()})
	if err != nil {
		return err
	}

	for line := range strings.SplitSeq(listing, "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[2] == "inet" && fields[3] == b.spec.GatewayCIDR() {
			return nil
		}
	}

	return fmt.Errorf("bridge %s does not have address %s", b.spec.Name, b.spec.GatewayCIDR())
}

func (b Bridge) ensureNAT(ctx context.Context, runner Runner) error {
	if !b.spec.NATEnabled() {
		return nil
	}

	wan, err := b.wanInterface(ctx, runner)
	if err != nil {
		return err
	}

	listing, err := execute(ctx, runner, Command{Program: NFTProgram, Args: b.spec.NATListArgs()})
	if err != nil {
		if !strings.Contains(err.Error(), missingNFTTable) || errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect NAT table: %w", err)
		}

		if err := runProgram(ctx, runner, NFTProgram, b.spec.NATTableArgs()); err != nil {
			return err
		}
	} else if b.spec.hasNATRule(listing, wan) {
		return nil
	}

	return runProgram(ctx, runner, NFTProgram, b.spec.NATRuleArgs(wan))
}

func (b Bridge) wanInterface(ctx context.Context, runner Runner) (string, error) {
	if b.spec.WANInterface != "" {
		return b.spec.WANInterface, nil
	}

	return DiscoverWAN(ctx, runner)
}

func (b Bridge) natTableExists(ctx context.Context, runner Runner) bool {
	_, err := execute(ctx, runner, Command{Program: NFTProgram, Args: b.spec.NATListArgs()})

	return err == nil
}

// Remove deletes the NAT table and the bridge link, tolerating states that are
// already absent.
func (b Bridge) Remove(ctx context.Context, runner Runner) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	if err := b.removeNAT(ctx, runner); err != nil {
		return err
	}

	return b.removeLink(ctx, runner)
}

func (b Bridge) removeNAT(ctx context.Context, runner Runner) error {
	if !b.spec.NATEnabled() {
		return nil
	}

	err := runProgram(ctx, runner, NFTProgram, b.spec.NATDeleteArgs())
	if err == nil || tableAlreadyAbsent(err.Error()) {
		return nil
	}

	return err
}

func (b Bridge) removeLink(ctx context.Context, runner Runner) error {
	err := runProgram(ctx, runner, IPProgram, b.spec.LinkDeleteArgs())
	if err == nil || deviceMissing(err.Error()) {
		return nil
	}

	return err
}

// Status inspects the bridge without changing it.
func (b Bridge) Status(ctx context.Context, runner Runner) (BridgeStatus, error) {
	if err := ctx.Err(); err != nil {
		return BridgeStatus{}, err
	}

	attachments, err := b.Attachments(ctx, runner)
	if err != nil {
		return BridgeStatus{}, err
	}

	nat := b.spec.NATEnabled() && b.natTableExists(ctx, runner)
	if err := ctx.Err(); err != nil {
		return BridgeStatus{}, err
	}

	return BridgeStatus{
		Bridge:  b.spec.Name,
		Present: attachments.DirectoryExists || !attachments.IsEmpty(),
		Gateway: b.spec.GatewayCIDR(),
		Members: attachments.Members,
		NAT:     nat,
	}, nil
}

// RequireDetachable refuses to tear down a bridge with attached interfaces.
func RequireDetachable(attachments BridgeAttachments) error {
	if attachments.IsEmpty() {
		return nil
	}

	return fmt.Errorf(
		"bridge %s still has %d attached interface(s): %s; stop the workload VMs or pass --force",
		attachments.Bridge,
		len(attachments.Members),
		strings.Join(attachments.Members, ", "),
	)
}

func addressAlreadyAssigned(err error) bool {
	return strings.Contains(err.Error(), "File exists") || strings.Contains(err.Error(), "Address already assigned")
}

func deviceMissing(message string) bool {
	return strings.Contains(message, "Device does not exist") ||
		strings.Contains(message, "Cannot find device")
}

func tableAlreadyAbsent(message string) bool {
	return strings.Contains(message, missingNFTTable) ||
		strings.Contains(message, "Operation not permitted")
}

func sortedUnique(values []string) []string {
	members := make([]string, len(values))
	copy(members, values)
	slices.Sort(members)

	return slices.Compact(members)
}
