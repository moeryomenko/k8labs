package hostagent

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/netip"
	"net/url"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
)

// Certificates is an in-memory bundle. Key fields are sensitive and callers
// must not log them. Generation does not publish or rotate any files.
type Certificates struct{ CACert, CAKey, ServerCert, ServerKey, ManagerCert, ManagerKey []byte }

func certificateSerial() (*big.Int, error) {
	n, err := rand.Int(rand.Reader, new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 128), big.NewInt(1)))
	if err != nil {
		return nil, err
	}

	return n.Add(n, big.NewInt(1)), nil
}

func makeLeaf(template, ca *x509.Certificate, caKey *rsa.PrivateKey) (certPEM, keyPEM []byte, err error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, nil, err
	}

	template.SerialNumber, err = certificateSerial()
	if err != nil {
		return nil, nil, err
	}

	template.NotBefore, template.NotAfter = ca.NotBefore, ca.NotAfter
	template.KeyUsage = x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment

	der, err := x509.CreateCertificate(rand.Reader, template, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}

	return pem.EncodeToMemory(
			&pem.Block{Type: "CERTIFICATE", Bytes: der},
		), pem.EncodeToMemory(
			&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)},
		), nil
}

func certificateIP(address string, now time.Time) (netip.Addr, error) {
	ip, err := netip.ParseAddr(address)
	if err != nil || !ip.Is4() || ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() || now.IsZero() {
		return netip.Addr{}, errors.New("invalid HostAgent certificate address or time")
	}

	return ip, nil
}

// NewCertificates generates a CA and server and manager identities for an
// explicitly selected HostAgent address. Existing certificates must be handled
// by a separately fenced publication workflow.
func NewCertificates(address string, now time.Time) (Certificates, error) {
	ip, err := certificateIP(address, now)
	if err != nil {
		return Certificates{}, err
	}

	caKey, err := rsa.GenerateKey(rand.Reader, 4096)
	if err != nil {
		return Certificates{}, err
	}

	caSerial, err := certificateSerial()
	if err != nil {
		return Certificates{}, err
	}

	ca := &x509.Certificate{
		SerialNumber:          caSerial,
		Subject:               pkix.Name{CommonName: "k8labs-host-agent-ca"},
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.AddDate(1, 0, 0),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
	}

	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		return Certificates{}, err
	}

	server := &x509.Certificate{
		Subject:     pkix.Name{CommonName: agent.HostAgentServerName},
		DNSNames:    []string{agent.HostAgentServerName},
		IPAddresses: []net.IP{net.IP(ip.AsSlice())},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}

	serverCert, serverKey, err := makeLeaf(server, ca, caKey)
	if err != nil {
		return Certificates{}, err
	}

	identity, err := url.Parse(agent.ManagerIdentity)
	if err != nil {
		return Certificates{}, err
	}

	manager := &x509.Certificate{
		Subject:     pkix.Name{CommonName: "k8labs-provider-manager"},
		URIs:        []*url.URL{identity},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}

	managerCert, managerKey, err := makeLeaf(manager, ca, caKey)
	if err != nil {
		return Certificates{}, err
	}

	return Certificates{
		CACert:      pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		CAKey:       pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(caKey)}),
		ServerCert:  serverCert,
		ServerKey:   serverKey,
		ManagerCert: managerCert,
		ManagerKey:  managerKey,
	}, nil
}

// VerifyCertificates checks all identities and key pairs without changing
// existing state. A changed address or expired certificate is an error; a
// separate owned workflow must decide whether to rotate it.
func VerifyCertificates(bundle Certificates, address string, now time.Time) error {
	if _, err := certificateIP(address, now); err != nil {
		return err
	}

	caPair, err := tls.X509KeyPair(bundle.CACert, bundle.CAKey)
	if err != nil {
		return errors.New("invalid CA key pair")
	}

	ca, err := x509.ParseCertificate(caPair.Certificate[0])
	if err != nil || !ca.IsCA {
		return errors.New("invalid CA certificate")
	}

	roots := x509.NewCertPool()
	roots.AddCert(ca)

	serverPair, err := tls.X509KeyPair(bundle.ServerCert, bundle.ServerKey)
	if err != nil {
		return errors.New("invalid server key pair")
	}

	server, err := x509.ParseCertificate(serverPair.Certificate[0])
	if err != nil {
		return errors.New("invalid server certificate")
	}

	for _, name := range []string{address, agent.HostAgentServerName} {
		if _, err := server.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, DNSName: name}); err != nil {
			return errors.New("server identity or trust mismatch")
		}
	}

	return verifyManager(bundle.ManagerCert, bundle.ManagerKey, roots, now)
}

func verifyManager(certPEM, keyPEM []byte, roots *x509.CertPool, now time.Time) error {
	managerPair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return errors.New("invalid manager key pair")
	}

	manager, err := x509.ParseCertificate(managerPair.Certificate[0])
	if err != nil {
		return errors.New("invalid manager certificate")
	}

	if _, err := manager.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return errors.New("manager trust mismatch")
	}

	for _, uri := range manager.URIs {
		if uri.String() == agent.ManagerIdentity {
			return nil
		}
	}

	return errors.New("manager identity mismatch")
}

// RotateServer creates an in-memory server leaf for a changed address while
// preserving the CA and manager identity. Existing credentials must verify
// before rotation; publication remains the caller's fenced responsibility.
func RotateServer(bundle Certificates, address string, now time.Time) (Certificates, error) {
	ip, err := certificateIP(address, now)
	if err != nil {
		return Certificates{}, err
	}

	caPair, err := tls.X509KeyPair(bundle.CACert, bundle.CAKey)
	if err != nil {
		return Certificates{}, errors.New("invalid CA key pair")
	}

	return rotateServerCertificate(bundle, now, ip, caPair)
}

func rotateServerCertificate(
	bundle Certificates,
	now time.Time,
	ip netip.Addr,
	caPair tls.Certificate,
) (Certificates, error) {
	ca, err := x509.ParseCertificate(caPair.Certificate[0])
	if err != nil || !ca.IsCA {
		return Certificates{}, errors.New("invalid CA certificate")
	}

	key, ok := caPair.PrivateKey.(*rsa.PrivateKey)
	if !ok {
		return Certificates{}, errors.New("unsupported CA key")
	}

	roots := x509.NewCertPool()
	roots.AddCert(ca)

	if err := verifyManager(bundle.ManagerCert, bundle.ManagerKey, roots, now); err != nil {
		return Certificates{}, err
	}

	serverPair, err := tls.X509KeyPair(bundle.ServerCert, bundle.ServerKey)
	if err != nil {
		return Certificates{}, errors.New("invalid server key pair")
	}

	server, err := x509.ParseCertificate(serverPair.Certificate[0])
	if err != nil {
		return Certificates{}, errors.New("invalid server certificate")
	}

	if _, err := server.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, DNSName: agent.HostAgentServerName}); err != nil {
		return Certificates{}, errors.New("server trust mismatch")
	}

	template := &x509.Certificate{
		Subject:     pkix.Name{CommonName: agent.HostAgentServerName},
		DNSNames:    []string{agent.HostAgentServerName},
		IPAddresses: []net.IP{net.IP(ip.AsSlice())},
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	result := bundle

	result.ServerCert, result.ServerKey, err = makeLeaf(template, ca, key)
	if err != nil {
		return Certificates{}, err
	}

	return result, nil
}
