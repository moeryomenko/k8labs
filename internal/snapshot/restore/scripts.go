package restore

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/moeryomenko/k8labs/internal/snapshot/create"
)

const (
	// KindRecreateLimitation explains why a snapshot without the Kind PKI
	// archive cannot be restored into a recreated cluster.
	KindRecreateLimitation = "this snapshot does not carry kind-pki.tar, so a recreated Kind cluster cannot be made to serve it: the recreated node mints a new kubernetes PKI, and the CNI and controllers reject the restored API server's certificates (`x509: certificate signed by unknown authority`). The etcd keyspace itself restores (see docs/etcd-restore-procedure.md). Recreate the cluster fresh with `k8labs cluster up` and rebuild the index from capi-state.yaml, or take a new snapshot with this build, which records the PKI archive."

	// RestoreStagingDir is where the restored member is built inside the node.
	RestoreStagingDir = "/var/lib/etcd/k8labs-restore"
	// RestoreSnapshotPath is where the snapshot is copied inside the node.
	RestoreSnapshotPath = "/var/lib/etcd/k8labs-restore.db"
	// RestoreClusterToken names the single-member cluster etcdutl creates.
	RestoreClusterToken = "k8labs-etcd-snapshot-restore" // #nosec G101 -- public etcd cluster token, not a credential.
	// PreviousMember keeps the pre-restore member for manual rollback.
	PreviousMember = "/var/lib/etcd/member.previous"
	// KindRecreateArchivePath is where the PKI archive is copied before decode.
	KindRecreateArchivePath = "/tmp/k8labs-kind-pki.tar"
	// EtcdHealthScript probes the restarted etcd inside the etcd namespace.
	EtcdHealthScript = "nsenter -t $(pgrep -x etcd | head -1) -m -- /usr/local/bin/etcdctl --endpoints https://127.0.0.1:2379 --cacert /etc/kubernetes/pki/etcd/ca.crt --cert /etc/kubernetes/pki/etcd/server.crt --key /etc/kubernetes/pki/etcd/server.key endpoint health"
	// EtcdUTLImage is the image the recreate procedure uses for etcdutl.
	EtcdUTLImage = "registry.k8s.io/etcd:3.7.0-0@sha256:1f445fa5dd06b08f3c0cf9f46e2891e9bc66cbf7e0b9c66627c40658edf4bc98"

	// PostRestoreNote is an older operator note kept for compatibility.
	PostRestoreNote = "the keyspace is restored. Pods scheduled before the restore may still hold addresses from the old revision; restart them with `kubectl -n kube-system delete pod -l k8s-app=kindnet,k8s-app=kube-proxy` and delete the CoreDNS pods if a node reports NotReady."
	// PostRestoreEtcdNote is the operator note for an in-place etcd restore.
	PostRestoreEtcdNote = "the keyspace is restored. Pods that were scheduled before the restore may still reference the old revision; if a node reports NotReady, restart its networking pods with `kubectl -n kube-system delete pod -l k8s-app=kindnet,k8s-app=kube-proxy` and delete the CoreDNS pods."
	// PostRestoreKindRecreateNote is the operator note for a recreated cluster.
	PostRestoreKindRecreateNote = "the keyspace and the Kind control-plane PKI are restored; the node keeps reporting the address it adopted when Kind created it. The CoreDNS and local-path pods created by `kind create` before the restore were scheduled against the recreated cluster's revision and may sit in ContainerCreating; delete them so the scheduler recreates them from the restored keyspace."
	// RecreatePostSteps summarises the steps a kind-recreate restore runs.
	RecreatePostSteps = "1. stop kubelet and every control-plane process; 2. install the archived /etc/kubernetes and /var/lib/kubelet/pki; 3. re-point the archived address at the recreated node's address; 4. issue the kubelet a client credential from the archived CA; 5. restore the etcd member on the recreated node's address and install it; 6. start kubelet and wait for the apiserver inside the node."

	// KindKubeconfigFile is the kubeconfig written beside a restored snapshot.
	KindKubeconfigFile = "kubeconfig"
	// APIPollInterval is the pause between apiserver readiness probes.
	APIPollInterval uint64 = 5
	// ContainerDataDir is the host etcd directory mounted in the etcd image.
	ContainerDataDir = "/var/lib/etcd"
)

