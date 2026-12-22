package cluster

import (
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"github.com/moeryomenko/k8labs/internal/lockfile"
)

// Message the provider publishes when it cannot reach the agent's network
// controller.
const NetworkUnreachable = "connection refused"

// Substring of the event the provider publishes when the pinned image probes
// the workload apiserver on its own loopback.
const LoopbackSymptom = "PublishedPort"

// LoopbackScript is the protocol-relative path of the script that installs the
// loopback sidecar.
const LoopbackScript = "scripts/provider_loopback_forward.py"

// EventTimeoutSeconds is how long the event query waits for an apiserver
// response.
const EventTimeoutSeconds = 30

// NodeAdminKubeconfig is the admin kubeconfig inside the node used for the API
// probe.
const NodeAdminKubeconfig = "/etc/kubernetes/super-admin.conf"

// KnownAffectedProvider is the provider release the committed loopback
// workaround was written for.
const KnownAffectedProvider = "v0.3.17"

// APIProbeKind classifies what an apiserver probe observed.
type APIProbeKind string

const (
	// APIProbeReachable means the apiserver answered the host.
	APIProbeReachable APIProbeKind = "reachable"
	// APIProbeUnreachableButHealthy means the host could not reach the
	// apiserver and the node answered its own probe.
	APIProbeUnreachableButHealthy APIProbeKind = "unreachable-but-healthy"
	// APIProbeUnreachable means neither the host nor the node could get an
	// answer.
	APIProbeUnreachable APIProbeKind = "unreachable"
)

// APIProbe is the result of probing the management apiserver from the host and
// optionally from inside its node.
type APIProbe struct {
	// Kind classifies the probe result.
	Kind APIProbeKind
	// Server is the host server URL for APIProbeUnreachableButHealthy.
	Server string
	// Reason is the host failure line for APIProbeUnreachable.
	Reason string
}

// ClassifyFailure turns a failed host kubectl invocation into an APIProbe.
//
// The host is blamed for routing only when the node proves the cluster is
// healthy; otherwise the failure is reported as the cluster's own.
func ClassifyFailure(reason string, nodeHealthy bool, server string) APIProbe {
	if nodeHealthy {
		return APIProbe{Kind: APIProbeUnreachableButHealthy, Server: server}
	}

	return APIProbe{Kind: APIProbeUnreachable, Reason: reason}
}

// Reachable reports whether the management apiserver answered the host.
func (p APIProbe) Reachable() bool {
	return p.Kind == APIProbeReachable
}

// HostRoute reports whether the failure is the host's route rather than the
// cluster's.
func (p APIProbe) HostRoute() bool {
	return p.Kind == APIProbeUnreachableButHealthy
}

// Render returns the operator-facing lines for a probe failure.
func (p APIProbe) Render() []string {
	switch p.Kind {
	case APIProbeReachable:
		return nil
	case APIProbeUnreachableButHealthy:
		return []string{
			fmt.Sprintf(
				"the kind management plane is healthy inside its node, but this host cannot reach %s",
				p.Server,
			),
			"the host routes the Kind container network somewhere other than the published port; " +
				"check `ip route get <node address>` for a VPN or point-to-point interface that owns 10.89.0.0/24",
			"run the kubectl commands from inside the node for now: " +
				"podman exec <node> env KUBECONFIG=" + NodeAdminKubeconfig + " kubectl ...",
		}
	case APIProbeUnreachable:
		return []string{fmt.Sprintf(
			"the management apiserver did not answer from the host or from its node: %s",
			p.Reason,
		)}
	default:
		return nil
	}
}

// ClusterAPIDiagnosis is what the provider events say about a stalled
// bring-up.
type ClusterAPIDiagnosis struct {
	// NetworkUnreachable means a HypervisorControlPlane reported a network it
	// could not reach.
	NetworkUnreachable bool
	// KubeconfigMissing means the workload kubeconfig Secret was never
	// published.
	KubeconfigMissing bool
	// PortConflict means the HostAgent refused a port its owner still holds.
	PortConflict bool
	// Messages are the relevant event messages in input order.
	Messages []string
}

// Stalled reports whether anything is worth reporting.
func (d ClusterAPIDiagnosis) Stalled() bool {
	return d.NetworkUnreachable || d.KubeconfigMissing || d.PortConflict
}

