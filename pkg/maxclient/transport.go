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
	"time"

	"github.com/coder/websocket"
	"golang.org/x/net/proxy"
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

func dialTCP(ctx context.Context, cfg *Config) (*tcpTransport, error) {
	addr := net.JoinHostPort(cfg.TCPHost, fmt.Sprintf("%d", cfg.TCPPort))

	roots, err := x509.SystemCertPool()
	if err != nil || roots == nil {
		roots = x509.NewCertPool()
	}
	roots.AppendCertsFromPEM(russianRootCA)

	var rawConn net.Conn
	if cfg.Proxy != "" {
		rawConn, err = dialViaProxy(ctx, cfg.Proxy, addr)
	} else {
		dialer := &net.Dialer{Timeout: 30 * time.Second}
		rawConn, err = dialer.DialContext(ctx, "tcp", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to connect to %s: %w", addr, err)
	}

	tlsConn := tls.Client(rawConn, &tls.Config{
		ServerName: cfg.TCPHost,
		RootCAs:    roots,
		MinVersion: tls.VersionTLS12,
	})
	if deadline, ok := ctx.Deadline(); ok {
		_ = tlsConn.SetDeadline(deadline)
	} else {
		_ = tlsConn.SetDeadline(time.Now().Add(30 * time.Second))
	}
	if err = tlsConn.HandshakeContext(ctx); err != nil {
		_ = rawConn.Close()
		return nil, fmt.Errorf("TLS handshake with %s failed: %w", addr, err)
	}
	_ = tlsConn.SetDeadline(time.Time{})
	return &tcpTransport{conn: tlsConn, br: bufio.NewReaderSize(tlsConn, 64*1024)}, nil
}

func dialViaProxy(ctx context.Context, proxyURL, addr string) (net.Conn, error) {
	u, err := url.Parse(proxyURL)
	if err != nil {
		return nil, fmt.Errorf("invalid proxy URL: %w", err)
	}
	dialer, err := proxy.FromURL(u, proxy.Direct)
	if err != nil {
		return nil, fmt.Errorf("unsupported proxy: %w", err)
	}
	if ctxDialer, ok := dialer.(proxy.ContextDialer); ok {
		return ctxDialer.DialContext(ctx, "tcp", addr)
	}
	return dialer.Dial("tcp", addr)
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
