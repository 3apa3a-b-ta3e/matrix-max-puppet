// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	_ "embed"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// transport carries protocol frames. The web client uses a WebSocket, the
// mobile client a TLS stream; both exchange the same 10-byte-header frames.
type transport interface {
	// recv returns one frame's raw bytes (header+payload). isText is true for a
	// WebSocket text message (legacy JSON framing).
	recv(ctx context.Context) (data []byte, isText bool, err error)
	// send writes one already-encoded frame.
	send(ctx context.Context, data []byte, isText bool) error
	close() error
}

// --- WebSocket transport (web client) ---

type websocketTransport struct {
	conn *websocket.Conn
}

func dialWebSocket(ctx context.Context, cfg *Config, httpTransport http.RoundTripper) (*websocketTransport, error) {
	headers := http.Header{}
	headers.Set("Origin", cfg.Origin)
	headers.Set("User-Agent", cfg.UserAgent.HeaderUserAgent)
	dialCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(dialCtx, cfg.WebSocketURL, &websocket.DialOptions{
		HTTPHeader: headers,
		HTTPClient: &http.Client{Transport: httpTransport},
	})
	if err != nil {
		return nil, fmt.Errorf("failed to dial %s: %w", cfg.WebSocketURL, err)
	}
	conn.SetReadLimit(maxFrameSize)
	return &websocketTransport{conn: conn}, nil
}

func (t *websocketTransport) recv(ctx context.Context) ([]byte, bool, error) {
	msgType, data, err := t.conn.Read(ctx)
	return data, msgType == websocket.MessageText, err
}

func (t *websocketTransport) send(ctx context.Context, data []byte, isText bool) error {
	msgType := websocket.MessageBinary
	if isText {
		msgType = websocket.MessageText
	}
	return t.conn.Write(ctx, msgType, data)
}

func (t *websocketTransport) close() error {
	return t.conn.Close(websocket.StatusNormalClosure, "")
}

// --- TCP transport (mobile client) ---

// russianRootCA is the "Russian Trusted Root CA" certificate. The mobile MAX
// endpoint (api2.oneme.ru) presents a chain anchored to it, and it is not in
// the usual system trust stores, so it is bundled and trusted in addition to
// the system roots. It is a public government root certificate, not a secret.
//
//go:embed russian_trusted_root_ca.pem
var russianRootCA []byte

type tcpTransport struct {
	conn net.Conn
	br   *bufio.Reader
}

// maxRoots returns the system's root certificates and the Russian one. Only for MAX's own hosts.
func maxRoots() *x509.CertPool {
	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	roots.AppendCertsFromPEM(russianRootCA)
	return roots
}

// mediaTransport sends requests to MAX's own hosts with the Russian root certificate as well, which
// some of its file servers need (fd2.oneme.ru). All others, and a proxy, need an ordinary certificate.
type mediaTransport struct {
	max, others *http.Transport
}

func newMediaTransport(others *http.Transport, proxyURL *url.URL) *mediaTransport {
	t := &mediaTransport{max: others.Clone(), others: others}
	t.max.TLSClientConfig = &tls.Config{RootCAs: maxRoots(), MinVersion: tls.VersionTLS12}
	if others.TLSClientConfig != nil {
		t.max.TLSClientConfig.VerifyConnection = others.TLSClientConfig.VerifyConnection
	}
	if proxyURL != nil {
		// http.Transport would take the same root certificates for the connection to the proxy
		t.max.Proxy = nil
		t.max.DialContext = func(ctx context.Context, _, addr string) (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, dialTimeout)
			defer cancel()
			return dialViaProxy(ctx, proxyURL, addr)
		}
	}
	return t
}

func (t *mediaTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == "https" && isMAXHost(req.URL.Hostname()) {
		return t.max.RoundTrip(req)
	}
	return t.others.RoundTrip(req)
}

var maxDomains = []string{"oneme.ru", "max.ru"}

func isMAXHost(host string) bool {
	host = strings.TrimSuffix(strings.ToLower(host), ".")
	return slices.ContainsFunc(maxDomains, func(domain string) bool {
		return host == domain || strings.HasSuffix(host, "."+domain)
	})
}

// dialTimeout limits connecting to the mobile endpoint, through a proxy or not, and then the TLS
// handshake.
var dialTimeout = 30 * time.Second

func dialTCP(ctx context.Context, cfg *Config, proxyURL *url.URL, report func(tls.ConnectionState) error) (*tcpTransport, error) {
	addr := net.JoinHostPort(cfg.TCPHost, fmt.Sprintf("%d", cfg.TCPPort))

	dialCtx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()
	var rawConn net.Conn
	var err error
	if proxyURL != nil {
		rawConn, err = dialViaProxy(dialCtx, proxyURL, addr)
	} else {
		rawConn, err = (&net.Dialer{}).DialContext(dialCtx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to connect to %s: %w", addr, err)
	}

	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName: cfg.TCPHost,
		RootCAs:    maxRoots(),
		MinVersion: tls.VersionTLS12,

		VerifyConnection: report,
	})
	tlsCtx, cancelTLS := context.WithTimeout(ctx, dialTimeout)
	defer cancelTLS()
	if err = tlsConn.HandshakeContext(tlsCtx); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("TLS handshake with %s failed: %w", addr, err)
	}
	return &tcpTransport{conn: tlsConn, br: bufio.NewReaderSize(tlsConn, 64*1024)}, nil
}

func (t *tcpTransport) recv(_ context.Context) ([]byte, bool, error) {
	// The ctx is not used per-read: the read loop relies on close() to unblock.
	header := make([]byte, frameHeaderSize)
	if _, err := io.ReadFull(t.br, header); err != nil {
		return nil, false, err
	}
	length := int(header[7])<<16 | int(header[8])<<8 | int(header[9])
	if length < 0 || length > maxFrameSize {
		return nil, false, fmt.Errorf("frame length out of range: %d", length)
	}
	buf := make([]byte, frameHeaderSize+length)
	copy(buf, header)
	if _, err := io.ReadFull(t.br, buf[frameHeaderSize:]); err != nil {
		return nil, false, err
	}
	return buf, false, nil
}

func (t *tcpTransport) send(ctx context.Context, data []byte, _ bool) error {
	if deadline, ok := ctx.Deadline(); ok {
		_ = t.conn.SetWriteDeadline(deadline)
		defer t.conn.SetWriteDeadline(time.Time{})
	}
	_, err := t.conn.Write(data)
	return err
}

func (t *tcpTransport) close() error {
	return t.conn.Close()
}
