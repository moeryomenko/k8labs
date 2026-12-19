package hostagent

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
)

func TestNewCertificatesMatchAgentIdentities(t *testing.T) {
	now := time.Now()

	bundle, err := NewCertificates(exampleHostIP, now)
	if err != nil {
		t.Fatal(err)
	}

	if err := VerifyCertificates(bundle, exampleHostIP, now); err != nil {
		t.Fatal(err)
	}

	if err := VerifyCertificates(bundle, "192.0.2.3", now); err == nil {
		t.Fatal("accepted old address")
	}

	rotated, err := RotateServer(bundle, "192.0.2.3", now)
	if err != nil {
		t.Fatal(err)
	}

	if !bytes.Equal(rotated.CACert, bundle.CACert) || !bytes.Equal(rotated.CAKey, bundle.CAKey) ||
		!bytes.Equal(rotated.ManagerCert, bundle.ManagerCert) ||
		!bytes.Equal(rotated.ManagerKey, bundle.ManagerKey) ||
		bytes.Equal(rotated.ServerCert, bundle.ServerCert) {
		t.Fatal("rotation changed the wrong identity")
	}

	if err := VerifyCertificates(rotated, "192.0.2.3", now); err != nil {
		t.Fatal(err)
	}

	if err := VerifyCertificates(rotated, exampleHostIP, now); err == nil {
		t.Fatal("rotated server retained old address")
	}

	incomplete := bundle

	incomplete.ManagerKey = nil
	if err := VerifyCertificates(incomplete, exampleHostIP, now); err == nil {
		t.Fatal("accepted incomplete key pair")
	}

	if err := VerifyCertificates(bundle, exampleHostIP, now.AddDate(2, 0, 0)); err == nil {
		t.Fatal("accepted expired credentials")
	}

	if _, err := tls.X509KeyPair(bundle.CACert, bundle.CAKey); err != nil {
		t.Fatalf("CA key pair does not match: %v", err)
	}

	ca, _ := pem.Decode(bundle.CACert)
	if ca == nil {
		t.Fatal("missing CA certificate")
	}

	cert, err := x509.ParseCertificate(ca.Bytes)
	if err != nil || !cert.IsCA {
		t.Fatalf("invalid CA: %v", err)
	}

	roots := x509.NewCertPool()
	roots.AddCert(cert)

	serverPair, err := tls.X509KeyPair(bundle.ServerCert, bundle.ServerKey)
	if err != nil {
		t.Fatal(err)
	}

	server, err := x509.ParseCertificate(serverPair.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{exampleHostIP, agent.HostAgentServerName} {
		if _, err := server.Verify(x509.VerifyOptions{Roots: roots, DNSName: name, CurrentTime: now}); err != nil {
			t.Fatalf("server identity %s: %v", name, err)
		}
	}

	if _, err := server.Verify(x509.VerifyOptions{Roots: roots, DNSName: "192.0.2.3", CurrentTime: now}); err == nil {
		t.Fatal("server accepted a different IP")
	}

	if _, err := agent.ClientTLS(bundle.CACert, bundle.ManagerCert, bundle.ManagerKey, agent.HostAgentServerName); err != nil {
		t.Fatal(err)
	}

	managerBlock, _ := pem.Decode(bundle.ManagerCert)

	manager, err := x509.ParseCertificate(managerBlock.Bytes)
	if err != nil || len(manager.URIs) != 1 || manager.URIs[0].String() != agent.ManagerIdentity {
		t.Fatalf("unexpected manager identity: %v", err)
	}

	if _, err := manager.Verify(x509.VerifyOptions{Roots: roots, CurrentTime: now, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		t.Fatal(err)
	}
}

func TestNewCertificatesRejectsInvalidInputs(t *testing.T) {
	for _, addr := range []string{"localhost", "127.0.0.1", "0.0.0.0", "::1", "224.0.0.1"} {
		if _, err := NewCertificates(addr, time.Now()); err == nil {
			t.Fatalf("accepted %s", addr)
		}
	}

	if _, err := NewCertificates(exampleHostIP, time.Time{}); err == nil {
		t.Fatal("accepted zero clock")
	}
}
