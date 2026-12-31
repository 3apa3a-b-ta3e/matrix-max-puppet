// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// The mobile client proves it's the official Android app with a device
// attestation: SHA-256 hashes of the APK's signing certificate, its dex code
// and its native library, each combined with the connection's callsSeed and the
// device ID. These hashes are published by the PyMax project and embedded here;
// they must be refreshed when MAX stops accepting the app versions below.
//
//go:embed fingerprints.json
var fingerprintsJSON []byte

// APKFingerprint holds the per-app-version hashes used to build the attestation.
type APKFingerprint struct {
	AppVersion            string            `json:"app_version"`
	BuildNumber           int               `json:"build_number"`
	CertificateMetaSHA256 string            `json:"certificate_meta_sha256"`
	DexMetaSHA256         string            `json:"dex_meta_sha256"`
	SoMetaSHA256          map[string]string `json:"so_meta_sha256"`
}

var apkFingerprints []APKFingerprint

func init() {
	if err := json.Unmarshal(fingerprintsJSON, &apkFingerprints); err != nil {
		panic(fmt.Sprintf("invalid embedded fingerprints: %v", err))
	}
	if len(apkFingerprints) == 0 {
		panic("no embedded APK fingerprints")
	}
}

// RecommendedAppVersion returns the newest embedded app version.
func RecommendedAppVersion() string {
	return apkFingerprints[0].AppVersion
}

// fingerprintFor returns the fingerprint for the given app version, or the
// newest one if the version isn't known.
func fingerprintFor(appVersion string) APKFingerprint {
	for _, fp := range apkFingerprints {
		if fp.AppVersion == appVersion {
			return fp
		}
	}
	return apkFingerprints[0]
}

// generate builds the 96-byte attestation for a device ID, connection seed and arch.
func (fp APKFingerprint) generate(deviceID string, callsSeed int64, arch string) ([]byte, error) {
	soHex, ok := fp.SoMetaSHA256[arch]
	if !ok {
		soHex = fp.SoMetaSHA256["arm64-v8a"]
	}
	certMeta, err1 := hex.DecodeString(fp.CertificateMetaSHA256)
	dexMeta, err2 := hex.DecodeString(fp.DexMetaSHA256)
	soMeta, err3 := hex.DecodeString(soHex)
	if err1 != nil || err2 != nil || err3 != nil {
		return nil, fmt.Errorf("invalid fingerprint hex for %s", fp.AppVersion)
	}
	seed := make([]byte, 8)
	binary.BigEndian.PutUint64(seed, uint64(callsSeed))
	device := []byte(deviceID)

	out := make([]byte, 0, 96)
	for _, meta := range [][]byte{certMeta, dexMeta, soMeta} {
		h := sha256.New()
		h.Write(meta)
		h.Write(seed)
		h.Write(device)
		out = h.Sum(out)
	}
	return out, nil
}
