package bootstrap

import (
	"crypto/x509"
	"encoding/json"
	"errors"
	"strings"

	"github.com/moeryomenko/k8labs/internal/agent"
	"github.com/moeryomenko/k8labs/internal/manifest"
)

// CoreComponents resolves only supported defaults and requires topology support.
func CoreComponents(raw []byte) ([]byte, error) {
	text := string(manifest.Normalize(raw))
	const old = "ClusterTopology=false"
	if strings.Count(text, old) != 1 {
		return nil, errors.New("expected one ClusterTopology setting")
	}
	return []byte(strings.Replace(text, old, "ClusterTopology=true", 1)), nil
}

type Material struct {
	Address, ServerName, ManagerIdentity      string
	CA, ManagerCert, ManagerKey, SSHPublicKey []byte
}

// Credentials validates the manager TLS identity before rendering namespace
// and Secret objects. Returned bytes contain a private key and must not be logged.
func Credentials(m Material) ([][]byte, error) {
	if _, err := safeAddress(m.Address); err != nil {
		return nil, err
	}
	if m.ServerName != agent.HostAgentServerName || m.ManagerIdentity != agent.ManagerIdentity {
		return nil, errors.New("unexpected HostAgent identity")
	}
	if len(m.SSHPublicKey) == 0 || len(m.SSHPublicKey) > 65536 {
		return nil, errors.New("invalid SSH public key")
	}
	for _, value := range [][]byte{m.CA, m.ManagerCert, m.ManagerKey} {
		if len(value) == 0 || len(value) > 65536 {
			return nil, errors.New("invalid TLS input")
		}
	}
	cfg, err := agent.ClientTLS(m.CA, m.ManagerCert, m.ManagerKey, m.ServerName)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(cfg.Certificates[0].Certificate[0])
	if err != nil {
		return nil, err
	}
	manager := false
	for _, u := range cert.URIs {
		if u.String() == agent.ManagerIdentity {
			manager = true
		}
	}
	if !manager {
		return nil, errors.New("manager certificate identity mismatch")
	}
	if _, err = cert.Verify(x509.VerifyOptions{Roots: cfg.RootCAs, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return nil, errors.New("manager certificate verification failed")
	}
	objects := []map[string]any{{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "hypervisor-system"}}, {"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "k8labs-manager-agent-client", "namespace": "hypervisor-system"}, "type": "kubernetes.io/tls", "data": map[string][]byte{"tls.crt": m.ManagerCert, "tls.key": m.ManagerKey}}, {"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "k8labs-host-agent-ca", "namespace": "hypervisor-system"}, "type": "Opaque", "data": map[string][]byte{"ca.crt": m.CA}}, {"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "k8labs-manager-ssh-public-key", "namespace": "hypervisor-system"}, "type": "Opaque", "data": map[string][]byte{"ssh-lab.pub": m.SSHPublicKey}}}
	result := make([][]byte, 0, len(objects))
	for _, obj := range objects {
		b, err := json.Marshal(obj)
		if err != nil {
			return nil, err
		}
		result = append(result, b)
	}
	return result, nil
}
