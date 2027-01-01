// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// sentTo waits until a number of events were sent to a room, and returns them.
func (tb *testBridge) sentTo(room, count int) (events []sentEvent) {
	tb.t.Helper()
	tb.eventually(fmt.Sprintf("%d events in room %d", count, room), func() bool {
		tb.matrix.mu.Lock()
		defer tb.matrix.mu.Unlock()
		events = slices.DeleteFunc(slices.Clone(tb.matrix.events), func(evt sentEvent) bool { return evt.room != roomID(room) })
		return len(events) >= count
	})
	return events
}

// bodies returns what has been sent to a room so far.
func (tb *testBridge) bodies(room int) []string {
	tb.matrix.mu.Lock()
	defer tb.matrix.mu.Unlock()
	return slices.Clone(tb.matrix.sent[roomID(room)])
}

func roomID(number int) id.RoomID { return id.RoomID(fmt.Sprintf("!%d:k", number)) }

// send sends a message of the user from Matrix.
func (tb *testBridge) send(room int, eventID id.EventID, content *event.MessageEventContent) {
	tb.br.QueueMatrixEvent(tb.login.Log.WithContext(context.Background()), &event.Event{
		Type: event.EventMessage, ID: eventID, RoomID: roomID(room), Sender: "@u:k", Content: event.Content{Parsed: content},
	})
}

func group(title string) map[string]any {
	return map[string]any{"type": "CHAT", "title": title, "owner": testOther, "participantsCount": 2}
}

func TestMessageID(t *testing.T) {
	for id, want := range map[networkid.MessageID]int64{makeMessageID(-7, 70): 70, "70": 70, "-7:": 0, "x": 0, "7:x": 0} {
		if got, err := parseMessageID(id); got != want || (err == nil) != (want != 0) {
			t.Errorf("%q: %d, %v", id, got, err)
		}
	}
}

// Messages with the same ID in two groups are two messages.
func TestSameMessageIDInTwoGroups(t *testing.T) {
	tb := newTestBridge(t)
	tb.max.info[7], tb.max.info[8] = group("seven"), group("eight")
	tb.connect()
	now := time.Now().UnixMilli()
	for _, chatID := range []int64{7, 8} {
		tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": chatID,
			"message": maxMessage{ID: 70, ChatID: chatID, Sender: testOther, Text: fmt.Sprintf("in %d", chatID), Time: now, Type: "USER"}})
		tb.sentTo(int(chatID-6), 1)
	}
	tb.max.push(maxclient.OpNotifMsgDelete, map[string]any{"chatId": 8, "messageIds": []int64{70}})
	tb.wants("deleted in the second group", 2, 0, "in 8", "redact $!2:k-1")
	tb.wants("still in the first one", 1, 0, "in 7")
}

// Messages that an earlier version has stored are found under their new ID.
func TestAddChatsToMessageIDs(t *testing.T) {
	old := reactionDelay
	reactionDelay = 10 * time.Millisecond
	t.Cleanup(func() { reactionDelay = old })
	tb := newTestBridge(t, 7)
	tb.max.add(7, 2)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 2)
	tb.max.answers[maxclient.OpMsgGetReactions] = []any{reactionInfo(7_000_001, "", "👍")}
	tb.max.push(maxclient.OpNotifReactionsChanged, map[string]any{"chatId": 7, "messageId": 7_000_001,
		"counters": []any{map[string]any{"reaction": "👍", "count": 1}}})
	tb.sentTo(1, 3)
	tb.client().Disconnect()
	<-tb.client().runDone

	ctx, db := context.Background(), tb.br.DB
	for _, query := range []string{
		`UPDATE message SET id = replace(id, '7:', ''), reply_to_id = CASE id WHEN '7:7000002' THEN '7000001' END`,
		`DELETE FROM kv_store WHERE key = 'max_message_ids_have_chat'`,
	} {
		if _, err := db.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if msg, err := db.Message.GetFirstPartByID(ctx, tb.login.ID, "7000001"); err != nil || msg == nil {
		t.Fatalf("the test doesn't have the old form: %v", err)
	}
	for range 2 { // the second time there's nothing left to do
		if err := tb.br.Network.Start(ctx); err != nil {
			t.Fatal(err)
		}
	}
	first, err := db.Message.GetFirstPartByID(ctx, tb.login.ID, "7:7000001")
	if err != nil || first == nil {
		t.Fatalf("first message: %v, %v", first, err)
	}
	second, err := db.Message.GetFirstPartByID(ctx, tb.login.ID, "7:7000002")
	if err != nil || second == nil || second.ReplyTo.MessageID != first.ID {
		t.Fatalf("second message: %+v, %v", second, err)
	}
	if reactions, err := db.Reaction.GetAllToMessage(ctx, tb.login.ID, first.ID); err != nil || len(reactions) != 1 {
		t.Errorf("reactions: %v, %v", reactions, err)
	}

	tb.connect()
	tb.max.push(maxclient.OpNotifMsgDelete, map[string]any{"chatId": 7, "messageIds": []int64{7_000_002}})
	tb.wants("deleted after the change", 1, 3, "redact "+string(second.MXID))
}

