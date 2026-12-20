package cluster

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/moeryomenko/k8labs/internal/config"
)

const (
	// ManagementContextPrefix prefixes the management Kind context name.
	ManagementContextPrefix = "kind-"
	// WaitGrace is added to a tool wait timeout so the tool can report its own
	// deadline before the process is killed.
	WaitGrace      = 60 * time.Second
	kindGetCommand = "get"
	kindFlagName   = "--name"
	kindFlagCtx    = "--context"
)

// CommandSpec is one external program invocation without shell interpretation.
type CommandSpec struct {
	Program string
	Args    []string
}

// Argv returns the program followed by its arguments.
func (s CommandSpec) Argv() []string {
	argv := make([]string, 0, len(s.Args)+1)
	argv = append(argv, s.Program)
	argv = append(argv, s.Args...)

	return argv
}

// String renders the command for diagnostics.
func (s CommandSpec) String() string {
	return strings.Join(s.Argv(), " ")
}

// CommandOptions bounds one tool invocation.
type CommandOptions struct {
	Timeout time.Duration
}

// ExitError is a non-zero tool exit. Callers that probe optional state treat
// an exit failure as a negative observation rather than a broken runner.
type ExitError struct {
	Command string
	Code    int
	Output  string
}

func (e *ExitError) Error() string {
	return fmt.Sprintf("command %q failed with exit code %d: %s", e.Command, e.Code, e.Output)
}

// Runner executes the external tools the lifecycle drives.
type Runner interface {
	Run(ctx context.Context, spec CommandSpec, options CommandOptions) (string, error)
}

// Tools are the configured lifecycle binaries, identity and deadlines.
type Tools struct {
	Kind         string
	Kubectl      string
	Podman       string
	Tar          string
	Management   string
	Context      string
	Timeout      time.Duration
	KindReady    time.Duration
	CAPIReady    time.Duration
	ClusterReady time.Duration
	NodesReady   time.Duration
}

func secondsDuration(seconds uint64) time.Duration {
	value, err := time.ParseDuration(strconv.FormatUint(seconds, 10) + "s")
	if err != nil {
		return time.Duration(math.MaxInt64)
	}

	return value
}

// ToolsFromConfig adapts the legacy configuration defaults to lifecycle tools.
func ToolsFromConfig(c config.Config) Tools {
	management := c.Management.Name

	return Tools{
		Kind:         c.Global.Tools.Kind,
		Kubectl:      c.Global.Tools.Kubectl,
		Podman:       c.Global.Tools.Podman,
		Tar:          "tar",
		Management:   management,
		Context:      ManagementContextPrefix + management,
		Timeout:      secondsDuration(c.Global.Timeouts.Default),
		KindReady:    secondsDuration(c.Global.Timeouts.KindReady),
		CAPIReady:    secondsDuration(c.Global.Timeouts.CAPIReady),
		ClusterReady: secondsDuration(c.Global.Timeouts.ClusterReady),
		NodesReady:   secondsDuration(c.Global.Timeouts.NodesReady),
	}
}

func (t Tools) execOptions() CommandOptions {
	return CommandOptions{Timeout: t.Timeout}
}

func (t Tools) waitOptions(wait time.Duration) CommandOptions {
	return CommandOptions{Timeout: wait + WaitGrace}
}

// ConventionalNode returns the node name Kind conventionally assigns.
func (t Tools) ConventionalNode() string {
	return t.Management + "-control-plane"
}

// KindCreate is the input for a Kind cluster create.
type KindCreate struct {
	Name   string
	Config string
}

// CreateReport is the result of ensuring the Kind cluster exists.
type CreateReport struct {
	Reused bool
	Nodes  []string
}

// GetClustersSpec renders `kind get clusters`.
func GetClustersSpec(kind string) CommandSpec {
	return CommandSpec{Program: kind, Args: []string{kindGetCommand, "clusters"}}
}

