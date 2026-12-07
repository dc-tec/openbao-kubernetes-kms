package openbao

import (
	"context"
	"crypto/tls"
	"net"
	"time"
)

// ProbeTLS verifies the configured endpoint without sending an HTTP request.
func ProbeTLS(
	ctx context.Context, address string, cfg *tls.Config, timeout time.Duration,
) (tls.ConnectionState, error) {
	endpoint, err := parseAddress(address)
	if err != nil {
		return tls.ConnectionState{}, &Error{Class: ErrorClassInvalidRequest, Operation: "tls_handshake"}
	}
	port := endpoint.Port()
	if port == "" {
		port = "443"
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var dialer net.Dialer
	conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(endpoint.Hostname(), port))
	if err != nil {
		return tls.ConnectionState{}, &Error{Class: classifyTransportError(err), Operation: "tls_handshake"}
	}
	defer func() { _ = conn.Close() }()
	// Match the protocols offered by the OpenBao HTTP transport. TLS terminators can route by ALPN.
	probeConfig := cfg.Clone()
	probeConfig.NextProtos = []string{"h2", "http/1.1"}
	client := tls.Client(conn, probeConfig)
	if err := client.HandshakeContext(ctx); err != nil {
		return tls.ConnectionState{}, &Error{Class: classifyTransportError(err), Operation: "tls_handshake"}
	}
	return client.ConnectionState(), nil
}
