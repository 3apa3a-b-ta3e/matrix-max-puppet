// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestFingerprintMatchesReference(t *testing.T) {
	fp := fingerprintFor("26.37.1")
	if fp.AppVersion != "26.37.1" {
		t.Fatalf("missing embedded fingerprint for 26.37.1 (got %s)", fp.AppVersion)
	}
	got, err := fp.generate("testdevice", 1234567890123456789, "arm64-v8a")
	if err != nil {
		t.Fatal(err)
	}
	// Computed independently with PyMax's algorithm (sha256(meta+seed(>q)+device) x3).
	want := "6df151f403ef049195c7770162c8e1b03a4921039c6133f8f2f8be93b3c3ff3d" +
		"5474d1da023d5afd23e8b67918ddae9fa8979341672786c3e489ec76f94ba4e0" +
		"0a69ed5b9fbc3618ab13a33935bfae8bd02c2d2c8023ae949e9f4b089901ea6e"
	if hex.EncodeToString(got) != want {
		t.Errorf("fingerprint = %s\n            want %s", hex.EncodeToString(got), want)
	}
	if len(got) != 96 {
		t.Errorf("fingerprint length = %d, want 96", len(got))
	}
}

func TestRecommendedAppVersionHasFingerprint(t *testing.T) {
	v := RecommendedAppVersion()
	if fingerprintFor(v).AppVersion != v {
		t.Errorf("recommended version %s has no fingerprint", v)
	}
}

func TestMsgpackRawBytesAndInts(t *testing.T) {
	payload := map[string]any{
		"mode":  []byte{0x01, 0x02, 0xff, 0x00},
		"build": 6900,
		"big":   int64(5823888535668336290),
		"phone": "+79990000000",
	}
	encoded, err := msgpackEncodeMap(payload)
	if err != nil {
		t.Fatal(err)
	}
	js, err := msgpackToJSON(encoded)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err = json.Unmarshal(js, &out); err != nil {
		t.Fatal(err)
	}
	// Raw bytes encode as msgpack bin; on decode to JSON they become base64.
	// (The client only ever sends these fields, so this direction is what matters:
	// the point of the test is that the bin bytes were emitted, not stringified.)
	if out["mode"] != "AQL/AA==" {
		t.Errorf("mode round-trip wrong: %v", out["mode"])
	}
	if out["phone"] != "+79990000000" {
		t.Errorf("phone wrong: %v", out["phone"])
	}
	if out["big"].(float64) != 5823888535668336290 {
		t.Errorf("big int wrong: %v", out["big"])
	}
}

func TestFrameZstdPayload(t *testing.T) {
	enc, _ := zstd.NewWriter(nil)
	msgpackPayload, _ := jsonToMsgpack([]byte(`{"text":"hello hello hello hello world"}`))
	compressed := enc.EncodeAll(msgpackPayload, nil)
	_ = enc.Close()

	frame := make([]byte, frameHeaderSize+len(compressed))
	frame[0] = frameVersion
	frame[1] = byte(CmdResponse)
	frame[6] = flagZstd
	frame[7] = byte(len(compressed) >> 16)
	frame[8] = byte(len(compressed) >> 8)
	frame[9] = byte(len(compressed))
	copy(frame[frameHeaderSize:], compressed)

	decoded, err := decodeFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	var want, got any
	_ = json.Unmarshal([]byte(`{"text":"hello hello hello hello world"}`), &want)
	if err = json.Unmarshal(decoded.Payload, &got); err != nil {
		t.Fatal(err)
	}
	wj, _ := json.Marshal(want)
	gj, _ := json.Marshal(got)
	if !bytes.Equal(wj, gj) {
		t.Errorf("zstd payload mismatch: got %s want %s", gj, wj)
	}
}

func TestMobileUserAgentMatchesAndroidApp(t *testing.T) {
	cfg := Config{Mobile: true, UserAgent: UserAgent{AppVersion: RecommendedAppVersion()}}
	cfg.fillDefaults()
	ua := cfg.UserAgent
	if want := fingerprintFor(ua.AppVersion).BuildNumber; ua.BuildNumber != want || want == 0 {
		t.Fatalf("buildNumber = %d, want %d", ua.BuildNumber, want)
	}
	raw, err := json.Marshal(ua)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	_ = json.Unmarshal(raw, &m)
	for _, key := range []string{"headerUserAgent", "isPwa"} {
		if _, ok := m[key]; ok {
			t.Errorf("mobile user agent should not send %s: %s", key, raw)
		}
	}
	if m["buildNumber"] == nil || m["deviceType"] != "ANDROID" {
		t.Errorf("unexpected mobile user agent: %s", raw)
	}

	web := Config{}
	web.fillDefaults()
	if web.UserAgent.BuildNumber != 0 || web.UserAgent.HeaderUserAgent == "" {
		t.Errorf("web user agent changed: %+v", web.UserAgent)
	}
}

// The mobile LOGIN sends the UserAgent struct through RequestRaw; it must encode like the JSON path.
func TestMsgpackEncodeMapStructValue(t *testing.T) {
	cfg := Config{Mobile: true, UserAgent: UserAgent{AppVersion: RecommendedAppVersion()}}
	cfg.fillDefaults()
	got, err := msgpackEncodeMap(map[string]any{"token": "t", "userAgent": cfg.UserAgent})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]any{"token": "t", "userAgent": cfg.UserAgent})
	want, err := jsonToMsgpack(raw)
	if err != nil {
		t.Fatal(err)
	}
	// Map key order isn't fixed, so compare the decoded values
	var gotV, wantV any
	for _, x := range []struct {
		data []byte
		out  *any
	}{{got, &gotV}, {want, &wantV}} {
		j, err := msgpackToJSON(x.data)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(j, x.out); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(gotV, wantV) {
		t.Fatalf("struct value encodes differently:\n got %v\nwant %v", gotV, wantV)
	}
}
