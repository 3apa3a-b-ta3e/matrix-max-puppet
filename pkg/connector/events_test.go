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
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// room returns what was sent to a room, by the number of the room (in the order they were made).
func (tb *testBridge) room(number int) []string {
	tb.matrix.mu.Lock()
	defer tb.matrix.mu.Unlock()
	return slices.Clone(tb.matrix.sent[id.RoomID(fmt.Sprintf("!%d:k", number))])
}

// wants waits until the last messages in a room are the given ones, and nothing follows them.
func (tb *testBridge) wants(what string, number, after int, want ...string) {
	tb.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for len(tb.room(number)) < after+len(want) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	if got := tb.room(number); !slices.Equal(got[min(after, len(got)):], want) {
		tb.t.Fatalf("%s: got %q, want %q", what, got[min(after, len(got)):], want)
	}
}

// A new room gets the latest messages of the chat, however old they are.
func TestHistoryOfNewRoom(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.age = 30 * 24 * time.Hour
	tb.max.add(7, 180)
	tb.connect()
	_, notices := tb.expect("new room", 7, 0, 131, 180)
	if len(notices) > 0 {
		t.Errorf("notices: %q", notices)
	}
	if got := len(tb.max.requestsFor(maxclient.OpChatHistory)); got != 1 {
		t.Errorf("%d history requests for 50 messages", got)
	}
}

func TestFetchLatest(t *testing.T) {
	const start = 1_700_000_000_000
	for _, inclusive := range []bool{false, true} {
		for _, pageSize := range []int{100, 30} {
			for _, tc := range []struct{ count, sameTime, limit int }{
				{0, 1, 50}, {1, 1, 50}, {50, 1, 50}, {51, 1, 50}, {400, 1, 50}, {400, 1, 250}, {250, 1, 250}, {400, 3, 50}, {7, 7, 50},
			} {
				var msgs []maxMessage
				for i := range tc.count {
					msgs = append(msgs, maxMessage{ID: int64(i + 1), Time: start + int64(i/tc.sameTime)*1000})
				}
				f := &fakeHistory{msgs: msgs, inclusive: inclusive, pageSize: pageSize}
				got, more, err := fetchLatest(context.Background(), f, 1, 0, tc.limit)
				name := fmt.Sprintf("%+v, inclusive %v, page %d", tc, inclusive, pageSize)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				want := min(tc.count, tc.limit)
				if len(got) != want || tc.count > tc.limit && !more {
					t.Errorf("%s: got %d messages, want %d; more = %v", name, len(got), want, more)
					continue
				}
				for i, msg := range got {
					if int(msg.ID) != tc.count-want+1+i {
						t.Errorf("%s: message %d is %d", name, i, msg.ID)
						break
					}
				}
			}
		}
	}
}

// Chats beyond the sync limit are caught up on as well if they got messages.
func TestCatchUpBeyondSyncLimit(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(10, 1)
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("listed chat", 7, 0, 1, 1)
	tb.max.say(8)
	n, _ := tb.expect("chat 8", 8, 0, 1, 1)
	tb.eventually("synced", func() bool {
		login, err := tb.br.DB.UserLogin.GetByID(context.Background(), tb.login.ID)
		return err == nil && login.Metadata.(*UserLoginMetadata).ChatsSync > 0
	})

	tb.client().Disconnect()
	<-tb.client().runDone
	tb.max.add(8, 3)
	tb.max.add(9, 2) // had no room yet
	tb.max.add(7, 1) // the newest one, as in MAX's list
	tb.connect()
	tb.expect("missed in chat 8", 8, n, 2, 4)
	tb.expect("missed in chat 9", 9, 0, 1, 2)
	time.Sleep(50 * time.Millisecond)
	if tb.matrix.mu.Lock(); tb.matrix.rooms != 3 {
		t.Errorf("%d rooms, want 3: chat 10 got nothing new", tb.matrix.rooms)
	}
	tb.matrix.mu.Unlock()
}

// The time up to which chats are synced stays when they could not be synced.
func TestSyncMarker(t *testing.T) {
	tb := newTestBridge(t, 7)
	last := tb.max.add(7, 1)
	saved := func() int64 {
		login, err := tb.br.DB.UserLogin.GetByID(context.Background(), tb.login.ID)
		if err != nil {
			t.Fatal(err)
		}
		return login.Metadata.(*UserLoginMetadata).ChatsSync
	}
	tb.connect()
	tb.eventually("synced", func() bool { return saved() == last.Time+1 }) // as in the login response

	tb.client().Disconnect()
	tb.max.add(8, 2)
	tb.max.add(7, 1)
	tb.max.mu.Lock()
	tb.max.listFails = true
	tb.max.mu.Unlock()
	tb.connect()
	tb.expect("the listed chat", 7, 0, 1, 2)
	time.Sleep(200 * time.Millisecond)
	if got := saved(); got != last.Time+1 {
		t.Errorf("moved on by %d ms without the other chats", got-last.Time-1)
	}
	tb.client().Disconnect()
	tb.max.mu.Lock()
	tb.max.listFails = false
	tb.max.mu.Unlock()
	tb.connect()
	tb.expect("the other chat", 8, 0, 1, 2)
}

