// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import "testing"

func TestShape(t *testing.T) {
	for data, want := range map[string]string{
		`{"chatId":7,"type":"CHAT","title":"NEWS","status":"Anna","on":true,"x":null}`: "{chatId: number, on: bool, status: string, title: string, type: CHAT, x: null}",
		`{"participants":{"123":5,"456":6},"ids":[1,2],"none":[],"to":{}}`:             "{ids: [number], none: [], participants: {<id>: number}, to: {}}",
		`{"chats":[{"status":"LEFT","phone":79001234567}]}`:                            "{chats: [{phone: number, status: LEFT}]}",
		`[[[[[[[1]]]]]]]`: "[[[[[[]]]]]]",
		`{`:               "not JSON",
	} {
		if got := Shape([]byte(data)); got != want {
			t.Errorf("%s: %s", data, got)
		}
	}
}
