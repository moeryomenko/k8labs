package agent

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"testing"
	"time"
)

func TestMutualTLSRequiresExpectedIdentity(t *testing.T) {
	now := time.Now()

	caPub, caKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}

	caTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}

	caDER, err := x509.CreateCertificate(rand.Reader, caTemplate, caTemplate, caPub, caKey)
	if err != nil {
		t.Fatal(err)
	}

	ca, err := x509.ParseCertificate(caDER)
	if err != nil {
		t.Fatal(err)
	}

	caPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})
	makeLeaf := func(serial int64, name string, usage x509.ExtKeyUsage) ([]byte, []byte) {
		t.Helper()

		pub, key, e := ed25519.GenerateKey(rand.Reader)
		if e != nil {
			t.Fatal(e)
		}

		tpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			DNSNames:     []string{name},
			NotBefore:    now.Add(-time.Hour),
			NotAfter:     now.Add(time.Hour),
			ExtKeyUsage:  []x509.ExtKeyUsage{usage},
		}

		der, e := x509.CreateCertificate(rand.Reader, tpl, ca, pub, caKey)
		if e != nil {
			t.Fatal(e)
		}

		pk, e := x509.MarshalPKCS8PrivateKey(key)
		if e != nil {
			t.Fatal(e)
		}

		return pem.EncodeToMemory(
				&pem.Block{Type: "CERTIFICATE", Bytes: der},
			), pem.EncodeToMemory(
				&pem.Block{Type: "PRIVATE KEY", Bytes: pk},
			)
	}
	serverCert, serverKey := makeLeaf(2, "agent.example", x509.ExtKeyUsageServerAuth)
	clientCert, clientKey := makeLeaf(3, "client", x509.ExtKeyUsageClientAuth)

	pair, err := tls.X509KeyPair(serverCert, serverKey)
	if err != nil {
		t.Fatal(err)
	}

	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(caPEM)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}

	defer func() { _ = listener.Close() }()

	serverErr := make(chan error, 1)

	go func() {
		for attempt := range 2 {
			raw, e := listener.Accept()
			if e != nil {
				serverErr <- e
				return
			}

			c := tls.Server(
				raw,
				&tls.Config{
					Certificates: []tls.Certificate{pair},
					ClientAuth:   tls.RequireAndVerifyClientCert,
					ClientCAs:    roots,
					MinVersion:   tls.VersionTLS12,
				},
			)
			if err := c.SetDeadline(time.Now().Add(time.Second)); err != nil {
				serverErr <- err

				_ = c.Close()

				return
			}

			handshakeErr := c.Handshake()
			closeErr := c.Close()

			if attempt == 0 && handshakeErr != nil {
				serverErr <- fmt.Errorf("valid client handshake: %w", handshakeErr)
				return
			}

			if attempt == 1 && handshakeErr == nil {
				serverErr <- errors.New("handshake succeeded with wrong server name")
				return
			}

			if closeErr != nil {
				serverErr <- closeErr
				return
			}
		}

		serverErr <- nil
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cfg, err := ClientTLS(caPEM, clientCert, clientKey, "agent.example")
	if err != nil {
		t.Fatal(err)
	}

	conn, err := DialTLS(ctx, listener.Addr().String(), cfg)
	if err != nil {
		t.Fatal(err)
	}

	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}

	cfg.ServerName = "wrong.example"
	if _, err = DialTLS(ctx, listener.Addr().String(), cfg); err == nil {
		t.Fatal("wrong server identity accepted")
	}

	select {
	case err := <-serverErr:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("server did not finish TLS handshakes:", ctx.Err())
	}
}