// GetNodesSpec renders `kind get nodes --name <cluster>`.
func GetNodesSpec(kind, cluster string) CommandSpec {
	return CommandSpec{Program: kind, Args: []string{kindGetCommand, "nodes", kindFlagName, cluster}}
}

// CreateClusterSpec renders `kind create cluster --name <cluster> --config <config>`.
func CreateClusterSpec(kind string, create KindCreate) CommandSpec {
	return CommandSpec{
		Program: kind,
		Args:    []string{"create", "cluster", kindFlagName, create.Name, "--config", create.Config},
	}
}

// DeleteClusterSpec renders `kind delete cluster --name <cluster>`.
func DeleteClusterSpec(kind, cluster string) CommandSpec {
	return CommandSpec{Program: kind, Args: []string{"delete", "cluster", kindFlagName, cluster}}
}

// ExportKubeconfigSpec renders `kind export kubeconfig --name <cluster>`.
func ExportKubeconfigSpec(kind, cluster string) CommandSpec {
	return CommandSpec{Program: kind, Args: []string{"export", "kubeconfig", kindFlagName, cluster}}
}

// ClusterInfoSpec renders `kubectl --context <context> cluster-info`.
func ClusterInfoSpec(kubectl, contextName string) CommandSpec {
	return CommandSpec{Program: kubectl, Args: []string{kindFlagCtx, contextName, "cluster-info"}}
}

// ListingContains reports whether a line-oriented listing names cluster.
func ListingContains(listing, cluster string) bool {
	for line := range strings.SplitSeq(listing, "\n") {
		if strings.TrimSpace(line) == cluster {
			return true
		}
	}

	return false
}

func nonEmptyLines(listing string) []string {
	lines := make([]string, 0)

	for line := range strings.SplitSeq(listing, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			lines = append(lines, trimmed)
		}
	}

	return lines
}

// FirstNode returns the first node container in a `kind get nodes` listing.
func FirstNode(listing, cluster string) (string, error) {
	for line := range strings.SplitSeq(listing, "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return trimmed, nil
		}
	}

	return "", fmt.Errorf(
		"kind cluster %s reports no node containers; recreate it with `k8labs cluster up --force-fresh`",
		cluster,
	)
}

// CountNodes counts the node names in a `kind get nodes` listing.
func CountNodes(listing string) int {
	return len(nonEmptyLines(listing))
}

func isExitError(err error) bool {
	var exit *ExitError

	return errors.As(err, &exit)
}

// ClusterExists reports whether the configured Kind cluster exists. A provider
// error because nothing is configured answers false.
func ClusterExists(ctx context.Context, runner Runner, tools Tools) (bool, error) {
	if runner == nil {
		return false, errors.New("missing command runner")
	}

	listing, err := runner.Run(ctx, GetClustersSpec(tools.Kind), tools.execOptions())
	if err != nil {
		if isExitError(err) {
			return false, nil
		}

		return false, err
	}

	return ListingContains(listing, tools.Management), nil
}

// CreateKind ensures the Kind cluster exists and returns its node containers.
func CreateKind(
	ctx context.Context,
	runner Runner,
	tools Tools,
	create KindCreate,
) (CreateReport, error) {
	if runner == nil {
		return CreateReport{}, errors.New("missing command runner")
	}

	if strings.TrimSpace(tools.Management) == "" || create.Name != tools.Management {
		return CreateReport{}, errors.New("create name must match the configured Kind management cluster")
	}

	// A failed inventory cannot establish absence before a mutation.
	listing, err := runner.Run(ctx, GetClustersSpec(tools.Kind), tools.execOptions())
	if err != nil {
		return CreateReport{}, err
	}

	exists := ListingContains(listing, tools.Management)
	if !exists {
		options := CommandOptions{Timeout: tools.KindReady + WaitGrace}
		if _, err := runner.Run(ctx, CreateClusterSpec(tools.Kind, create), options); err != nil {
			return CreateReport{}, err
		}
	}

	listing, err = runner.Run(ctx, GetNodesSpec(tools.Kind, create.Name), tools.execOptions())
	if err != nil {
		return CreateReport{}, err
	}

	nodes := nonEmptyLines(listing)
	if len(nodes) == 0 {
		if _, err := FirstNode(listing, create.Name); err != nil {
			return CreateReport{}, err
		}
	}

	return CreateReport{Reused: exists, Nodes: nodes}, nil
}

