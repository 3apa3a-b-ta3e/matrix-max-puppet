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
	"encoding/binary"
	"encoding/pem"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

func TestParseProxy(t *testing.T) {
	for raw, want := range map[string]string{
		"":                                  "",
		"  ":                                "",
		"http://10.0.0.1:3128":              "http://10.0.0.1:3128",
		"https://proxy.lan":                 "https://proxy.lan",
		"socks5://user:p%40ss@[::1]:1080":   "socks5://user:p%40ss@[::1]:1080",
		"socks5h://proxy.lan:1080/":         "socks5h://proxy.lan:1080/",
		"10.0.0.1:3128":                     "error",
		"proxy.lan:3128":                    "error",
		"proxy.lan":                         "error",
		"ftp://proxy.lan":                   "error",
		"socks4://user:hunter2@proxy.lan":   "error",
		"http://":                           "error",
		"http://:3128":                      "error",
		"http://proxy.lan:0":                "error",
		"http://proxy.lan:70000":            "error",
		"http://user:hunter2@proxy.lan:x":   "error",
		"http://user:hunter2#1@proxy.lan:1": "error",
		"http://user:hunter2/1@proxy.lan:1": "error",
		"http://user:hunter2%@proxy.lan:1":  "error",
		"http://proxy.lan:3128/path":        "error",
	} {
		u, err := ParseProxy(raw)
		got := ""
		if err != nil {
			got = "error"
			if strings.Contains(err.Error(), "hunter2") {
				t.Errorf("%q: the error contains the password: %v", raw, err)
			}
		} else if u != nil {
			got = u.String()
		}
		if got != want {
			t.Errorf("%q: got %q (%v), want %q", raw, got, err, want)
		}
	}
}

// fakeProxy accepts connections and lets handle connect them to the target.
func fakeProxy(t *testing.T, scheme string, handle func(conn net.Conn)) (addr string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	if scheme == "https" {
		srv := httptest.NewUnstartedServer(nil)
		srv.StartTLS() // for its certificate
		t.Cleanup(srv.Close)
		proxyRoots = x509.NewCertPool()
		proxyRoots.AddCert(srv.Certificate())
		t.Cleanup(func() { proxyRoots = nil })
		ln = tls.NewListener(ln, &tls.Config{Certificates: srv.TLS.Certificates})
	}
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				handle(conn)
			}()
		}
	}()
	return ln.Addr().String()
}

func pipe(a, b net.Conn) {
	go func() { _, _ = io.Copy(a, b); _ = a.Close() }()
	_, _ = io.Copy(b, a)
	_ = b.Close()
}

