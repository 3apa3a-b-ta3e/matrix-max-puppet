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
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// MAX's file servers may have certificates from the Russian root. No other host and no proxy may.
func TestMediaCertificates(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true,
		DNSNames: []string{"fd2.oneme.ru", "max.ru", "notoneme.ru", "oneme.ru.example.com"}, IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	oldCA := russianRootCA
	defer func() { russianRootCA = oldCA }()
	russianRootCA = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
	config := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}}

	target := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "media") }))
	target.Config.ErrorLog = log.New(io.Discard, "", 0) // some handshakes are meant to fail
	target.TLS = config
	target.StartTLS()
	defer target.Close()
	// Leads to the target, whatever address is asked for
	proxy := func(listener net.Listener) string {
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go func() {
					defer conn.Close()
					if req, err := http.ReadRequest(bufio.NewReader(conn)); err != nil || req.Method != http.MethodConnect {
						return
					}
					_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
					if upstream, err := net.Dial("tcp", target.Listener.Addr().String()); err == nil {
						pipe(conn, upstream)
					}
				}()
			}
		}()
		return listener.Addr().String()
	}
	listen := func() net.Listener {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		return listener
	}
	plainProxy := "http://" + proxy(listen())
	secureProxy := "https://" + proxy(tls.NewListener(listen(), config))

	for _, tc := range []struct{ proxy, url, err string }{
		{"", "https://fd2.oneme.ru/f", ""},
		{"", "https://notoneme.ru/f", "certificate"},
		{plainProxy, "https://fd2.oneme.ru/f", ""},
		{plainProxy, "https://FD2.oneme.ru./f", ""},
		{plainProxy, "https://max.ru/f", ""},
		{plainProxy, "https://notoneme.ru/f", "certificate"},
		{plainProxy, "https://oneme.ru.example.com/f", "certificate"},
		{secureProxy, "https://fd2.oneme.ru/f", "the proxy failed"},
	} {
		c := New(Config{Proxy: tc.proxy}, zerolog.Nop())
		if tc.proxy == "" {
			direct := func(ctx context.Context, network, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, network, target.Listener.Addr().String())
			}
			transport := c.media.Transport.(*mediaTransport)
			transport.max.DialContext, transport.others.DialContext = direct, direct
			transport.max.Proxy, transport.others.Proxy = nil, nil // not even one from the environment
		}
		data, _, err := c.Download(context.Background(), tc.url, 100)
		if tc.err == "" && (err != nil || string(data) != "media") {
			t.Errorf("%s through %q: %q, %v", tc.url, tc.proxy, data, err)
		} else if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
			t.Errorf("%s through %q: %v instead of %q", tc.url, tc.proxy, err, tc.err)
		}
	}
}

// Large files aren't held in memory in either direction.
func TestMediaMemory(t *testing.T) {
	const size = 64 << 20
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			if n, _ := io.Copy(io.Discard, r.Body); n != size {
				t.Errorf("uploaded %d bytes", n)
			}
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(size))
		_, _ = io.CopyN(w, zeros{}, size)
	}))
	defer srv.Close()
	cli := New(Config{}, zerolog.Nop())
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	media, err := cli.OpenMedia(context.Background(), srv.URL, size)
	if err != nil {
		t.Fatal(err)
	}
	defer media.Body.Close()
	if n, err := io.Copy(io.Discard, media.Body); n != size || media.Size != size || err != nil {
		t.Errorf("downloaded %d bytes of %d, %v", n, media.Size, err)
	}
	if err = cli.uploadBinary(context.Background(), srv.URL, zeros{}, size, "a", ""); err != nil {
		t.Error(err)
	}
	runtime.ReadMemStats(&after)
	if used := after.TotalAlloc - before.TotalAlloc; used > size/8 {
		t.Errorf("%d MB were allocated for two transfers of %d MB", used>>20, size>>20)
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error)            { clear(p); return len(p), nil }
func (zeros) ReadAt(p []byte, _ int64) (int, error) { clear(p); return len(p), nil }