// A chat whose handling has to wait for MAX doesn't hold up the others, and keeps its order.
func TestSlowChat(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)
	tb.max.say(8)
	n8, _ := tb.expect("other room", 8, 0, 1, 1)
	// Forget what kind of chat it is, so that the bridge has to ask for it
	tb.client().chatCacheLock.Lock()
	delete(tb.client().chatCache, 8)
	tb.client().chatCacheLock.Unlock()
	slow := make(chan struct{})
	tb.max.mu.Lock()
	tb.max.held[8] = slow
	tb.max.mu.Unlock()
	for range 5 {
		tb.max.say(8)
	}
	tb.max.say(7)
	tb.expect("while chat 8 waits", 7, n, 2, 2)
	close(slow)
	tb.expect("after that", 8, n8, 2, 6)
}

// When events have to be dropped, the bridge reconnects and catches up.
func TestTooManyEvents(t *testing.T) {
	old := maxQueuedEvents
	maxQueuedEvents = 10
	tb := newTestBridge(t, 7)
	t.Cleanup(func() { maxQueuedEvents = old }) // before the bridge has stopped, which doesn't read it
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	tb.max.say(8)
	n, _ := tb.expect("chat 8", 8, 0, 1, 1)

	tb.client().chatCacheLock.Lock()
	delete(tb.client().chatCache, 8)
	tb.client().chatCacheLock.Unlock()
	slow := make(chan struct{})
	tb.max.mu.Lock()
	tb.max.held[8] = slow
	logins := tb.max.logins
	tb.max.mu.Unlock()
	for range 40 {
		tb.max.say(8)
	}
	tb.max.add(7, 1)
	tb.eventually("reconnected", func() bool {
		tb.max.mu.Lock()
		defer tb.max.mu.Unlock()
		if tb.max.logins > logins && tb.max.held[8] != nil {
			delete(tb.max.held, 8)
			close(slow)
		}
		return tb.max.held[8] == nil
	})
	tb.expect("everything", 8, n, 2, 41)
}

// Many reactions to a message need one request.
// reactionInfo is MAX's answer about the reactions on a message.
func reactionInfo(msgID int64, own string, all ...string) map[string]any {
	var counters []any
	for _, emoji := range all {
		counters = append(counters, map[string]any{"reaction": emoji, "count": 1})
	}
	info := map[string]any{"counters": counters, "totalCount": len(all)}
	if own != "" {
		info["yourReaction"] = own
	}
	return map[string]any{"messagesReactions": map[string]any{strconv.FormatInt(msgID, 10): info}}
}

func TestReactionBurst(t *testing.T) {
	old := reactionDelay
	reactionDelay = 200 * time.Millisecond
	t.Cleanup(func() { reactionDelay = old })
	tb := newTestBridge(t, 7)
	msg := tb.max.add(7, 1)
	tb.max.answers[maxclient.OpMsgGetReactions] = []any{reactionInfo(msg.ID, "", "👍")}
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)
	for i := range 30 {
		tb.max.push(maxclient.OpNotifReactionsChanged, map[string]any{"chatId": 7, "messageId": msg.ID,
			"counters": []any{map[string]any{"reaction": "👍", "count": i%2 + 1}}})
	}
	tb.wants("reactions", 1, n, "m.reaction")
	if got := len(tb.max.requestsFor(maxclient.OpMsgGetDetailedReactions)); got != 1 {
		t.Errorf("%d requests for a burst of reactions", got)
	}
}

func TestReactionUpdateMerge(t *testing.T) {
	var q reactionQueue
	if !q.add(&reactionUpdate{chatID: 1, msgID: 2, source: "chat_update"}) {
		t.Error("the first one isn't the first")
	}
	q.add(&reactionUpdate{chatID: 1, msgID: 2, ownKnown: true, ownReaction: "❤️", countersKnown: true,
		counters: []maxclient.ReactionCounter{{Reaction: "❤️", Count: 1}}})
	if q.add(&reactionUpdate{chatID: 1, msgID: 2, countersKnown: true, source: "last"}) {
		t.Error("the third one is the first")
	}
	got := q.take(1, 2)
	if !got.countersKnown || len(got.counters) != 0 || !got.ownKnown || got.ownReaction != "❤️" || got.source != "last" {
		t.Errorf("merged: %+v", got)
	}
	if !q.add(&reactionUpdate{chatID: 1, msgID: 2}) {
		t.Error("not taken")
	}
}

