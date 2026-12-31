// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"bytes"
	"encoding/json"
	"testing"
)

func TestFrameRoundTrip(t *testing.T) {
	payload := `{"chatId":-68123456789,"message":{"id":115012345678901234,"text":"привет 😀","cid":1764199999000,"elements":[],"ok":true,"f":1.5,"n":null},"participants":{"42":0}}`
	data, err := encodeFrame(CmdRequest, 300, OpMsgSend, []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	if data[0] != 10 || data[1] != 0 || data[2] != 0x01 || data[3] != 0x2c || data[4] != 0 || data[5] != 64 || data[6] != 0 {
		t.Errorf("unexpected header % x", data[:10])
	}
	frame, err := decodeFrame(data)
	if err != nil {
		t.Fatal(err)
	}
	if frame.Seq != 300 || frame.Opcode != OpMsgSend {
		t.Errorf("unexpected frame %+v", frame)
	}
	var want, got any
	_ = json.Unmarshal([]byte(payload), &want)
	if err = json.Unmarshal(frame.Payload, &got); err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(want)
	gotJSON, _ := json.Marshal(got)
	if !bytes.Equal(wantJSON, gotJSON) {
		t.Errorf("payload mismatch:\n got %s\nwant %s", gotJSON, wantJSON)
	}
	msg, err := ParseMessageEvent(frame.Payload)
	if err != nil || msg.ID != 115012345678901234 || msg.ChatID != -68123456789 {
		t.Errorf("large IDs didn't survive: %+v %v", msg, err)
	}
}

func TestMsgpackIntegerKeysAndBigIntExt(t *testing.T) {
	// {1234: 0, "id": ext(1, int64 2^60)}
	data := []byte{0x82, 0xcd, 0x04, 0xd2, 0x00, 0xa2, 'i', 'd', 0xc7, 0x09, 0x01, 0xd3, 0x10, 0, 0, 0, 0, 0, 0, 0}
	js, err := msgpackToJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	if string(js) != `{"1234":0,"id":1152921504606846976}` {
		t.Errorf("got %s", js)
	}
}

func TestLZ4Decompress(t *testing.T) {
	// "abcabcabcabcabc!": literals "abc", match offset 3 len 12, then literal "!".
	src := []byte{0x38, 'a', 'b', 'c', 0x03, 0x00, 0x10, '!'}
	out, err := lz4DecompressBlock(src, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != "abcabcabcabcabc!" {
		t.Errorf("got %q", out)
	}
	// A compressed frame end to end: the block holds the msgpack fixstr header (0xb0) too.
	block := []byte{0x48, 0xb0, 'a', 'b', 'c', 0x03, 0x00, 0x10, '!'}
	frame := append([]byte{10, 1, 0, 1, 0, 6, 4, 0, 0, byte(len(block))}, block...)
	f, err := decodeFrame(frame)
	if err != nil {
		t.Fatal(err)
	}
	if string(f.Payload) != `"abcabcabcabcabc!"` {
		t.Errorf("got %s", f.Payload)
	}
}
