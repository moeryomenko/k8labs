package create

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

const (
	// KindPKIFile is the Kind control-plane PKI archive name.
	KindPKIFile = "kind-pki.tar"
	// KindPKICompression records that the archive is a plain tar stream.
	KindPKICompression = "none"
	// NodeKubernetesDir is the control-plane state directory under node root.
	NodeKubernetesDir = "etc/kubernetes"
	// NodeKubeletPKIDir is the kubelet credential directory under node root.
	NodeKubeletPKIDir = "var/lib/kubelet/pki"
	// NodeCA is the cluster CA path inside the node.
	NodeCA = "/etc/kubernetes/pki/ca.crt"
	// NodeEtcdCA is the etcd CA path inside the node.
	NodeEtcdCA = "/etc/kubernetes/pki/etcd/ca.crt"
	// NodeArchivePath is where the node writes the tar stream during capture.
	NodeArchivePath = "/tmp/k8labs-kind-pki.tar"
	// NodeDecodedPath is where the archive is staged inside the node.
	NodeDecodedPath = "/tmp/k8labs-kind-pki.tar"
	// NodeInstallStaging is the temporary extraction directory inside the node.
	NodeInstallStaging = "/tmp/k8labs-kind-pki"
	// NodeKubeadmConfig is the kubeadm configuration Kind generated.
	NodeKubeadmConfig = "/kind/kubeadm.conf"
	// NodeSuperAdminConf is the cluster-admin kubeconfig inside the node.
	NodeSuperAdminConf = "/etc/kubernetes/super-admin.conf"
	// NodeKubeletConf is the kubelet kubeconfig inside the node.
	NodeKubeletConf = "/etc/kubernetes/kubelet.conf"
	// NodeKubeletPKI is the kubelet PKI directory inside the node.
	NodeKubeletPKI = "/var/lib/kubelet/pki"
)

// ArchivedPaths returns the node-relative directories the PKI archive carries.
func ArchivedPaths() []string {
	return []string{NodeKubernetesDir, NodeKubeletPKIDir}
}

// KindPKIRestore describes the address values needed to repoint a restore.
type KindPKIRestore struct {
	NodeIP     string
	ArchivedIP string
	Node       string
}

// KindPKIArchive is the archive record stored in metadata.json.
type KindPKIArchive struct {
	File        string   `json:"file"`
	NodeIP      string   `json:"node_ip"`
	Paths       []string `json:"paths"`
	Size        uint64   `json:"size"`
	SHA256      string   `json:"sha256"`
	Compression string   `json:"compression"`
}

// Validate checks the archive manifest fields required by snapshot metadata.
func (a KindPKIArchive) Validate() error {
	if a.File == "" {
		return errors.New("kind_pki.file must not be empty")
	}

	if !validSHA256(a.SHA256) {
		return fmt.Errorf("%s has a malformed SHA-256", a.File)
	}

	if len(a.Paths) == 0 {
		return errors.New("kind_pki.paths must list the archived directories")
	}

	return nil
}

// CaptureArchiveSpec writes one tar stream into archive inside node.
func CaptureArchiveSpec(podman, node, archive string) CommandSpec {
	script := fmt.Sprintf("tar -C / -cf %s %s", archive, strings.Join(ArchivedPaths(), " "))

	return NodeShellSpec(node, podman, script)
}

// CopyOutArchiveSpec copies the node archive out to destination.
func CopyOutArchiveSpec(podman, node, archive, destination string) CommandSpec {
	return CopyOutSpec(node, podman, archive, destination)
}

// InstallArchiveScript returns the node-side script that installs the archive.
func InstallArchiveScript() string {
	return "set -e; rm -rf " + NodeInstallStaging + "; mkdir -p " + NodeInstallStaging + "; " +
		"tar -xf " + NodeDecodedPath + " -C " + NodeInstallStaging + "; " +
		"test -f " + NodeInstallStaging + "/" + NodeKubernetesDir + "/pki/ca.crt; " +
		"test -f " + NodeInstallStaging + "/" + NodeKubernetesDir + "/manifests/etcd.yaml; " +
		"mkdir -p /" + NodeKubernetesDir + "; " +
		"(cd " + NodeInstallStaging + "/" + NodeKubernetesDir + " && tar -cf - .) | " +
		"(cd /" + NodeKubernetesDir + " && tar --extract --file=- -C .); " +
		"if [ -d " + NodeInstallStaging + "/" + NodeKubeletPKIDir + " ]; then " +
		"mkdir -p /" + NodeKubeletPKIDir + "; " +
		"(cd " + NodeInstallStaging + "/" + NodeKubeletPKIDir + " && tar -cf - .) | " +
		"(cd /" + NodeKubeletPKIDir + " && tar --extract --file=- -C .); " +
		"fi; rm -rf " + NodeInstallStaging
}

func repinPaths() []string {
	return []string{
		"/etc/kubernetes/manifests/etcd.yaml",
		"/etc/kubernetes/manifests/kube-apiserver.yaml",
		"/etc/kubernetes/manifests/kube-controller-manager.yaml",
		"/etc/kubernetes/manifests/kube-scheduler.yaml",
		"/etc/kubernetes/admin.conf",
		"/etc/kubernetes/super-admin.conf",
		"/etc/kubernetes/controller-manager.conf",
		"/etc/kubernetes/scheduler.conf",
		"/etc/kubernetes/kubelet.conf",
	}
}

