package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"path/filepath"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	agentv1 "github.com/moeryomenko/cluster-api-hypervisor/api/agent/v1"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

const (
	HostAgentProtocol   uint32 = 1
	K8netdProtocol      uint32 = 1
	HostAgentServerName        = "hypervisor-agent"
	ManagerIdentity            = "spiffe://k8labs/provider/manager"
	HostAgentNodeID            = "k8labs-host"
)

// Health calls the typed CAPH Health RPC against one numeric address.
// It enforces its own deadline, never uses a proxy, and accepts only the
// expected manager certificate and server identity. It makes no other RPC.
func Health(ctx context.Context, address string, config *tls.Config) (*agentv1.Capabilities, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	conn, err := dialHostAgent(address, config)
	if err != nil {
		return nil, err
	}

	defer func() { _ = conn.Close() }()

	result, err := agentv1.NewHostAgentClient(conn).Health(ctx, &agentv1.HealthRequest{ProtocolMajor: HostAgentProtocol})
	if err != nil {
		return nil, fmt.Errorf("HostAgent health RPC: %w", err)
	}

	if err := ValidateCapabilities(result); err != nil {
		return nil, err
	}

	return result, nil
}

// dialHostAgent pins the transport to a numeric endpoint and verified mTLS.
func dialHostAgent(address string, config *tls.Config) (*grpc.ClientConn, error) {
	endpoint, err := netip.ParseAddrPort(address)
	if err != nil || !endpoint.Addr().IsValid() || endpoint.Addr().IsUnspecified() || endpoint.Addr().Zone() != "" ||
		endpoint.Port() == 0 {
		return nil, errors.New("numeric HostAgent IP and port required")
	}

	if err := validateHealthTLS(config); err != nil {
		return nil, err
	}

	target := endpoint.String()

	conn, err := grpc.NewClient(
		"passthrough:///"+target,
		grpc.WithTransportCredentials(credentials.NewTLS(config.Clone())),
		grpc.WithNoProxy(),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", target)
		}),
	)
	if err != nil {
		return nil, fmt.Errorf("HostAgent transport: %w", err)
	}

	return conn, nil
}

func validateHealthTLS(config *tls.Config) error {
	if config == nil || config.InsecureSkipVerify || config.ServerName != HostAgentServerName || config.RootCAs == nil ||
		len(config.Certificates) != 1 ||
		len(config.Certificates[0].Certificate) == 0 {
		return errors.New("unverified HostAgent TLS configuration")
	}

	return validateManagerCertificate(config.Certificates[0].Certificate[0])
}

func validateManagerCertificate(der []byte) error {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return errors.New("invalid HostAgent client certificate")
	}

	manager := false

	for _, uri := range cert.URIs {
		if uri.String() == ManagerIdentity {
			manager = true
		}
	}

	if !manager {
		return errors.New("HostAgent client certificate lacks manager identity")
	}

	return nil
}

// ValidateCapabilities rejects incomplete or incompatible health responses.
func ValidateCapabilities(c *agentv1.Capabilities) error {
	if c == nil || c.GetProtocolMajor() != HostAgentProtocol {
		return errors.New("HostAgent protocol incompatible")
	}

	if c.GetNodeId() != HostAgentNodeID {
		return errors.New("HostAgent node identity mismatch")
	}

	if err := validateHypervisorPath(c.GetCloudHypervisor()); err != nil {
		return err
	}

	if c.GetK8NetdProtocolMajor() != K8netdProtocol {
		return errors.New("k8netd protocol incompatible")
	}

	if !c.GetCanUseKvm() || !c.GetCanUseUserDbus() {
		return errors.New("KVM or user D-Bus unavailable")
	}

	return nil
}

func validateHypervisorPath(path string) error {
	if strings.TrimSpace(path) == "" || !utf8.ValidString(path) || !filepath.IsAbs(path) || filepath.Clean(path) != path ||
		strings.IndexFunc(path, unicode.IsControl) >= 0 {
		return errors.New("invalid Cloud Hypervisor path")
	}

	return nil
}
