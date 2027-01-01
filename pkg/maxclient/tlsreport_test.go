// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"github.com/rs/zerolog"
)

// What MAX's servers negotiate is logged once, and nothing is refused for it.
func TestTLSReport(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, DNSNames: []string{"localhost"}}
	cert, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	oldCA := russianRootCA
	defer func() { russianRootCA = oldCA }()
	russianRootCA = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})

	for _, c := range []struct {
		name   string
		server *tls.Config
		want   string
	}{
		{"today's", &tls.Config{}, `"tls":"TLS 1.3","key_exchange":"X25519MLKEM768","post_quantum":true,"certificate_keys":"P-384"`},
		{"without post-quantum", &tls.Config{CurvePreferences: []tls.CurveID{tls.CurveP384, tls.CurveP256}}, `"key_exchange":"CurveP384","post_quantum":false`},
		{"P-256 only", &tls.Config{CurvePreferences: []tls.CurveID{tls.CurveP256}}, `"key_exchange":"CurveP256","post_quantum":false`},
		{"TLS 1.2", &tls.Config{MaxVersion: tls.VersionTLS12}, `"tls":"TLS 1.2","key_exchange":"unknown","post_quantum":false`},
	} {
		t.Run(c.name, func(t *testing.T) {
			tlsSeen.Clear()
			c.server.Certificates = []tls.Certificate{{Certificate: [][]byte{cert}, PrivateKey: key}}
			l, err := tls.Listen("tcp", "127.0.0.1:0", c.server)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = l.Close() }()
			go func() {
				for {
					conn, err := l.Accept()
					if err != nil {
						return
					}
					go func() { _, _ = io.Copy(io.Discard, conn); _ = conn.Close() }()
				}
			}()
			var out bytes.Buffer
			for range 2 { // the mobile transport, as two logins
				tr, err := dialTCP(context.Background(), &Config{TCPHost: "localhost", TCPPort: l.Addr().(*net.TCPAddr).Port}, nil, tlsReport(zerolog.New(&out)))
				if err != nil {
					t.Fatal(err)
				}
				_ = tr.close()
			}
			if s := out.String(); strings.Count(s, "\n") != 1 || !strings.Contains(s, `"server":"localhost",`) || !strings.Contains(s, c.want) {
				t.Fatalf("log:\n%s", s)
			}
		})
	}
}