// RepinScript rewrites the archived node address to address.
func RepinScript(archivedIP, address string) string {
	sed := fmt.Sprintf(
		"sed -i 's/%s/%s/g' %s",
		ShellQuote(archivedIP),
		ShellQuote(address),
		strings.Join(repinPaths(), " "),
	)

	return fmt.Sprintf("set -e; %s; %s; %s", sed, ServingCertScript(address), EndpointPatchScript(address))
}

// ServingCertScript reissues the API server leaf from the restored CA.
func ServingCertScript(address string) string {
	const (
		certificate = "/etc/kubernetes/pki/apiserver.crt"
		key         = "/etc/kubernetes/pki/apiserver.key"
	)

	return "set -e; if ! openssl x509 -in " + certificate + " -noout -checkip " +
		ShellQuote(address) + " | grep -q 'does match certificate'; then " +
		"rm -f " + certificate + " " + key + "; kubeadm init phase certs apiserver --config " +
		NodeKubeadmConfig + "; fi; openssl x509 -in " + certificate + " -noout -checkip " +
		ShellQuote(address) + " | grep -q 'does match certificate'"
}

// EndpointPatchScript repoints the in-cluster kubernetes Service endpoint.
func EndpointPatchScript(address string) string {
	subset := fmt.Sprintf(
		`{"addresses":[{"ip":%q}],"ports":[{"name":"https","port":6443,"protocol":"TCP"}]}`,
		address,
	)
	payload := fmt.Sprintf(`{"subsets":[%s]}`, subset)

	return fmt.Sprintf(
		"KUBECONFIG=%s kubectl --kubeconfig=%s -n default patch endpoints kubernetes          --type=merge -p %s 2>&1 | tail -1",
		NodeSuperAdminConf,
		NodeSuperAdminConf,
		ShellQuote(payload),
	)
}

// KubeletCredentialScript reissues the kubelet client credential from the archived CA.
func KubeletCredentialScript() string {
	return "set -e; rm -f " + NodeKubeletConf + " " + NodeKubeletPKI + "/kubelet-client-*; " +
		"KUBECONFIG=" + NodeSuperAdminConf +
		" kubeadm init phase kubeconfig kubelet --config " + NodeKubeadmConfig + " 2>&1 | tail -1"
}

// StopControlPlaneScript stops kubelet and every control-plane process.
func StopControlPlaneScript() string {
	return "set -e; systemctl stop kubelet || true; " +
		"pkill -9 -x etcd || true; pkill -9 -x kube-apiserver || true; " +
		"pkill -9 -x kube-controller || true; pkill -9 -x kube-scheduler || true; " +
		"sleep 2"
}

// StartControlPlaneScript starts kubelet, which starts the static pods.
func StartControlPlaneScript() string {
	return "systemctl start kubelet"
}

// APIReadyScript probes the restored apiserver through the node super-admin credential.
func APIReadyScript() string {
	return fmt.Sprintf(
		"KUBECONFIG=%s kubectl --kubeconfig=%s get --raw /healthz",
		NodeSuperAdminConf,
		NodeSuperAdminConf,
	)
}

// ParseNodeIP reads the node IPv4 address from `ip -4 -o addr show`.
func ParseNodeIP(document string) (string, bool) {
	for line := range strings.SplitSeq(document, "\n") {
		fields := strings.FieldsSeq(line)

		for field := range fields {
			if !strings.Contains(field, "/") {
				continue
			}

			address, _, _ := strings.Cut(field, "/")
			if validIPv4(address) {
				return address, true
			}

			break
		}
	}

	return "", false
}

// ParseArchivedIP reads the apiserver advertise address from a manifest.
func ParseArchivedIP(document string) (string, bool) {
	for line := range strings.SplitSeq(document, "\n") {
		value, ok := cutExactPrefix(strings.TrimSpace(line), "- --advertise-address=")
		if !ok {
			continue
		}

		if validIPv4(value) {
			return value, true
		}
	}

	return "", false
}

func validIPv4(value string) bool {
	octets := strings.Split(value, ".")
	if len(octets) != 4 {
		return false
	}

	for _, octet := range octets {
		if octet == "" {
			return false
		}

		number, err := strconv.ParseUint(octet, 10, 8)
		if err != nil || number > 255 {
			return false
		}
	}

	return true
}

// CheckArchive refuses a missing or empty Kind PKI archive.
func CheckArchive(destination string) (uint64, error) {
	info, err := os.Stat(destination)
	if err != nil {
		return 0, fmt.Errorf("failed to read %s: %w", destination, err)
	}

	if info.Size() == 0 {
		return 0, fmt.Errorf(
			"the Kind PKI archive at %s is empty; `tar` inside the node wrote nothing",
			destination,
		)
	}

	if info.Size() < 0 {
		return 0, fmt.Errorf("invalid Kind PKI archive size at %s", destination)
	}

	return uint64(info.Size()), nil // #nosec G115 -- checked nonnegative above.
}
