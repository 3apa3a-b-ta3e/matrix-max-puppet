// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"encoding/json"
	"testing"
	"time"
)

func TestIntUnmarshal(t *testing.T) {
	var v struct {
		A Int `json:"a"`
		B Int `json:"b"`
		C Int `json:"c"`
	}
	if err := json.Unmarshal([]byte(`{"a": 115012345678901234, "b": "42", "c": null}`), &v); err != nil {
		t.Fatal(err)
	}
	if v.A != 115012345678901234 || v.B != 42 || v.C != 0 {
		t.Errorf("got %+v", v)
	}
}

func TestParseMessageEvent(t *testing.T) {
	payload := []byte(`{
		"chatId": -68123456789,
		"message": {
			"id": "115012345678901234",
			"sender": 1234567,
			"text": "привет",
			"time": 1764200000000,
			"type": "USER",
			"cid": 1764199999000,
			"status": "EDITED",
			"elements": [{"type": "STRONG", "from": 0, "length": 6}],
			"attaches": [
				{"_type": "PHOTO", "baseUrl": "https://i.oneme.ru/i?r=abc", "width": 800, "height": 600, "photoId": 5, "photoToken": "t"},
				{"_type": "FILE", "fileId": 77, "name": "doc.pdf", "size": 1000, "token": "x"},
				{"_type": "CONTROL", "event": "add", "userIds": [1, "2"]}
			],
			"link": {"type": "REPLY", "chatId": -68123456789, "message": {"id": 1, "sender": 2, "text": "q", "time": 1, "type": "USER"}},
			"reactionInfo": {"totalCount": 2, "counters": [{"count": 2, "reaction": "👍"}], "yourReaction": "👍"}
		}
	}`)
	msg, err := ParseMessageEvent(payload)
	if err != nil {
		t.Fatal(err)
	}
	if msg.ChatID != -68123456789 || msg.ID != 115012345678901234 || msg.Status != MessageStatusEdited {
		t.Errorf("unexpected message: %+v", msg)
	}
	if len(msg.Attaches) != 3 || msg.Attaches[0].Type != AttachPhoto || msg.Attaches[1].FileID != 77 || msg.Attaches[2].UserIDs[1] != 2 {
		t.Errorf("unexpected attaches: %+v", msg.Attaches)
	}
	if msg.Link == nil || msg.Link.Message.ID != 1 || msg.ReactionInfo.YourReaction != "👍" {
		t.Errorf("unexpected link or reactions")
	}
}

func TestUserNames(t *testing.T) {
	u := User{
		ID:    1,
		Phone: 79991234567,
		Names: []Name{{FirstName: "Иван", LastName: "Петров", Type: "ONEME"}},
	}
	if u.FullName() != "Иван Петров" || u.PhoneString() != "+79991234567" {
		t.Errorf("got %q %q", u.FullName(), u.PhoneString())
	}
}

func TestChatParticipants(t *testing.T) {
	var chat Chat
	if err := json.Unmarshal([]byte(`{"id": 5, "type": "CHAT", "owner": 1, "admins": [2], "participants": {"1": 0, "3": 0, "2": 0}}`), &chat); err != nil {
		t.Fatal(err)
	}
	ids := chat.ParticipantIDs()
	if len(ids) != 3 || ids[0] != 1 || ids[2] != 3 {
		t.Errorf("got %v", ids)
	}
	if !chat.IsAdmin(1) || !chat.IsAdmin(2) || chat.IsAdmin(3) {
		t.Error("wrong admin detection")
	}
}

func TestDialogID(t *testing.T) {
	a, b := int64(1234567), int64(7654321)
	id := DialogID(a, b)
	if DialogID(b, a) != id || id^a != b {
		t.Error("dialog ID should be symmetric and reversible")
	}
}

func TestReactionEventNormalize(t *testing.T) {
	var evt ReactionEvent
	payload := `{"chatId":1,"messageId":"2","reactionInfo":{"totalCount":2,"counters":[{"count":2,"reaction":"👍"}],"yourReaction":"👍"}}`
	if err := json.Unmarshal([]byte(payload), &evt); err != nil {
		t.Fatal(err)
	}
	evt.Normalize()
	if evt.TotalCount != 2 || len(evt.Counters) != 1 || evt.Counters[0].Reaction != "👍" || evt.MessageID != 2 {
		t.Fatalf("unexpected event: %+v", evt)
	}
}

func TestQRExpiry(t *testing.T) {
	now := time.UnixMilli(1_800_000_000_000)
	for _, tc := range []struct {
		qr   QRCode
		want time.Duration
	}{
		{QRCode{ExpiresAt: now.Add(45 * time.Second).UnixMilli(), TTL: 90_000}, 45 * time.Second},
		{QRCode{TTL: 90_000}, 90 * time.Second},
		{QRCode{TTL: 60}, time.Minute}, // not milliseconds
		{QRCode{}, time.Minute},
	} {
		qr := tc.qr
		qr.fillExpiry(now)
		if got := qr.Expiry().Sub(now); got != tc.want {
			t.Errorf("%+v: expires in %s, want %s", tc.qr, got, tc.want)
		}
	}
}
