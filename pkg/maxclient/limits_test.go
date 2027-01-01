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
	"encoding/binary"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"
)

// frameOf returns a response frame with a payload that is already packed.
func frameOf(t testing.TB, payload []byte, compression byte) []byte {
	t.Helper()
	frame, err := encodeFrameRaw(CmdResponse, 1, OpPing, payload)
	if err != nil {
		t.Fatal(err)
	}
	frame[6] = compression
	return frame
}

// A frame can't make the bridge use up its memory or its stack, which would end it for all users.
func TestFrameLimits(t *testing.T) {
	enc, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	bomb := enc.EncodeAll(make([]byte, 512<<20), nil)
	// Arrays in arrays, each of which says that it has as many entries as there are bytes left
	var greedy []byte
	for len(greedy) < 90*5 {
		greedy = binary.BigEndian.AppendUint32(append(greedy, 0xdd), 8<<20)
	}
	greedy = append(greedy, make([]byte, 9<<20)...)
	for name, tc := range map[string]struct {
		frame  []byte
		err    string
		maxMiB uint64 // taken in total, more than at any one time
	}{
		"zstd bomb":       {frame: frameOf(t, bomb, flagZstd), err: "zstd", maxMiB: 80},
		"deep arrays":     {frame: frameOf(t, bytes.Repeat([]byte{0x91}, 16<<20-1), 0), err: "nested", maxMiB: 40},
		"deep maps":       {frame: frameOf(t, bytes.Repeat([]byte{0x81}, 1<<20), 0), err: "nested", maxMiB: 10},
		"deep big ints":   {frame: frameOf(t, bytes.Repeat([]byte{0xc9, 0x00, 0x00, 0x04, 0x00, 0x01}, 1<<18), 0), maxMiB: 10},
		"greedy arrays":   {frame: frameOf(t, greedy, 0), err: "values", maxMiB: 400},
		"too many values": {frame: frameOf(t, enc.EncodeAll(append([]byte{0xdd, 1, 0, 0, 0}, bytes.Repeat([]byte{0xc0}, 1<<24)...), nil), flagZstd), err: "values", maxMiB: 400},
	} {
		t.Run(name, func(t *testing.T) {
			var before, after runtime.MemStats
			runtime.ReadMemStats(&before)
			frame, err := decodeFrame(tc.frame)
			runtime.ReadMemStats(&after)
			if tc.err != "" && (err == nil || !strings.Contains(err.Error(), tc.err)) {
				t.Errorf("error = %v, want one with %q", err, tc.err)
			}
			if frame == nil || frame.Opcode != OpPing || frame.Seq != 1 {
				t.Errorf("the header is lost: %+v", frame)
			}
			if used := (after.TotalAlloc - before.TotalAlloc) >> 20; used > tc.maxMiB {
				t.Errorf("decoding took %d MiB", used)
			}
		})
	}

	deep := append(bytes.Repeat([]byte{0x91}, 90), 0x01)
	if _, err = decodeFrame(frameOf(t, deep, 0)); err != nil {
		t.Errorf("90 levels: %v", err)
	}
	full := append([]byte{0xdb}, binary.BigEndian.AppendUint32(nil, 20<<20)...)
	full = append(full, bytes.Repeat([]byte("x"), 20<<20)...)
	if frame, err := decodeFrame(frameOf(t, enc.EncodeAll(full, nil), flagZstd)); err != nil || len(frame.Payload) != 20<<20+2 {
		t.Errorf("20 MiB of text: %v", err)
	}
}

// JSON has no NaN or infinity.
func TestMsgpackSpecialNumbers(t *testing.T) {
	payload := []byte{0x95}
	for _, f := range []float64{math.NaN(), math.Inf(1), math.Inf(-1), 1.5} {
		payload = binary.BigEndian.AppendUint64(append(payload, 0xcb), math.Float64bits(f))
	}
	payload = binary.BigEndian.AppendUint32(append(payload, 0xca), math.Float32bits(float32(math.NaN())))
	got, err := msgpackToJSON(payload)
	if err != nil || string(got) != "[null,null,null,1.5,null]" {
		t.Errorf("got %s, %v", got, err)
	}
}

// A request whose response can't be decoded fails at once, and the connection stays.
func TestUndecodableResponse(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			req, err := decodeFrame(data)
			if err != nil {
				t.Error(err)
				return
			}
			payload := []byte{0x80}
			if req.Opcode == OpLogin {
				payload = []byte{0xc1} // no MessagePack type
			}
			answer, _ := encodeFrameRaw(CmdResponse, req.Seq, req.Opcode, payload)
			_ = conn.Write(context.Background(), websocket.MessageBinary, answer)
		}
	}))
	defer srv.Close()
	cli := newTestClient(t, srv)
	started := time.Now()
	_, err := cli.Request(context.Background(), OpLogin, map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "0xc1") {
		t.Errorf("error = %v", err)
	}
	if took := time.Since(started); took > 5*time.Second {
		t.Errorf("the request waited for %s", took)
	}
	if _, err = cli.Request(context.Background(), OpPing, map[string]any{}); err != nil {
		t.Errorf("next request: %v", err)
	}
}

func FuzzDecodeFrame(f *testing.F) {
	for _, payload := range []string{`{}`, `{"chatId":7,"message":{"id":"900","text":"hi 😀","time":2000,"x":[1,-70000,1.5,null,true]}}`} {
		frame, err := encodeFrame(CmdRequest, 5, OpNotifMessage, json.RawMessage(payload))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(frame)
	}
	f.Add(frameOf(f, []byte{0x14, 'a', 1, 0, 0x50, 'b', 'c', 'd', 'e', 'f'}, 3)) // LZ4
	enc, _ := zstd.NewWriter(nil)
	f.Add(frameOf(f, enc.EncodeAll([]byte{0x81, 0xa1, 'a', 0xd4, 1, 5}, nil), flagZstd))
	f.Fuzz(func(t *testing.T, data []byte) {
		frame, err := decodeFrame(data)
		if err == nil && len(frame.Payload) > 0 && !json.Valid(frame.Payload) {
			t.Errorf("invalid JSON: %q", frame.Payload)
		}
	})
}

// What is sent comes out the same on the other side.
func FuzzMsgpackRoundTrip(f *testing.F) {
	f.Add(`{"a":[1,2,{"b":null}],"c":"привет","d":-5000000000,"e":true}`)
	f.Fuzz(func(t *testing.T, doc string) {
		dec := json.NewDecoder(strings.NewReader(doc))
		var value any
		if dec.Decode(&value) != nil || value == nil {
			return
		}
		normal, err := json.Marshal(value)
		if err != nil {
			return
		}
		packed, err := jsonToMsgpack(normal)
		if err != nil {
			t.Fatal(err)
		}
		got, err := msgpackToJSON(packed)
		if err != nil {
			if strings.Contains(err.Error(), "nested") {
				return
			}
			t.Fatal(err)
		}
		var back any
		if err = json.Unmarshal(got, &back); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(back, value) { // for which -0 and 0 are the same
			t.Errorf("%s became %s", normal, got)
		}
	})
}
