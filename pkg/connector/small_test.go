// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/event"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

func TestOwnEdits(t *testing.T) {
	var own ownEdits
	check := func(what string, got, want bool) {
		t.Helper()
		if got != want {
			t.Errorf("%s: %v", what, got)
		}
	}
	check("nothing was edited", own.isEcho("7:1", "a"), false)
	own.expect("7:1", "a")
	own.expect("7:1", "b  c\n")
	check("an edit from the phone", own.isEcho("7:1", "x"), false)
	check("another message", own.isEcho("7:2", "a"), false)
	check("the first echo", own.isEcho("7:1", "a"), true)
	check("the same again from the phone", own.isEcho("7:1", "a"), false)
	check("the second echo, with other white space", own.isEcho("7:1", "b c"), true)
	failed := own.expect("7:1", "d")
	failed()
	check("after a failed edit", own.isEcho("7:1", "d"), false)
	own.expect("7:1", "e")
	own.edits[0].time = time.Now().Add(-2 * editEchoWindow)
	check("much later", own.isEcho("7:1", "e"), false)
	if len(own.edits) != 0 {
		t.Errorf("%d are left", len(own.edits))
	}
}

func TestParseIdentifier(t *testing.T) {
	for identifier, want := range map[string]any{
		"+79001234567":         "+79001234567",
		" +7 (900) 123-45-67 ": "+79001234567",
		"tel:+79001234567":     "+79001234567",
		"tel:89001234567":      "+79001234567",
		"79001234567":          "+79001234567",
		"89001234567":          "+79001234567",
		"8 900 123 45 67":      "+79001234567",
		"8 (900) 123-45-67":    "+79001234567",
		"9001234567":           "+79001234567",
		"+84912345678":         "+84912345678", // not a Russian one
		"+375 29 123-45-67":    "+375291234567",
		"123456":               int64(123456),
		"id:123456":            int64(123456),
		"id:9001234567":        int64(9001234567),
		"78001234567":          int64(78001234567), // a landline or freephone number, which MAX hasn't
		"":                     nil,
		"-5":                   nil,
		"id:":                  nil,
		"Anna":                 nil,
	} {
		phone, userID, err := parseIdentifier(identifier)
		switch want := want.(type) {
		case string:
			if phone != want || err != nil {
				t.Errorf("%q: %q, %d, %v", identifier, phone, userID, err)
			}
		case int64:
			if userID != want || phone != "" || err != nil {
				t.Errorf("%q: %q, %d, %v", identifier, phone, userID, err)
			}
		default:
			if err == nil {
				t.Errorf("%q: %q, %d", identifier, phone, userID)
			}
		}
	}
}

// The list has the address book, and not everyone the bridge has heard of.
func TestContactList(t *testing.T) {
	tb := newTestBridge(t)
	if _, err := tb.client().GetContactList(context.Background()); !errors.Is(err, bridgev2.ErrNotLoggedIn) {
		t.Errorf("before the login: %v", err)
	}
	tb.connect()
	tb.client().cacheUser(&maxclient.User{ID: 77})
	list, err := tb.client().GetContactList(context.Background())
	if err != nil || len(list) != 1 || list[0].UserID != makeUserID(testOther) {
		t.Errorf("%d contacts, %v", len(list), err)
	}
}

func TestValidateConnection(t *testing.T) {
	for _, tc := range []struct {
		config ConnectionConfig
		want   string
	}{
		{ConnectionConfig{}, ""},
		{ConnectionConfig{WebSocketURL: "wss://api.oneme.ru/websocket", Origin: "https://web.max.ru", Timezone: "Asia/Yekaterinburg", PingIntervalSeconds: 30}, ""},
		{ConnectionConfig{PingIntervalSeconds: -1}, "network.connection.ping_interval_seconds: -1 isn't between"},
		{ConnectionConfig{PingIntervalSeconds: 3600}, "ping_interval_seconds"},
		{ConnectionConfig{WebSocketURL: "https://api.oneme.ru"}, "network.connection.websocket_url: "},
		{ConnectionConfig{WebSocketURL: "api.oneme.ru/websocket"}, "websocket_url"},
		{ConnectionConfig{Origin: "web.max.ru"}, "network.connection.origin: "},
		{ConnectionConfig{Timezone: "Moscow"}, "network.connection.timezone: "},
		{ConnectionConfig{Proxy: "ftp://x"}, "network.connection.proxy: "},
	} {
		err := (&MaxConnector{Config: Config{Connection: tc.config}}).ValidateConfig()
		if (err == nil) != (tc.want == "") || err != nil && !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: %v", tc.config, err)
		}
	}
}