// NodeName returns the management cluster's first node container.
func NodeName(ctx context.Context, runner Runner, tools Tools) (string, error) {
	if runner == nil {
		return "", errors.New("missing command runner")
	}

	listing, err := runner.Run(ctx, GetNodesSpec(tools.Kind, tools.Management), tools.execOptions())
	if err != nil {
		return "", err
	}

	return FirstNode(listing, tools.Management)
}

// ExportAndWait exports the Kind kubeconfig and waits for its node to be Ready.
func ExportAndWait(ctx context.Context, runner Runner, tools Tools) (string, error) {
	if runner == nil {
		return "", errors.New("missing command runner")
	}

	if _, err := runner.Run(
		ctx,
		ExportKubeconfigSpec(tools.Kind, tools.Management),
		tools.execOptions(),
	); err != nil {
		return "", err
	}

	timeout := fmt.Sprintf("%ds", int64(tools.KindReady/time.Second))
	wait := CommandSpec{
		Program: tools.Kubectl,
		Args: []string{
			kindFlagCtx, tools.Context,
			"wait",
			"--for=condition=Ready",
			"node",
			"--all",
			"--timeout", timeout,
		},
	}

	output, err := runner.Run(ctx, wait, tools.waitOptions(tools.KindReady))
	if err != nil {
		return "", fmt.Errorf(
			"the Kind node did not report Ready within %ds: %w",
			int64(tools.KindReady/time.Second),
			err,
		)
	}

	return strings.TrimSpace(output), nil
}

// APIReachable reports whether the management apiserver answers.
func APIReachable(ctx context.Context, runner Runner, tools Tools) (bool, error) {
	if runner == nil {
		return false, errors.New("missing command runner")
	}

	_, err := runner.Run(ctx, ClusterInfoSpec(tools.Kubectl, tools.Context), tools.execOptions())
	if err == nil {
		return true, nil
	}

	if isExitError(err) {
		return false, nil
	}

	return false, err
}

// DeleteCluster deletes the configured Kind management cluster.
func DeleteCluster(ctx context.Context, runner Runner, tools Tools) error {
	if runner == nil {
		return errors.New("missing command runner")
	}

	options := CommandOptions{Timeout: tools.KindReady + WaitGrace}

	_, err := runner.Run(ctx, DeleteClusterSpec(tools.Kind, tools.Management), options)

	return err
}

// PublishedAddress returns the first `podman port <node> 6443` output line.
func PublishedAddress(ctx context.Context, runner Runner, tools Tools, node string) (string, error) {
	if runner == nil {
		return "", errors.New("missing command runner")
	}

	output, err := runner.Run(
		ctx,
		CommandSpec{Program: tools.Podman, Args: []string{"port", node, "6443"}},
		tools.execOptions(),
	)
	if err != nil {
		return "", err
	}

	lines := nonEmptyLines(output)
	if len(lines) == 0 {
		return "", nil
	}

	return lines[0], nil
}

// ParsePublished converts a `podman port` line to an HTTPS server URL.
func ParsePublished(published string) (string, bool) {
	trimmed := strings.TrimSpace(published)
	if trimmed == "" {
		return "", false
	}

	index := strings.LastIndexByte(trimmed, ':')
	if index < 0 {
		return "", false
	}

	host := strings.TrimSuffix(strings.TrimPrefix(trimmed[:index], "["), "]")
	portText := trimmed[index+1:]

	var port uint64
	if _, err := fmt.Sscanf(portText, "%d", &port); err != nil || port > 65535 ||
		fmt.Sprintf("%d", port) != portText {
		return "", false
	}

	return "https://" + host + ":" + portText, true
}
