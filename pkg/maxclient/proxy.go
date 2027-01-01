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
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"golang.org/x/net/proxy"
)

// ParseProxy checks a proxy address and parses it. It returns nil for an empty one (no proxy).
func ParseProxy(raw string) (*url.URL, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	// The errors don't quote the address: it may contain a password
	const want = "it must look like http://host:port, https://host:port or socks5://host:port"
	u, err := url.Parse(raw)
	if err != nil {
		return nil, errors.New("invalid proxy address: " + want +
			" (special characters in the username or password have to be percent-encoded)")
	}
	switch u.Scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return nil, errors.New("invalid proxy address: " + want)
	}
	if u.Hostname() == "" {
		return nil, errors.New("invalid proxy address: it has no host; " + want)
	}
	if port := u.Port(); port != "" {
		if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
			return nil, errors.New("invalid proxy address: the port must be 1-65535")
		}
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, errors.New("invalid proxy address: nothing may follow the port; " + want +
			" (special characters in the username or password have to be percent-encoded)")
	}
	return u, nil
}

// dialViaProxy opens a connection to addr through the proxy. ctx limits all of it.
func dialViaProxy(ctx context.Context, u *url.URL, addr string) (net.Conn, error) {
	if u.Scheme == "http" || u.Scheme == "https" {
		return dialHTTPProxy(ctx, u, addr)
	}
	dialer, err := proxy.FromURL(u, &net.Dialer{})
	if err != nil {
		return nil, fmt.Errorf("unsupported proxy: %w", err)
	}
	ctxDialer, ok := dialer.(proxy.ContextDialer)
	if !ok {
		return nil, errors.New("unsupported proxy: it can't be given a time limit")
	}
	return ctxDialer.DialContext(ctx, "tcp", addr)
}

var proxyRoots *x509.CertPool // the system's, except in tests

// dialHTTPProxy asks an HTTP proxy for a tunnel (CONNECT).
func dialHTTPProxy(ctx context.Context, u *url.URL, addr string) (_ net.Conn, err error) {
	port := u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[u.Scheme]
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort(u.Hostname(), port))
	if err != nil {
		return nil, fmt.Errorf("failed to connect to the proxy: %w", err)
	}
	defer func() {
		if err != nil {
			_ = conn.Close()
		}
	}()
	if u.Scheme == "https" {
		tlsConn := tls.Client(conn, &tls.Config{ServerName: u.Hostname(), RootCAs: proxyRoots, MinVersion: tls.VersionTLS12})
		if err = tlsConn.HandshakeContext(ctx); err != nil {
			return nil, fmt.Errorf("TLS handshake with the proxy failed: %w", err)
		}
		conn = tlsConn
	}

	// The request and the answer take no context: the end of ctx makes them fail
	stop := context.AfterFunc(ctx, func() { _ = conn.SetDeadline(time.Unix(1, 0)) })
	defer stop()
	req := &http.Request{
		Method: http.MethodConnect,
		URL:    &url.URL{Opaque: addr},
		Host:   addr,
		Header: http.Header{"User-Agent": {""}}, // none
	}
	if u.User != nil {
		password, _ := u.User.Password()
		req.Header.Set("Proxy-Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(u.User.Username()+":"+password)))
	}
	fail := func(what string, err error) error {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("%s: %w", what, err)
	}
	if err = req.Write(conn); err != nil {
		return nil, fail("failed to send the request to the proxy", err)
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, fail("failed to read the proxy's answer", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, fmt.Errorf("the proxy refused the connection: %s", resp.Status)
	}
	if reader.Buffered() > 0 { // the server only speaks after our TLS hello
		return nil, errors.New("the proxy sent unexpected data")
	}
	if !stop() {
		return nil, fmt.Errorf("failed to connect through the proxy: %w", ctx.Err())
	}
	return conn, nil
}
