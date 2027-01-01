// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"strings"
	"sync"

	"github.com/rs/zerolog"
)

// tlsSeen has what was logged already: every login has a client of its own, and each connects again
// and again.
var tlsSeen sync.Map

// tlsReport logs what each server negotiates, once for every combination: whether anything still
// needs P-256 or has no post-quantum key exchange. It refuses nothing.
func tlsReport(log zerolog.Logger) func(tls.ConnectionState) error {
	return func(cs tls.ConnectionState) error {
		version, exchange, certs := tls.VersionName(cs.Version), cs.CurveID.String(), certKeys(cs.PeerCertificates)
		if cs.CurveID == 0 { // TLS 1.2 agrees on it only after the certificate
			exchange = "unknown"
		}
		if _, old := tlsSeen.LoadOrStore(strings.Join([]string{cs.ServerName, version, exchange, certs}, "|"), true); !old {
			log.Info().Str("server", cs.ServerName).Str("tls", version).Str("key_exchange", exchange).
				Bool("post_quantum", postQuantum(cs.CurveID)).Str("certificate_keys", certs).Msg("TLS connection")
		}
		return nil
	}
}

func postQuantum(c tls.CurveID) bool {
	switch c {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024, tls.MLKEM1024:
		return true
	}
	return false
}

// certKeys names the keys of a certificate chain, the server's own first.
func certKeys(chain []*x509.Certificate) string {
	var keys []string
	for _, c := range chain {
		switch k := c.PublicKey.(type) {
		case *ecdsa.PublicKey:
			keys = append(keys, k.Curve.Params().Name)
		case *rsa.PublicKey:
			keys = append(keys, fmt.Sprintf("RSA-%d", k.N.BitLen()))
		default:
			keys = append(keys, c.PublicKeyAlgorithm.String())
		}
	}
	return strings.Join(keys, ", ")
}