// Channel posts that don't say who wrote them come from the channel, in the history as well as live.
func TestChannelPosts(t *testing.T) {
	const channel = "@max_chat-7:k"
	tb := newTestBridge(t, 7)
	tb.client().main.Config.BridgeChannels = true
	tb.max.info[7] = map[string]any{"type": "CHANNEL", "title": "News", "owner": 46, "participantsCount": 5000,
		"participants": map[string]int{}, "admins": []int{46, testSelf}}
	tb.max.add(7, 1)
	tb.max.history[7][0].Sender = 0
	tb.connect()
	tb.sentTo(1, 1)
	tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7,
		"message": maxMessage{ID: 70, ChatID: 7, Text: "live", Time: time.Now().UnixMilli(), Type: "CHANNEL"}})
	for i, evt := range tb.sentTo(1, 2) {
		if evt.sender != channel {
			t.Errorf("post %d comes from %s", i, evt.sender)
		}
	}
	tb.matrix.mu.Lock()
	levels := tb.matrix.created[0].PowerLevelOverride
	tb.matrix.mu.Unlock()
	for userID, want := range map[id.UserID]int{channel: 50, "@max_46:k": 95, "@max_42:k": 50, "@u:k": 50, "@x:k": 0} {
		if got := levels.GetUserLevel(userID); got != want {
			t.Errorf("power level of %s: %d, want %d", userID, got, want)
		}
	}
	if levels.EventsDefault != 50 {
		t.Errorf("writing needs power level %d", levels.EventsDefault)
	}
	ghost, err := tb.br.GetGhostByID(context.Background(), makeChatUserID(7))
	if err != nil || ghost.Name != "News" {
		t.Errorf("ghost of the channel: %+v, %v", ghost, err)
	}

	// An earlier version showed the post as the owner's
	db := tb.br.DB
	if _, err = tb.br.GetGhostByID(context.Background(), "46"); err != nil {
		t.Fatal(err)
	}
	if _, err = db.Exec(context.Background(), `UPDATE message SET sender_id='46', sender_mxid='@max_46:k' WHERE id='7:70'`); err != nil {
		t.Fatal(err)
	}
	tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7,
		"message": maxMessage{ID: 70, ChatID: 7, Text: "edited", Time: time.Now().UnixMilli(), Type: "CHANNEL", Status: "EDITED"}})
	if evt := tb.sentTo(1, 3)[2]; evt.sender != "@max_46:k" || evt.content.AsMessage().NewContent.Body != "edited" {
		t.Errorf("edit of an old post: %s, %+v", evt.sender, evt.content.Parsed)
	}
}