// Render returns the lines cluster up adds to its error, in report order.
func (d ClusterAPIDiagnosis) Render(context string) []string {
	var lines []string

	if d.NetworkUnreachable {
		lines = append(lines,
			"the provider could not reach k8netd's control socket, so no control-plane VM was created: "+
				"run `k8labs network setup` and make sure k8netd.service is active for the user "+
				"that owns /run/user/<uid>/k8snet/control.sock",
		)
	}

	if d.PortConflict {
		lines = append(lines,
			"the HostAgent refused a port because its inventory still records another owner: "+
				"the record survives the object that created it, so a cluster deleted and re-created "+
				"under the same name is refused. Recreate with a fresh name "+
				"(`clusters.<name>.capi_name`) or clear the record from the HostAgent inventory",
		)
	}

	if d.KubeconfigMissing {
		lines = append(lines, fmt.Sprintf(
			"the provider did not publish the workload kubeconfig: a control-plane VM must start "+
				"and answer first. The pinned provider image also probes the workload apiserver on "+
				"its own loopback (%s); the committed workaround is `python3 %s --context %s`, "+
				"run once the control-plane VM has published its ports",
			LoopbackSymptom,
			LoopbackScript,
			context,
		))
	}

	for _, message := range d.Messages {
		lines = append(lines, "  "+message)
	}

	return lines
}

// ClassifyEvents classifies provider event lines for a stalled bring-up.
func ClassifyEvents(events string) ClusterAPIDiagnosis {
	var diagnosis ClusterAPIDiagnosis

	for line := range strings.SplitSeq(events, "\n") {
		flags := classifyEventLine(line)
		if !flags.relevant() {
			continue
		}

		if flags.network {
			diagnosis.NetworkUnreachable = true
		}

		if flags.kubeconfig {
			diagnosis.KubeconfigMissing = true
		}

		if flags.portConflict {
			diagnosis.PortConflict = true
		}

		diagnosis.Messages = append(diagnosis.Messages, strings.TrimSpace(line))
	}

	return diagnosis
}

type eventFlags struct {
	network      bool
	kubeconfig   bool
	portConflict bool
}

func (f eventFlags) relevant() bool {
	return f.network || f.kubeconfig || f.portConflict
}

func classifyEventLine(line string) eventFlags {
	return eventFlags{
		network:      strings.Contains(line, "ensure network") && strings.Contains(line, NetworkUnreachable),
		kubeconfig:   strings.Contains(line, "no control-plane machine with an internal IP"),
		portConflict: strings.Contains(line, "is owned by"),
	}
}

// EventsArgs renders the kubectl arguments that read provider events for
// namespace.
func EventsArgs(context, namespace string) []string {
	return []string{
		"--context", context,
		"-n", namespace,
		"get", "events",
		"--sort-by=.lastTimestamp",
	}
}

// EventsSpec renders the argv, program first, that reads provider events for
// namespace.
func EventsSpec(kubectl, context, namespace string) []string {
	args := EventsArgs(context, namespace)
	argv := make([]string, 0, len(args)+1)
	argv = append(argv, kubectl)

	return append(argv, args...)
}

// ProviderNeedsLoopbackWorkaround reports whether the pinned provider version
// is the release the committed loopback workaround applies to.
func ProviderNeedsLoopbackWorkaround(version string) bool {
	return version == KnownAffectedProvider
}

// ProviderLockNeedsLoopbackWorkaround extracts the provider version from lock
// bytes and reports whether the loopback workaround applies.
func ProviderLockNeedsLoopbackWorkaround(lock []byte) (bool, error) {
	canonical, err := lockfile.Canonical(lock)
	if err != nil {
		return false, fmt.Errorf("parse provider lock: %w", err)
	}

	var document struct {
		Provider *struct {
			Version *string `json:"version"`
		} `json:"cluster_api_hypervisor"`
	}

	if err := json.Unmarshal(canonical, &document); err != nil {
		return false, fmt.Errorf("decode provider lock: %w", err)
	}

	if document.Provider == nil || document.Provider.Version == nil {
		return false, errors.New("lock has no cluster_api_hypervisor.version")
	}

	return ProviderNeedsLoopbackWorkaround(*document.Provider.Version), nil
}

// LoopbackScriptPath returns the committed workaround script path under
// configDir.
func LoopbackScriptPath(configDir string) string {
	return filepath.Join(configDir, LoopbackScript)
}

// ScriptExists reports whether path is a regular file according to isFile.
//
// The predicate is injected so callers and tests can evaluate script presence
// without this package touching the filesystem.
func ScriptExists(path string, isFile func(string) bool) bool {
	return isFile != nil && isFile(path)
}