func TestExplainLength(t *testing.T) {
	refused := &maxclient.Error{Code: "proto.payload"}
	long := strings.Repeat("😀", maxTextLength/2+1)
	if err := explainLength(refused, long); !strings.Contains(err.Error(), "too long (4002 of 4000 characters)") || !errors.Is(err, refused) {
		t.Error(err)
	}
	for _, err := range []error{errors.New("connection closed"), maxclient.ErrClosed} {
		if got := explainLength(err, long); got != err {
			t.Errorf("%v became %v", err, got)
		}
	}
	if got := explainLength(refused, long[4:]); got != error(refused) {
		t.Errorf("a shorter text: %v", got)
	}
}

// Reading an older message doesn't mark the newer ones as read.
func TestReadReceipt(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	time.Sleep(5 * time.Millisecond)
	second := tb.max.say(7)
	tb.sentTo(1, 2)
	portal, err := tb.br.GetExistingPortalByKey(context.Background(), tb.client().makePortalKey(7, maxclient.ChatTypeDialog))
	if err != nil || portal == nil {
		t.Fatal(err)
	}
	read := func(number int64) (messageID, mark int64) {
		t.Helper()
		msg, err := tb.br.DB.Message.GetLastPartByID(context.Background(), portal.Receiver, makeMessageID(7, 7_000_000+number))
		if err != nil || msg == nil {
			t.Fatalf("no message %d: %v", number, err)
		}
		if err = tb.client().HandleMatrixReadReceipt(context.Background(), &bridgev2.MatrixReadReceipt{Portal: portal, ExactMessage: msg}); err != nil {
			t.Fatal(err)
		}
		requests := tb.max.requestsFor(maxclient.OpChatMark)
		last := requests[len(requests)-1]
		return int64(last["messageId"].(float64)), int64(last["mark"].(float64))
	}
	if id, mark := read(1); id != 7_000_001 || mark >= int64(second.Time) {
		t.Errorf("the first message: %d, %d, while the second is from %d", id, mark, second.Time)
	}
	if id, mark := read(2); id != 7_000_002 || mark < int64(second.Time) {
		t.Errorf("the last message: %d, %d, while it is from %d", id, mark, second.Time)
	}
}

// An edit that MAX refused has no echo, so the same one made on the phone afterwards is bridged.
func TestEditAfterRefusedEdit(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.matrix.puppets = true // nobody else can edit what the user sent
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	tb.send(1, "$own", &event.MessageEventContent{MsgType: event.MsgText, Body: "one"})
	tb.eventually("sent", func() bool { return len(tb.max.requestsFor(maxclient.OpMsgSend)) == 1 })
	tb.max.mu.Lock()
	sent := tb.max.history[7][1]
	tb.max.answers[maxclient.OpMsgEdit] = []any{"edit.refused"}
	tb.max.mu.Unlock()
	edit := &event.MessageEventContent{MsgType: event.MsgText, Body: "* two", NewContent: &event.MessageEventContent{MsgType: event.MsgText, Body: "two"},
		RelatesTo: &event.RelatesTo{Type: event.RelReplace, EventID: "$own"}}
	tb.send(1, "$edit", edit)
	tb.eventually("refused", func() bool {
		tb.matrix.mu.Lock()
		defer tb.matrix.mu.Unlock()
		return strings.Contains(tb.matrix.refused["$edit"], "edit.refused")
	})
	sent.Status, sent.Text = "EDITED", "two"
	tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7, "message": sent})
	tb.eventually("bridged", func() bool { return strings.Contains(strings.Join(tb.bodies(1), "\n"), "edit $own: two") })
}
