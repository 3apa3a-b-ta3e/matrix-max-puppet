// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"encoding/json"
	"maps"
	"regexp"
	"slices"
	"strings"
)

var (
	constantPattern = regexp.MustCompile(`^[A-Z][A-Z_]{1,31}$`)
	idPattern       = regexp.MustCompile(`^-?[0-9]+$`)
	// constantKeys are the keys whose values say what kind of thing something is, and nothing about anyone.
	constantKeys = []string{"_type", "type", "status", "event", "action", "operation"}
)

// Shape describes JSON without what's in it: the keys and the kinds of their values. That way the log can say
// what MAX sends when the bridge doesn't know it, without messages, names and phone numbers.
func Shape(data []byte) string {
	var value any
	if json.Unmarshal(data, &value) != nil {
		return "not JSON"
	}
	var buf strings.Builder
	writeShape(&buf, "", value, 0)
	return buf.String()
}

func writeShape(buf *strings.Builder, key string, value any, depth int) {
	switch value := value.(type) {
	case nil:
		buf.WriteString("null")
	case bool:
		buf.WriteString("bool")
	case float64:
		buf.WriteString("number")
	case string:
		if slices.Contains(constantKeys, key) && constantPattern.MatchString(value) {
			buf.WriteString(value)
		} else {
			buf.WriteString("string")
		}
	case []any:
		if len(value) == 0 || depth >= 5 {
			buf.WriteString("[]")
			return
		}
		buf.WriteByte('[')
		writeShape(buf, key, value[0], depth+1)
		buf.WriteByte(']')
	case map[string]any:
		if depth >= 5 {
			buf.WriteString("{}")
			return
		}
		buf.WriteByte('{')
		keys := slices.Sorted(maps.Keys(value))
		if len(keys) > 0 && idPattern.MatchString(keys[0]) { // users by their IDs
			buf.WriteString("<id>: ")
			writeShape(buf, "", value[keys[0]], depth+1)
			keys = nil
		}
		for i, key := range keys {
			if i > 0 {
				buf.WriteString(", ")
			}
			if i == 50 {
				buf.WriteString("…")
				break
			}
			if len(key) > 40 {
				buf.WriteString("<long>: ")
			} else {
				buf.WriteString(key + ": ")
			}
			writeShape(buf, key, value[key], depth+1)
		}
		buf.WriteByte('}')
	}
}