// ControlPlaneManifests returns the static pod manifests restarted after the
// member swap.
func ControlPlaneManifests() []string {
	return []string{
		"kube-apiserver.yaml",
		"kube-controller-manager.yaml",
		"kube-scheduler.yaml",
	}
}

// RestoreArguments returns the etcdutl snapshot restore argv for one snapshot.
func RestoreArguments(metadata create.Metadata, snapshotPath string) []string {
	return RestoreArgumentsFor(metadata, snapshotPath, InitialPeerURL(metadata))
}

// RestoreArgumentsFor returns the etcdutl snapshot restore argv with an
// explicit peer URL.
func RestoreArgumentsFor(metadata create.Metadata, snapshotPath, peerURL string) []string {
	return []string{
		"etcdutl",
		"snapshot",
		"restore",
		snapshotPath,
		"--data-dir",
		RestoreStagingDir,
		"--name",
		metadata.Etcd.Member,
		"--initial-cluster",
		metadata.Etcd.Member + "=" + peerURL,
		"--initial-advertise-peer-urls",
		peerURL,
		"--initial-cluster-token",
		RestoreClusterToken,
	}
}

// InitialPeerURL returns the recorded peer URL when it is an https URL, or the
// loopback fallback otherwise.
func InitialPeerURL(metadata create.Metadata) string {
	peerURL := metadata.Etcd.PeerURL
	if strings.HasPrefix(peerURL, "https://") && strings.Contains(peerURL, ":") {
		return peerURL
	}

	return "https://127.0.0.1:2380"
}

// RecreatedPeerURL returns the peer URL for a recreated node at nodeIP.
func RecreatedPeerURL(nodeIP string) string {
	return "https://" + nodeIP + ":2380"
}

// RestoreScript returns the node-side script that rebuilds the member from the
// copied snapshot.
func RestoreScript(etcdPID uint32, arguments []string) string {
	var builder strings.Builder
	builder.WriteString("set -e; rm -rf ")
	builder.WriteString(RestoreStagingDir)
	builder.WriteString("; mkdir -p ")
	builder.WriteString(RestoreStagingDir)
	builder.WriteString("; nsenter -t ")
	builder.WriteString(strconv.FormatUint(uint64(etcdPID), 10))
	builder.WriteString(" -m -- ")
	builder.WriteString(create.EtcdUTLPath(etcdPID))

	for index, argument := range arguments {
		if index == 0 {
			continue
		}

		builder.WriteByte(' ')
		builder.WriteString(create.ShellQuote(argument))
	}

	builder.WriteString("; test -f ")
	builder.WriteString(RestoreStagingDir)
	builder.WriteString("/member/snap/db")

	return builder.String()
}

// SwapMemberScript returns the node-side script that swaps the restored member
// into the live data directory.
func SwapMemberScript(stagingDir string) string {
	return fmt.Sprintf(
		"set -e; pkill -9 -x etcd || true; sleep 2; rm -rf %[1]s && mv /var/lib/etcd/member %[1]s; "+
			"cp -a %[2]s/member /var/lib/etcd/member; "+
			"chmod 700 /var/lib/etcd/member /var/lib/etcd/member/snap /var/lib/etcd/member/wal; "+
			"nsenter -t $(pgrep -x etcd | head -1) -m -- "+
			"/usr/local/bin/etcdctl --endpoints https://127.0.0.1:2379 "+
			"--cacert /etc/kubernetes/pki/etcd/ca.crt "+
			"--cert /etc/kubernetes/pki/etcd/server.crt "+
			"--key /etc/kubernetes/pki/etcd/server.key "+
			"endpoint health",
		PreviousMember,
		stagingDir,
	)
}