// Posts in one's own channel come back without a sender as well, and aren't bridged twice.
func TestOwnChannelPost(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.matrix.puppets = true
	tb.client().main.Config.BridgeChannels = true
	tb.max.info[7] = map[string]any{"type": "CHANNEL", "title": "News", "owner": testSelf, "participants": map[string]int{}}
	tb.max.add(7, 1)
	post := map[string]any{"id": 7_000_002, "text": "mine", "time": time.Now().UnixMilli(), "type": "CHANNEL"}
	tb.max.before[maxclient.OpMsgSend] = func(req gotRequest) { // the echo comes before the answer
		post["cid"] = req["message"].(map[string]any)["cid"]
		tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7, "message": post})
		time.Sleep(100 * time.Millisecond)
	}
	tb.max.before[maxclient.OpMsgEdit] = func(gotRequest) {
		post["status"], post["text"] = "EDITED", "changed"
		tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7, "message": post})
	}
	tb.connect()
	tb.sentTo(1, 1)
	tb.send(1, "$mine", &event.MessageEventContent{MsgType: event.MsgText, Body: "mine"})
	tb.eventually("the post is stored", func() bool {
		msg, err := tb.br.DB.Message.GetPartByMXID(context.Background(), "$mine")
		return err == nil && msg != nil && msg.ID == "7:7000002"
	})
	edit := &event.MessageEventContent{MsgType: event.MsgText, Body: "changed"}
	edit.SetEdit("$mine")
	tb.send(1, "$edit", edit)
	tb.eventually("edited", func() bool { return len(tb.max.requestsFor(maxclient.OpMsgEdit)) == 1 })
	tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7,
		"message": maxMessage{ID: 7_000_003, ChatID: 7, Text: "another", Time: time.Now().UnixMilli(), Type: "CHANNEL"}})
	tb.wants("only what isn't from Matrix", 1, 1, "another")
}

func TestChatUserID(t *testing.T) {
	for _, chatID := range []int64{7, -70123} {
		if got, ok := parseChatUserID(makeChatUserID(chatID)); !ok || got != chatID {
			t.Errorf("%d became %d, %v", chatID, got, ok)
		}
	}
	if _, ok := parseChatUserID("7"); ok {
		t.Error("a user is a chat")
	}
}

// In a dialog, MAX may only say how many reactions of each kind there are.
func TestReactionsInDialog(t *testing.T) {
	old := reactionDelay
	reactionDelay = 10 * time.Millisecond
	t.Cleanup(func() { reactionDelay = old })
	const self, other = "@max_42:k", "@max_45:k"
	for _, tc := range []struct {
		name   string
		answer any
		want   map[id.UserID]string
	}{
		{"own, set on the phone", reactionInfo(7_000_001, "🔥", "🔥"), map[id.UserID]string{self: "🔥"}},
		{"the other's", reactionInfo(7_000_001, "", "🔥"), map[id.UserID]string{other: "🔥"}},
		{"both", reactionInfo(7_000_001, "🔥", "🔥", "😀"), map[id.UserID]string{self: "🔥", other: "😀"}},
		{"not known whose", "server.error", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newTestBridge(t, 7)
			tb.max.add(7, 1)
			tb.max.answers[maxclient.OpMsgGetReactions] = []any{tc.answer}
			tb.connect()
			tb.expect("new room", 7, 0, 1, 1)
			tb.max.push(maxclient.OpNotifReactionsChanged, map[string]any{"chatId": 7, "messageId": 7_000_001,
				"counters": []any{map[string]any{"reaction": "🔥", "count": 1}}})
			tb.eventually("asked for the reactions", func() bool { return len(tb.max.requestsFor(maxclient.OpMsgGetReactions)) == 1 })
			tb.sentTo(1, 1+len(tc.want))
			time.Sleep(50 * time.Millisecond)
			got := map[id.UserID]string{}
			for _, evt := range tb.sentTo(1, 1)[1:] {
				got[evt.sender] = evt.content.Parsed.(*event.ReactionEventContent).RelatesTo.Key
			}
			if len(got) != len(tc.want) || got[self] != tc.want[self] || got[other] != tc.want[other] {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestMentionsFromMAX(t *testing.T) {
	tb := newTestBridge(t)
	tb.max.info[7] = group("group")
	tb.connect()
	mention := func(from, userID int) map[string]any {
		return map[string]any{"type": "USER_MENTION", "from": from, "length": 2, "entityId": userID}
	}
	msg := maxMessage{ID: 70, ChatID: 7, Sender: 46, Text: "Me It", Time: time.Now().UnixMilli(), Type: "USER",
		Elements: []map[string]any{mention(0, testSelf), mention(3, testOther)}}
	tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7, "message": msg})
	content := tb.sentTo(1, 1)[0].content.AsMessage()
	if want := `<a href="https://matrix.to/#/@u:k">Me</a> <a href="https://matrix.to/#/@max_45:k">It</a>`; content.FormattedBody != want {
		t.Errorf("got %s, want %s", content.FormattedBody, want)
	}
	if want := []id.UserID{"@u:k", "@max_45:k"}; !slices.Equal(content.Mentions.UserIDs, want) {
		t.Errorf("mentions: %v, want %v", content.Mentions.UserIDs, want)
	}

	forward := maxMessage{ID: 71, ChatID: 7, Sender: 46, Time: time.Now().UnixMilli(), Type: "USER"}
	tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7, "message": map[string]any{
		"id": forward.ID, "sender": 46, "time": forward.Time, "type": "USER", "text": "", "link": map[string]any{"type": "FORWARD", "message": msg},
	}})
	content = tb.sentTo(1, 2)[1].content.AsMessage()
	if len(content.Mentions.UserIDs) > 0 || !strings.Contains(content.FormattedBody, "@u:k") {
		t.Errorf("forwarded: %+v, mentions %v", content.FormattedBody, content.Mentions)
	}
}