// Editing a caption in MAX neither needs the media again nor loses it.
func TestEditCaptionInMAX(t *testing.T) {
	var downloads atomic.Int32
	var gone atomic.Bool
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gone.Load() {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		downloads.Add(1)
		w.Header().Set("Content-Type", "application/x-unknown") // no file name extension
		_, _ = w.Write([]byte(strings.Trim(r.URL.Path, "/")))
	}))
	defer media.Close()
	photo := func(number int) map[string]any {
		return map[string]any{"_type": "PHOTO", "photoId": number, "baseUrl": fmt.Sprintf("%s/p%d?sig=%d", media.URL, number, time.Now().UnixNano())}
	}
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)
	edit := func(msg maxMessage, text string, attaches ...map[string]any) {
		msg.Status, msg.Text, msg.Attaches = "EDITED", text, attaches
		tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7, "message": msg})
	}

	one := tb.max.say(7, photo(1))
	tb.wants("a photo", 1, n, "7-2 mxc://k/1-p1")
	ev := func(i int) string { return fmt.Sprintf("$!1:k-%d", i) }
	first := ev(n + 1)
	n++
	gone.Store(true)
	edit(one, "new caption", photo(1))
	tb.wants("its caption", 1, n, "edit "+first+": new caption mxc://k/1-p1")
	n++
	edit(one, "", photo(1))
	tb.wants("no caption", 1, n, "edit "+first+": photo mxc://k/1-p1")
	n++

	// Another photo that can't be fetched: what is there stays
	edit(one, "other", photo(2))
	tb.wants("a photo that is gone", 1, n)
	gone.Store(false)
	edit(one, "other", photo(2))
	tb.wants("another photo", 1, n, "edit "+first+": other mxc://k/2-p2")
	n++

	// Several photos: only what changes is sent
	album := tb.max.say(7, photo(3), photo(4))
	tb.wants("an album", 1, n, "7-3", "photo mxc://k/3-p3", "photo mxc://k/4-p4")
	text, p3, p4 := ev(n+1), ev(n+2), ev(n+3)
	n += 3
	gone.Store(true)
	edit(album, "both", photo(3), photo(4))
	tb.wants("the album's text", 1, n, "edit "+text+": both")
	n++
	edit(album, "both", photo(4))
	tb.wants("without the first photo", 1, n, "edit "+p4+": both mxc://k/4-p4", "redact "+text, "redact "+p3)
	if got := downloads.Load(); got != 4 {
		t.Errorf("%d downloads of 4 photos", got)
	}
}