// RestartPodScript returns the script that moves manifest out of and back into
// the static pod directory.
func RestartPodScript(manifest string) string {
	return fmt.Sprintf(
		"set -e; cp -a /etc/kubernetes/manifests/%[1]s /tmp/%[1]s.k8labs; "+
			"sleep 1; rm -f /etc/kubernetes/manifests/%[1]s; "+
			"mv /tmp/%[1]s.k8labs /etc/kubernetes/manifests/%[1]s",
		manifest,
	)
}

// InstallMemberScript returns the script that copies the restored member into
// an emptied data directory.
func InstallMemberScript(stagingDir string) string {
	return fmt.Sprintf(
		"set -e; rm -rf /var/lib/etcd/member; "+
			"cp -a %s/member /var/lib/etcd/member; "+
			"chmod 700 /var/lib/etcd/member /var/lib/etcd/member/snap /var/lib/etcd/member/wal",
		stagingDir,
	)
}

// KubeconfigScript returns the node-side script that prints the super-admin
// kubeconfig.
func KubeconfigScript() string {
	return "cat " + create.NodeSuperAdminConf
}

// RepointKubeconfig rewrites every server line of document to address.
func RepointKubeconfig(document, address string) string {
	endpoint := "https://" + address + ":6443"
	lines := rustLines(document)

	for index, line := range lines {
		if strings.HasPrefix(strings.TrimLeftFunc(line, unicode.IsSpace), "server:") {
			lines[index] = "    server: " + endpoint
		}
	}

	return strings.Join(lines, "\n") + "\n"
}

func rustLines(document string) []string {
	if document == "" {
		return nil
	}

	lines := strings.Split(document, "\n")
	if strings.HasSuffix(document, "\n") {
		lines = lines[:len(lines)-1]
	}

	for index := range lines {
		lines[index] = strings.TrimSuffix(lines[index], "\r")
	}

	return lines
}

// APIWaitScript returns the node-side script that waits for /healthz.
func APIWaitScript(timeout, interval uint64) string {
	poll := interval
	if poll == 0 {
		poll = 1
	}

	return fmt.Sprintf(
		"i=0; while [ \"$i\" -lt %d ]; do "+
			"if out=$(%s 2>/dev/null); then printf '%%s\\n' \"$out\"; exit 0; fi; "+
			"i=$((i+1)); sleep %d; done; "+
			"echo 'the recreated apiserver did not answer /healthz in time' >&2; exit 1",
		timeout/poll,
		create.APIReadyScript(),
		interval,
	)
}

// RecreateRestoreSpec returns the podman run invocation that restores a
// snapshot into a host data directory.
func RecreateRestoreSpec(
	podman, snapshot, dataDir string,
	metadata create.Metadata,
	peerURL string,
) create.CommandSpec {
	arguments := []string{
		"run",
		"--rm",
		"-v",
		snapshot + ":/snapshot/etcd.db:ro",
		"-v",
		dataDir + ":" + ContainerDataDir,
		"--entrypoint",
		create.EtcdUTL,
		EtcdUTLImage,
	}

	restoreArguments := RestoreArgumentsFor(metadata, "/snapshot/etcd.db", peerURL)
	for index, argument := range restoreArguments {
		if index == 0 {
			continue
		}

		if argument == RestoreStagingDir {
			argument = ContainerDataDir
		}

		arguments = append(arguments, argument)
	}

	return create.CommandSpec{Program: podman, Args: arguments}
}

// RecreateKindConfig renders the Kind configuration used by a recreated
// restore.
func RecreateKindConfig(hostPath string) string {
	return "# Generated by k8labs snapshot restore --path kind-recreate.\n" +
		"# Recreate the cluster from this file only when the original kind.yaml is\n" +
		"# not available; the restore replaces the node's PKI afterwards either way.\n" +
		"kind: Cluster\n" +
		"apiVersion: kind.x-k8s.io/v1alpha4\n" +
		"name: k8labs-mgmt\n" +
		"nodes:\n" +
		"  - role: control-plane\n" +
		"    extraMounts:\n" +
		"      - hostPath: " + hostPath + "\n" +
		"        containerPath: /var/lib/k8labs\n" +
		"        propagation: None\n" +
		"        readOnly: false\n"
}
