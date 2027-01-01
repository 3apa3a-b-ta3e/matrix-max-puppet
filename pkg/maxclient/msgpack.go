// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
)

// MAX frames carry MessagePack payloads. The rest of the client works with JSON
// (the protocol's original encoding), so payloads are converted between the two:
// outgoing JSON is re-encoded as MessagePack, incoming MessagePack is decoded to
// generic values and marshaled as JSON.

// extBigInt is the extension type MAX uses for 64-bit integers that don't fit
// in a JavaScript number. Its data is a MessagePack-encoded integer.
const extBigInt = 1

var errShortBuffer = errors.New("msgpack: unexpected end of data")

// jsonToMsgpack converts a JSON document to MessagePack.
func jsonToMsgpack(data []byte) ([]byte, error) {
	if len(data) == 0 || bytes.Equal(data, []byte("null")) {
		return nil, nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	if err := msgpackEncode(&buf, v); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// msgpackToJSON converts a MessagePack document to JSON.
func msgpackToJSON(data []byte) (json.RawMessage, error) {
	if len(data) == 0 {
		return nil, nil
	}
	d := &msgpackDecoder{data: data}
	v, err := d.decode()
	if err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// msgpackEncodeMap encodes a map that may contain raw []byte and integer values,
// which JSON can't represent. Used for mobile requests carrying fingerprint bytes.
func msgpackEncodeMap(m map[string]any) ([]byte, error) {
	var buf bytes.Buffer
	if err := msgpackEncode(&buf, m); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeBin(buf *bytes.Buffer, b []byte) {
	n := len(b)
	switch {
	case n <= math.MaxUint8:
		buf.WriteByte(0xc4)
		buf.WriteByte(byte(n))
	case n <= math.MaxUint16:
		buf.WriteByte(0xc5)
		_ = binary.Write(buf, binary.BigEndian, uint16(n))
	default:
		buf.WriteByte(0xc6)
		_ = binary.Write(buf, binary.BigEndian, uint32(n))
	}
	buf.Write(b)
}

func msgpackEncode(buf *bytes.Buffer, v any) error {
	switch val := v.(type) {
	case nil:
		buf.WriteByte(0xc0)
	case []byte:
		writeBin(buf, val)
	case int:
		encodeInt(buf, int64(val))
	case int64:
		encodeInt(buf, val)
	case int32:
		encodeInt(buf, int64(val))
	case float64:
		buf.WriteByte(0xcb)
		_ = binary.Write(buf, binary.BigEndian, math.Float64bits(val))
	case bool:
		if val {
			buf.WriteByte(0xc3)
		} else {
			buf.WriteByte(0xc2)
		}
	case json.Number:
		if i, err := strconv.ParseInt(string(val), 10, 64); err == nil {
			encodeInt(buf, i)
		} else if u, err := strconv.ParseUint(string(val), 10, 64); err == nil {
			buf.WriteByte(0xcf)
			_ = binary.Write(buf, binary.BigEndian, u)
		} else {
			f, err := val.Float64()
			if err != nil {
				return err
			}
			buf.WriteByte(0xcb)
			_ = binary.Write(buf, binary.BigEndian, math.Float64bits(f))
		}
	case string:
		n := len(val)
		switch {
		case n < 32:
			buf.WriteByte(0xa0 | byte(n))
		case n <= math.MaxUint8:
			buf.WriteByte(0xd9)
			buf.WriteByte(byte(n))
		case n <= math.MaxUint16:
			buf.WriteByte(0xda)
			_ = binary.Write(buf, binary.BigEndian, uint16(n))
		default:
			buf.WriteByte(0xdb)
			_ = binary.Write(buf, binary.BigEndian, uint32(n))
		}
		buf.WriteString(val)
	case []any:
		n := len(val)
		switch {
		case n < 16:
			buf.WriteByte(0x90 | byte(n))
		case n <= math.MaxUint16:
			buf.WriteByte(0xdc)
			_ = binary.Write(buf, binary.BigEndian, uint16(n))
		default:
			buf.WriteByte(0xdd)
			_ = binary.Write(buf, binary.BigEndian, uint32(n))
		}
		for _, item := range val {
			if err := msgpackEncode(buf, item); err != nil {
				return err
			}
		}
	case map[string]any:
		n := len(val)
		switch {
		case n < 16:
			buf.WriteByte(0x80 | byte(n))
		case n <= math.MaxUint16:
			buf.WriteByte(0xde)
			_ = binary.Write(buf, binary.BigEndian, uint16(n))
		default:
			buf.WriteByte(0xdf)
			_ = binary.Write(buf, binary.BigEndian, uint32(n))
		}
		for key, item := range val {
			if err := msgpackEncode(buf, key); err != nil {
				return err
			}
			if err := msgpackEncode(buf, item); err != nil {
				return err
			}
		}
	default:
		// Anything else (structs such as UserAgent, typed maps and slices): through JSON, as
		// Request does with its whole payload, so it encodes the same either way.
		raw, err := json.Marshal(v)
		if err != nil {
			return fmt.Errorf("msgpack: can't encode %T: %w", v, err)
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.UseNumber()
		var generic any
		if err := dec.Decode(&generic); err != nil {
			return fmt.Errorf("msgpack: can't encode %T: %w", v, err)
		}
		switch generic.(type) {
		case nil, bool, json.Number, string, []any, map[string]any:
			return msgpackEncode(buf, generic)
		default:
			return fmt.Errorf("msgpack: unsupported type %T", v)
		}
	}
	return nil
}

func encodeInt(buf *bytes.Buffer, i int64) {
	switch {
	case i >= 0 && i <= 0x7f:
		buf.WriteByte(byte(i))
	case i < 0 && i >= -32:
		buf.WriteByte(byte(int8(i)))
	case i >= math.MinInt8 && i <= math.MaxInt8:
		buf.WriteByte(0xd0)
		buf.WriteByte(byte(int8(i)))
	case i >= math.MinInt16 && i <= math.MaxInt16:
		buf.WriteByte(0xd1)
		_ = binary.Write(buf, binary.BigEndian, int16(i))
	case i >= math.MinInt32 && i <= math.MaxInt32:
		buf.WriteByte(0xd2)
		_ = binary.Write(buf, binary.BigEndian, int32(i))
	default:
		buf.WriteByte(0xd3)
		_ = binary.Write(buf, binary.BigEndian, i)
	}
}

const (
	// maxMsgpackDepth is how deep arrays and maps may be nested. What MAX sends has less than ten levels.
	maxMsgpackDepth = 100
	// maxMsgpackValues is how many values a frame may contain: each takes far more memory than its
	// one byte or more in the frame.
	maxMsgpackValues = 4 << 20
	// maxPreallocated is for how many entries of an array or map memory is taken on its word alone.
	maxPreallocated = 1024
)

type msgpackDecoder struct {
	data   []byte
	pos    int
	depth  int
	values int
}

func (d *msgpackDecoder) read(n int) ([]byte, error) {
	if n < 0 || d.pos+n > len(d.data) {
		return nil, errShortBuffer
	}
	b := d.data[d.pos : d.pos+n]
	d.pos += n
	return b, nil
}

func (d *msgpackDecoder) uint(n int) (uint64, error) {
	b, err := d.read(n)
	if err != nil {
		return 0, err
	}
	var v uint64
	for _, c := range b {
		v = v<<8 | uint64(c)
	}
	return v, nil
}

func (d *msgpackDecoder) decode() (any, error) {
	if d.depth > maxMsgpackDepth {
		return nil, errors.New("msgpack: nested too deeply")
	}
	if d.values++; d.values > maxMsgpackValues {
		return nil, errors.New("msgpack: too many values")
	}
	d.depth++
	defer func() { d.depth-- }()
	b, err := d.read(1)
	if err != nil {
		return nil, err
	}
	c := b[0]
	switch {
	case c <= 0x7f:
		return int64(c), nil
	case c >= 0xe0:
		return int64(int8(c)), nil
	case c&0xe0 == 0xa0:
		return d.str(int(c & 0x1f))
	case c&0xf0 == 0x90:
		return d.array(int(c & 0x0f))
	case c&0xf0 == 0x80:
		return d.mapN(int(c & 0x0f))
	}
	switch c {
	case 0xc0:
		return nil, nil
	case 0xc2:
		return false, nil
	case 0xc3:
		return true, nil
	case 0xc4, 0xc5, 0xc6:
		n, err := d.uint(1 << (c - 0xc4))
		if err != nil {
			return nil, err
		}
		raw, err := d.read(int(n))
		if err != nil {
			return nil, err
		}
		return append([]byte(nil), raw...), nil
	case 0xc7, 0xc8, 0xc9:
		n, err := d.uint(1 << (c - 0xc7))
		if err != nil {
			return nil, err
		}
		return d.ext(int(n))
	case 0xca:
		v, err := d.uint(4)
		return jsonFloat(float64(math.Float32frombits(uint32(v)))), err
	case 0xcb:
		v, err := d.uint(8)
		return jsonFloat(math.Float64frombits(v)), err
	case 0xcc, 0xcd, 0xce, 0xcf:
		v, err := d.uint(1 << (c - 0xcc))
		if err != nil {
			return nil, err
		}
		if v <= math.MaxInt64 {
			return int64(v), nil
		}
		return v, nil
	case 0xd0:
		v, err := d.uint(1)
		return int64(int8(v)), err
	case 0xd1:
		v, err := d.uint(2)
		return int64(int16(v)), err
	case 0xd2:
		v, err := d.uint(4)
		return int64(int32(v)), err
	case 0xd3:
		v, err := d.uint(8)
		return int64(v), err
	case 0xd4, 0xd5, 0xd6, 0xd7, 0xd8:
		return d.ext(1 << (c - 0xd4))
	case 0xd9, 0xda, 0xdb:
		n, err := d.uint(1 << (c - 0xd9))
		if err != nil {
			return nil, err
		}
		return d.str(int(n))
	case 0xdc, 0xdd:
		n, err := d.uint(2 << (c - 0xdc))
		if err != nil {
			return nil, err
		}
		return d.array(int(n))
	case 0xde, 0xdf:
		n, err := d.uint(2 << (c - 0xde))
		if err != nil {
			return nil, err
		}
		return d.mapN(int(n))
	}
	return nil, fmt.Errorf("msgpack: unsupported type byte 0x%02x", c)
}

// jsonFloat returns nil for the numbers that JSON doesn't have.
func jsonFloat(f float64) any {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}
	return f
}

func (d *msgpackDecoder) str(n int) (string, error) {
	b, err := d.read(n)
	return string(b), err
}

func (d *msgpackDecoder) array(n int) ([]any, error) {
	if n > len(d.data)-d.pos {
		return nil, errShortBuffer
	}
	arr := make([]any, 0, min(n, maxPreallocated))
	for i := 0; i < n; i++ {
		v, err := d.decode()
		if err != nil {
			return nil, err
		}
		arr = append(arr, v)
	}
	return arr, nil
}

func (d *msgpackDecoder) mapN(n int) (map[string]any, error) {
	if n > len(d.data)-d.pos {
		return nil, errShortBuffer
	}
	m := make(map[string]any, min(n, maxPreallocated))
	for i := 0; i < n; i++ {
		k, err := d.decode()
		if err != nil {
			return nil, err
		}
		v, err := d.decode()
		if err != nil {
			return nil, err
		}
		// JSON keys must be strings; MAX uses integer keys for user ID maps.
		var key string
		switch kv := k.(type) {
		case string:
			key = kv
		case int64:
			key = strconv.FormatInt(kv, 10)
		case uint64:
			key = strconv.FormatUint(kv, 10)
		default:
			key = fmt.Sprint(kv)
		}
		m[key] = v
	}
	return m, nil
}

func (d *msgpackDecoder) ext(n int) (any, error) {
	t, err := d.read(1)
	if err != nil {
		return nil, err
	}
	data, err := d.read(n)
	if err != nil {
		return nil, err
	}
	if int8(t[0]) == extBigInt {
		inner := &msgpackDecoder{data: data, depth: d.depth}
		return inner.decode()
	}
	// Unknown extension: keep the raw bytes.
	return append([]byte(nil), data...), nil
}
