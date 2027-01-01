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
	"fmt"
	"regexp"
	"strings"
)

// Logs get pasted into issues and chats, so nothing that gives access to an account goes in them:
// the payloads of the login requests are left out, and tokens and the like are replaced in the
// others, as is the query of links (MAX's media links carry their access rights there). Message
// texts, names and phone numbers do remain in trace logs.

// unloggedOpcodes are the requests whose payloads (both ways) are never logged.
var unloggedOpcodes = map[Opcode]bool{
	OpAuthRequest:            true,
	OpAuth:                   true,
	OpAuthConfirm:            true,
	OpAuthLoginCheckPassword: true,
	OpGetQR:                  true,
	OpGetQRStatus:            true,
	OpLoginByQR:              true,
}

const redacted = "[redacted]"

// payloadForLog returns a payload as it may be logged.
func payloadForLog(opcode Opcode, payload []byte) json.RawMessage {
	if len(payload) == 0 {
		return json.RawMessage("null")
	}
	leftOut := func(why string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`"[%s, %d bytes]"`, why, len(payload)))
	}
	if unloggedOpcodes[opcode] {
		return leftOut("left out")
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber() // message IDs don't fit in a float
	var val any
	if err := dec.Decode(&val); err != nil {
		return leftOut("invalid JSON")
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(redactValue(val)); err != nil {
		return leftOut("can't be encoded")
	}
	return bytes.TrimSpace(buf.Bytes())
}

func redactValue(val any) any {
	switch val := val.(type) {
	case map[string]any:
		for key, item := range val {
			if item != nil && isSecretKey(key) {
				val[key] = redacted
			} else {
				val[key] = redactValue(item)
			}
		}
	case []any:
		for i, item := range val {
			val[i] = redactValue(item)
		}
	case string:
		return hideQueries(val)
	}
	return val
}

func isSecretKey(key string) bool {
	key = strings.ToLower(key)
	for _, part := range []string{"token", "password", "secret", "verifycode", "trackid", "qrlink"} {
		if strings.Contains(key, part) {
			return true
		}
	}
	return false
}

var linkWithQuery = regexp.MustCompile(`(https?://[^\s"?]*)\?[^\s"]*`)

// quotedLinkWithQuery also finds malformed links (with spaces, for example), which errors quote.
var quotedLinkWithQuery = regexp.MustCompile(`("(?:[^"\\?]|\\.)*://(?:[^"\\?]|\\.)*)\?(?:[^"\\]|\\.)*"`)

// hideQueries removes the query from the links in a text.
func hideQueries(text string) string {
	if !strings.Contains(text, "?") {
		return text
	}
	return linkWithQuery.ReplaceAllString(text, "$1?"+redacted)
}

// linklessError is an error whose text has no link queries: Go's HTTP errors quote the whole URL.
type linklessError struct {
	text string
	err  error
}

func (e *linklessError) Error() string { return e.text }
func (e *linklessError) Unwrap() error { return e.err }

func withoutQueries(err error) error {
	if err == nil {
		return nil
	}
	text := quotedLinkWithQuery.ReplaceAllString(err.Error(), `$1?`+redacted+`"`)
	if text = hideQueries(text); text != err.Error() {
		return &linklessError{text: text, err: err}
	}
	return err
}
