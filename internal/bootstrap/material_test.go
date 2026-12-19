package bootstrap

import (
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/moeryomenko/k8labs/internal/agent"
)

func credentialsFixture(t *testing.T) Material {
	t.Helper()

	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		NotBefore:             now.Add(-time.Minute),
		NotAfter:              now.Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	der, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, pub, key)
	if err != nil {
		t.Fatal(err)
	}

	ca, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}

	clientPub, clientKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	uri, err := url.Parse(agent.ManagerIdentity)
	if err != nil {
		t.Fatal(err)
	}

	cert := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(time.Hour),
		URIs:         []*url.URL{uri},
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}

	client, err := x509.CreateCertificate(rand.Reader, cert, ca, clientPub, key)
	if err != nil {
		t.Fatal(err)
	}

	private, err := x509.MarshalPKCS8PrivateKey(clientKey)
	if err != nil {
		t.Fatal(err)
	}

	return Material{
		Address:         "10.89.0.2",
		ServerName:      agent.HostAgentServerName,
		ManagerIdentity: agent.ManagerIdentity,
		CA:              pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		ManagerCert:     pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: client}),
		ManagerKey:      pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private}),
		SSHPublicKey:    []byte("ssh-ed25519 fixture"),
	}
}

func TestCredentialsAndCoreComponents(t *testing.T) {
	m := credentialsFixture(t)

	objects, err := Credentials(m)
	if err != nil || len(objects) != 4 {
		t.Fatalf("objects=%d err=%v", len(objects), err)
	}

	if !strings.Contains(string(objects[1]), "k8labs-manager-agent-client") {
		t.Fatal("TLS secret missing")
	}

	m.ManagerIdentity = "wrong"
	if _, err = Credentials(m); err == nil {
		t.Fatal("accepted foreign identity")
	}

	out, err := CoreComponents([]byte("x: ${FOO:=bar}\nargs: ClusterTopology=false\n"))
	if err != nil || !strings.Contains(string(out), "ClusterTopology=true") || !strings.Contains(string(out), "x: bar") {
		t.Fatalf("output %q %v", out, err)
	}

	if _, err = CoreComponents([]byte("ClusterTopology=false ClusterTopology=false")); err == nil {
		t.Fatal("accepted duplicate topology flags")
	}
}