// The mobile transport connects through each kind of proxy, which resolves the name of the server.
func TestMobileProxy(t *testing.T) {
	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "hello from the target")
	}))
	target.Config.ErrorLog = log.New(io.Discard, "", 0) // some handshakes are meant to fail
	target.StartTLS()
	defer target.Close()
	oldCA, oldTimeout := russianRootCA, dialTimeout
	defer func() { russianRootCA, dialTimeout = oldCA, oldTimeout }()
	russianRootCA = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: target.Certificate().Raw})
	dialTimeout = 5 * time.Second

	connectProxy := func(answer string) func(net.Conn) {
		return func(conn net.Conn) {
			req, err := http.ReadRequest(bufio.NewReader(conn))
			if err != nil {
				return
			}
			if req.Method != http.MethodConnect || req.Host != "example.com:4443" || req.RequestURI != "example.com:4443" ||
				req.Header.Get("Proxy-Authorization") != "Basic dXNlcjpwQHNz" { // user:p@ss
				_, _ = io.WriteString(conn, "HTTP/1.1 407 Proxy Authentication Required\r\n\r\n")
				return
			}
			_, _ = io.WriteString(conn, answer)
			if !strings.Contains(answer, " 200 ") {
				return
			}
			upstream, err := net.Dial("tcp", target.Listener.Addr().String())
			if err == nil {
				pipe(conn, upstream)
			}
		}
	}
	socksProxy := func(conn net.Conn) {
		read := func(n int) []byte {
			buf := make([]byte, n)
			_, _ = io.ReadFull(conn, buf)
			return buf
		}
		if methods := read(int(read(2)[1])); !slices.Contains(methods, 2) {
			return
		}
		_, _ = conn.Write([]byte{5, 2}) // username and password
		user := string(read(int(read(2)[1])))
		password := string(read(int(read(1)[0])))
		if user != "user" || password != "p@ss" {
			_, _ = conn.Write([]byte{1, 1})
			return
		}
		_, _ = conn.Write([]byte{1, 0})
		header := read(5) // version, command, reserved, 3 for a name, its length
		host, port := string(read(int(header[4]))), binary.BigEndian.Uint16(read(2))
		if header[3] != 3 || host != "example.com" || port != 4443 {
			_, _ = conn.Write([]byte{5, 4, 0, 1, 0, 0, 0, 0, 0, 0})
			return
		}
		_, _ = conn.Write([]byte{5, 0, 0, 1, 0, 0, 0, 0, 0, 0})
		upstream, err := net.Dial("tcp", target.Listener.Addr().String())
		if err == nil {
			pipe(conn, upstream)
		}
	}
	silent := func(conn net.Conn) { _, _ = io.Copy(io.Discard, conn) }

	const ok = "HTTP/1.1 200 Connection established\r\n\r\n"
	for _, tc := range []struct {
		name, scheme, user string
		handle             func(net.Conn)
		timeout            time.Duration
		wantErr            string
	}{
		{name: "HTTP", scheme: "http", user: "user:p%40ss@", handle: connectProxy(ok)},
		{name: "HTTPS", scheme: "https", user: "user:p%40ss@", handle: connectProxy(ok)},
		{name: "SOCKS5", scheme: "socks5", user: "user:p%40ss@", handle: socksProxy},
		{name: "SOCKS5 name", scheme: "socks5h", user: "user:p%40ss@", handle: socksProxy},
		{name: "wrong password", scheme: "http", user: "user:hunter2@", handle: connectProxy(ok), wantErr: "407"},
		{name: "wrong SOCKS5 password", scheme: "socks5", user: "user:hunter2@", handle: socksProxy, wantErr: "authentication failed"},
		{name: "refused", scheme: "http", user: "user:p%40ss@", handle: connectProxy("HTTP/1.1 403 Forbidden\r\n\r\n"), wantErr: "403"},
		{name: "data too early", scheme: "http", user: "user:p%40ss@", handle: connectProxy(ok + "x"), wantErr: "unexpected data"},
		{name: "not a proxy", scheme: "http", user: "user:p%40ss@", handle: connectProxy("SSH-2.0-x\r\n"), wantErr: "answer"},
		{name: "silent HTTP", scheme: "http", handle: silent, timeout: 200 * time.Millisecond, wantErr: "deadline exceeded"},
		{name: "silent SOCKS5", scheme: "socks5", handle: silent, timeout: 200 * time.Millisecond, wantErr: "timeout"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := fakeProxy(t, tc.scheme, tc.handle)
			dialTimeout = 5 * time.Second
			if tc.timeout != 0 {
				dialTimeout = tc.timeout
			}
			cfg := Config{Mobile: true, TCPHost: "example.com", TCPPort: 4443, Proxy: tc.scheme + "://" + tc.user + addr}
			cli := New(cfg, zerolog.Nop())
			started := time.Now()
			tr, err := dialTCP(context.Background(), &cli.cfg, cli.proxy, nil)
			if time.Since(started) > 4*time.Second {
				t.Error("it took too long")
			}
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) && !(tc.timeout != 0 && isTimeout(err)) {
					t.Fatalf("got %v, want %q", err, tc.wantErr)
				} else if strings.Contains(err.Error(), "hunter2") {
					t.Fatalf("the error contains the password: %v", err)
				}
				return
			} else if err != nil {
				t.Fatal(err)
			}
			defer tr.close()
			_ = tr.conn.SetDeadline(time.Now().Add(5 * time.Second))
			_, _ = io.WriteString(tr.conn, "GET / HTTP/1.1\r\nHost: example.com\r\n\r\n")
			resp, err := http.ReadResponse(tr.br, nil)
			if err != nil {
				t.Fatal(err)
			}
			body := make([]byte, 21)
			if _, err = io.ReadFull(resp.Body, body); err != nil || string(body) != "hello from the target" {
				t.Fatalf("got %q, %v", body, err)
			}
		})
	}
}

func isTimeout(err error) bool {
	netErr, ok := err.(interface{ Unwrap() error }).Unwrap().(net.Error)
	return ok && netErr.Timeout()
}

// With an invalid proxy nothing connects, rather than going around it.
func TestInvalidProxyConnectsNowhere(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { requests.Add(1) }))
	defer srv.Close()
	addr := srv.Listener.Addr().(*net.TCPAddr)
	for _, mobile := range []bool{false, true} {
		cli := New(Config{
			WebSocketURL: "ws" + strings.TrimPrefix(srv.URL, "http"), Mobile: mobile, TCPHost: "127.0.0.1", TCPPort: addr.Port,
			DeviceID: "d", Proxy: "10.0.0.1:3128",
		}, zerolog.Nop())
		if err := cli.Connect(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid proxy address") {
			t.Errorf("connect, mobile %v: %v", mobile, err)
		}
		if _, _, err := cli.Download(context.Background(), srv.URL, 100); err == nil || !strings.Contains(err.Error(), "invalid proxy address") {
			t.Errorf("download, mobile %v: %v", mobile, err)
		}
	}
	if n := requests.Load(); n != 0 {
		t.Errorf("%d requests went around the proxy", n)
	}
}