func TestMatchEdit(t *testing.T) {
	media := func(url string) *event.MessageEventContent {
		return &event.MessageEventContent{MsgType: event.MsgImage, Body: "photo", URL: id.ContentURIString(url)}
	}
	part := func(partID string, meta *MessageMetadata) *database.Message {
		return &database.Message{PartID: networkid.PartID(partID), Metadata: meta}
	}
	text := func() *bridgev2.ConvertedMessagePart {
		return &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: &event.MessageEventContent{MsgType: event.MsgText, Body: "text"}}
	}
	a, b := &MessageMetadata{Attach: "PHOTO:1", Media: media("a")}, &MessageMetadata{Attach: "PHOTO:2", Media: media("b")}
	photo := func(partID string, meta *MessageMetadata) *bridgev2.ConvertedMessagePart {
		p := &bridgev2.ConvertedMessagePart{ID: networkid.PartID(partID), Type: event.EventMessage, Content: media("new")}
		if meta.Media == nil {
			p.Content = &event.MessageEventContent{MsgType: event.MsgNotice, Body: "failed"}
		}
		p.DBMetadata = &MessageMetadata{Attach: meta.Attach, Media: meta.Media}
		return p
	}
	gone := &MessageMetadata{Attach: "PHOTO:1"}
	for name, tc := range map[string]struct {
		existing []*database.Message
		parts    []*bridgev2.ConvertedMessagePart
		want     string
	}{
		"text added to an album": {
			existing: []*database.Message{part("", a), part("1", b)},
			parts:    []*bridgev2.ConvertedMessagePart{text(), photo("1", a), photo("2", b)},
			want:     `modified:"" text`,
		},
		"a photo added": {
			existing: []*database.Message{part("", &MessageMetadata{}), part("1", a)},
			parts:    []*bridgev2.ConvertedMessagePart{text(), photo("1", a), photo("2", b)},
			want:     `modified:"" text added:"2" photo`,
		},
		"an old message": {
			existing: []*database.Message{part("", &MessageMetadata{}), part("1", &MessageMetadata{})},
			parts:    []*bridgev2.ConvertedMessagePart{text(), photo("1", gone)},
			want:     `modified:"" text`,
		},
		"an old photo with a caption that is gone": {
			existing: []*database.Message{part("", &MessageMetadata{})},
			parts:    []*bridgev2.ConvertedMessagePart{text(), photo("1", gone)},
			want:     "nothing",
		},
		"a photo that could not be bridged before": {
			existing: []*database.Message{part("", gone)},
			parts:    []*bridgev2.ConvertedMessagePart{photo("", a)},
			want:     `modified:"" photo`,
		},
		"the first photo removed": {
			existing: []*database.Message{part("", a), part("1", b)},
			parts:    []*bridgev2.ConvertedMessagePart{photo("", b)},
			want:     `deleted:""`,
		},
	} {
		known := map[string]*MessageMetadata{}
		for _, msg := range tc.existing {
			if meta := messageMeta(msg); meta.Attach != "" {
				known[meta.Attach] = meta
			}
		}
		edit := matchEdit(tc.existing, tc.parts, known)
		got := "nothing"
		if edit != nil {
			var out []string
			for _, p := range edit.ModifiedParts {
				out = append(out, fmt.Sprintf("modified:%q %s", p.Part.PartID, p.Content.Body))
			}
			if edit.AddedParts != nil {
				for _, p := range edit.AddedParts.Parts {
					out = append(out, fmt.Sprintf("added:%q %s", p.ID, p.Content.Body))
				}
			}
			for _, p := range edit.DeletedParts {
				out = append(out, fmt.Sprintf("deleted:%q", p.PartID))
			}
			got = strings.Join(out, " ")
		}
		if got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
}

// Edits from Matrix are converted like new messages.
func TestEditFromMatrix(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.connect()
	for _, tc := range []struct {
		name    string
		content event.MessageEventContent
		text    string
		media   bool
		err     bool
	}{
		{name: "text", content: event.MessageEventContent{MsgType: event.MsgText, Body: "new"}, text: "new"},
		{name: "emote", content: event.MessageEventContent{MsgType: event.MsgEmote, Body: "waves"}, text: "* waves"},
		{name: "photo", content: event.MessageEventContent{MsgType: event.MsgImage, Body: "IMG_1234.jpg"}, media: true},
		{name: "photo with a name", content: event.MessageEventContent{MsgType: event.MsgImage, Body: "IMG.jpg", FileName: "IMG.jpg"}, media: true},
		{name: "caption", content: event.MessageEventContent{MsgType: event.MsgVideo, Body: "look", FileName: "v.mp4"}, text: "look", media: true},
		{name: "empty", content: event.MessageEventContent{MsgType: event.MsgText}, err: true},
	} {
		target := &database.Message{ID: makeMessageID(7, 70), Metadata: &MessageMetadata{Attach: "PHOTO:1"}}
		err := tb.client().HandleMatrixEdit(context.Background(), &bridgev2.MatrixEdit{
			MatrixEventBase: bridgev2.MatrixEventBase[*event.MessageEventContent]{
				Content: &tc.content, Portal: &bridgev2.Portal{Portal: &database.Portal{PortalKey: networkid.PortalKey{ID: makePortalID(7)}}},
			},
			EditTarget: target,
		})
		requests := tb.max.requestsFor(maxclient.OpMsgEdit)
		tb.max.mu.Lock()
		tb.max.got[maxclient.OpMsgEdit] = nil
		tb.max.mu.Unlock()
		if tc.err {
			if err == nil || len(requests) > 0 {
				t.Errorf("%s: %v, %v", tc.name, err, requests)
			}
			continue
		}
		if err != nil || len(requests) != 1 {
			t.Fatalf("%s: %v, %v", tc.name, err, requests)
		}
		if got := requests[0]["text"]; got != tc.text {
			t.Errorf("%s: text %q, want %q", tc.name, got, tc.text)
		}
		if _, mentioned := requests[0]["attachments"]; mentioned == tc.media {
			t.Errorf("%s: the request has attachments: %v", tc.name, mentioned)
		}
		if messageMeta(target).Caption != (tc.text != "") {
			t.Errorf("%s: caption noted: %v", tc.name, messageMeta(target).Caption)
		}
	}
}
