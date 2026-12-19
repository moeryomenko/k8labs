package agent

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
)

// ClientTLS binds the connection to the explicit server name and CA while
// presenting the supplied client certificate. It never uses system roots or
// disables certificate verification.
func ClientTLS(caPEM, certPEM, keyPEM []byte, serverName string) (*tls.Config, error) {
	if serverName == "" {
		return nil, errors.New("missing agent server identity")
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		return nil, errors.New("invalid agent CA")
	}

	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return nil, err
	}

	return &tls.Config{
		MinVersion:   tls.VersionTLS12,
		RootCAs:      pool,
		ServerName:   serverName,
		Certificates: []tls.Certificate{cert},
	}, nil
}

// DialTLS verifies both the selected endpoint and server certificate. A TLS
// handshake alone does not establish HostAgent protocol or workload readiness.
func DialTLS(ctx context.Context, address string, config *tls.Config) (*tls.Conn, error) {
	if config == nil || config.InsecureSkipVerify || config.ServerName == "" || config.RootCAs == nil ||
		len(config.Certificates) == 0 {
		return nil, errors.New("unverified agent TLS configuration")
	}

	raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}

	conn := tls.Client(raw, config.Clone())
	if err = conn.HandshakeContext(ctx); err != nil {
		_ = raw.Close()
		return nil, err
	}

	return conn, nil
}