func TestMentionsToMAX(t *testing.T) {
	tb := newTestBridge(t)
	tb.max.info[7] = group("group")
	tb.connect()
	tb.max.say(7)
	tb.expect("new room", 7, 0, 1, 1)
	// Another user of the bridge in the same group
	ctx := tb.login.Log.WithContext(context.Background())
	user, err := tb.br.GetUserByMXID(ctx, "@v:k")
	if err != nil {
		t.Fatal(err)
	}
	login, err := user.NewLogin(ctx, &database.UserLogin{ID: "46", Metadata: &UserLoginMetadata{DeviceID: "e"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = tb.br.DB.UserPortal.GetOrCreate(ctx, login.UserLogin, networkid.PortalKey{ID: makePortalID(7)}); err != nil {
		t.Fatal(err)
	}
	html := ""
	for _, userID := range []string{"@max_45:k", "@v:k", "@u:k", "@max_chat-7:k", "@stranger:k"} {
		html += fmt.Sprintf(`<a href="https://matrix.to/#/%s">xx</a> `, userID)
	}
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: "x", Format: event.FormatHTML, FormattedBody: html}
	// MAX says no to the first one
	tb.max.answers[maxclient.OpMsgSend] = []any{"proto.payload", map[string]any{"chatId": 7, "message": map[string]any{"id": 99, "time": 1}}}
	tb.send(1, "$1", content)
	tb.eventually("sent again without mentions", func() bool { return len(tb.max.requestsFor(maxclient.OpMsgSend)) == 2 })
	var got []string
	requests := tb.max.requestsFor(maxclient.OpMsgSend)
	first, second := requests[0]["message"].(map[string]any), requests[1]["message"].(map[string]any)
	for _, el := range first["elements"].([]any) {
		el := el.(map[string]any)
		got = append(got, fmt.Sprintf("%v %v+%v %.0f", el["type"], el["from"], el["length"], el["entityId"]))
	}
	if want := []string{"USER_MENTION 0+2 45", "USER_MENTION 3+2 46", "USER_MENTION 6+2 42"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if len(second["elements"].([]any)) != 0 || second["cid"] != first["cid"] || second["text"] != "xx xx xx xx xx" {
		t.Errorf("second attempt: %v", second)
	}
}
