// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"encoding/binary"
	"errors"
	"fmt"

	"github.com/klauspost/compress/zstd"
)

// Binary frame layout, as used by the web client since late 2026 (and by the
// mobile apps over TCP):
//
//	byte 0     protocol version (10)
//	byte 1     cmd
//	bytes 2-3  seq (int16, big endian)
//	bytes 4-5  opcode (int16, big endian)
//	byte 6     compression factor: 0 = uncompressed, n > 0 = LZ4 block,
//	           decompressed size at most payload length * n
//	bytes 7-9  payload length (24 bits, big endian)
//	payload    MessagePack
const (
	frameHeaderSize = 10
	frameVersion    = 10
	maxDecompressed = 32 * 1024 * 1024
	maxFramePayload = 1<<24 - 1
	seqModulo       = 32767

	// flagZstd in the compression byte marks a zstd-compressed payload (mobile transport).
	flagZstd = 0xFF
)

var zstdReader, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(0), zstd.WithDecoderMaxMemory(maxDecompressed))

func zstdDecompress(src []byte) ([]byte, error) {
	out, err := zstdReader.DecodeAll(src, make([]byte, 0, min(len(src)*4, maxDecompressed)))
	if err != nil {
		return nil, fmt.Errorf("zstd: %w", err)
	}
	return out, nil
}

func encodeFrame(cmd Command, seq int64, opcode Opcode, jsonPayload []byte) ([]byte, error) {
	payload, err := jsonToMsgpack(jsonPayload)
	if err != nil {
		return nil, fmt.Errorf("failed to encode payload: %w", err)
	}
	return encodeFrameRaw(cmd, seq, opcode, payload)
}

// encodeFrameRaw builds a frame from an already-encoded msgpack payload.
func encodeFrameRaw(cmd Command, seq int64, opcode Opcode, payload []byte) ([]byte, error) {
	if len(payload) > maxFramePayload {
		return nil, fmt.Errorf("payload too large (%d bytes)", len(payload))
	}
	buf := make([]byte, frameHeaderSize+len(payload))
	buf[0] = frameVersion
	buf[1] = byte(cmd)
	binary.BigEndian.PutUint16(buf[2:4], uint16(int16(seq)))
	binary.BigEndian.PutUint16(buf[4:6], uint16(int16(opcode)))
	buf[6] = 0 // sent uncompressed, like PyMax
	buf[7] = byte(len(payload) >> 16)
	buf[8] = byte(len(payload) >> 8)
	buf[9] = byte(len(payload))
	copy(buf[frameHeaderSize:], payload)
	return buf, nil
}

// DecodeFrame decodes a binary frame, for fake servers in other packages' tests.
func DecodeFrame(data []byte) (*Frame, error) { return decodeFrame(data) }

// decodeFrame decodes a binary frame. If only its payload can't be decoded, it returns the frame without
// one and the error, so that the request the frame answers can be told.
func decodeFrame(data []byte) (*Frame, error) {
	if len(data) < frameHeaderSize {
		return nil, errors.New("frame shorter than header")
	}
	frame := &Frame{
		Ver:    int(data[0]),
		Cmd:    Command(data[1]),
		Seq:    int64(int16(binary.BigEndian.Uint16(data[2:4]))),
		Opcode: Opcode(int16(binary.BigEndian.Uint16(data[4:6]))),
	}
	factor := int(data[6])
	length := int(data[7])<<16 | int(data[8])<<8 | int(data[9])
	if length == 0 {
		return frame, nil
	}
	if frameHeaderSize+length > len(data) {
		return frame, fmt.Errorf("frame payload truncated (%d > %d)", length, len(data)-frameHeaderSize)
	}
	payload := data[frameHeaderSize : frameHeaderSize+length]
	switch {
	case factor == flagZstd:
		var err error
		if payload, err = zstdDecompress(payload); err != nil {
			return frame, err
		}
	case factor > 0:
		var err error
		if payload, err = lz4DecompressBlock(payload, min(length*factor, maxDecompressed)); err != nil {
			return frame, err
		}
	}
	js, err := msgpackToJSON(payload)
	if err != nil {
		return frame, err
	}
	frame.Payload = js
	return frame, nil
}

// lz4DecompressBlock decompresses a raw LZ4 block (no frame header).
func lz4DecompressBlock(src []byte, maxOutput int) ([]byte, error) {
	dst := make([]byte, 0, min(len(src)*4, maxOutput))
	pos := 0
	for pos < len(src) {
		token := src[pos]
		pos++
		litLen := int(token >> 4)
		if litLen == 15 {
			for pos < len(src) {
				b := src[pos]
				pos++
				litLen += int(b)
				if b != 255 {
					break
				}
			}
		}
		if pos+litLen > len(src) {
			return nil, errors.New("lz4: literal out of bounds")
		}
		dst = append(dst, src[pos:pos+litLen]...)
		pos += litLen
		if len(dst) > maxOutput {
			return nil, errors.New("lz4: output too large")
		}
		if pos >= len(src) {
			break // last sequence has no match
		}
		if pos+1 >= len(src) {
			return nil, errors.New("lz4: incomplete offset")
		}
		offset := int(src[pos]) | int(src[pos+1])<<8
		pos += 2
		if offset == 0 || offset > len(dst) {
			return nil, errors.New("lz4: invalid offset")
		}
		matchLen := int(token&0x0f) + 4
		if token&0x0f == 0x0f {
			for pos < len(src) {
				b := src[pos]
				pos++
				matchLen += int(b)
				if b != 255 {
					break
				}
			}
		}
		if len(dst)+matchLen > maxOutput {
			return nil, errors.New("lz4: output too large")
		}
		start := len(dst) - offset
		for i := 0; i < matchLen; i++ {
			dst = append(dst, dst[start+i])
		}
	}
	return dst, nil
}
