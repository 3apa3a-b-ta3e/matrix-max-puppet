// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/provisionutil"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// sendState sends a state event of the user from Matrix.
func (tb *testBridge) sendState(room int, eventID id.EventID, evtType event.Type, stateKey string, content, prev any) {
	evt := &event.Event{Type: evtType, ID: eventID, RoomID: roomID(room), Sender: "@u:k", StateKey: &stateKey,
		Content: event.Content{Parsed: content}}
	if prev != nil {
		evt.Unsigned.PrevContent = &event.Content{Parsed: prev}
	}
	tb.br.QueueMatrixEvent(tb.login.Log.WithContext(context.Background()), evt)
}

// refusal waits until an event was refused, and returns why.
func (tb *testBridge) refusal(eventID id.EventID) (why string) {
	tb.t.Helper()
	tb.eventually(string(eventID)+" refused", func() bool {
		tb.matrix.mu.Lock()
		defer tb.matrix.mu.Unlock()
		why = tb.matrix.refused[eventID]
		return why != ""
	})
	return why
}

// requested waits for a number of requests, and returns the last one without its chat ID, which is checked.
func (tb *testBridge) requested(opcode maxclient.Opcode, count int, chatID int64) gotRequest {
	tb.t.Helper()
	var got []gotRequest
	tb.eventually(fmt.Sprintf("%d requests %d", count, opcode), func() bool {
		got = tb.max.requestsFor(opcode)
		return len(got) >= count
	})
	if len(got) != count || fmt.Sprint(got[count-1]["chatId"]) != fmt.Sprint(chatID) {
		tb.t.Fatalf("requests %d: %v", opcode, got)
	}
	last := maps.Clone(got[count-1])
	delete(last, "chatId")
	return last
}

// newUploads has MAX take files. whenPhoto, if any, is called while it takes a picture.
func newUploads(t *testing.T, tb *testBridge, whenPhoto func()) {
	uploads := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/photo" && whenPhoto != nil {
			whenPhoto()
		}
		if r.URL.Path == "/file" {
			tb.max.push(maxclient.OpNotifAttach, map[string]any{"fileId": 555})
		}
		_, _ = io.WriteString(w, `{"photos":{"p":{"token":"photo token"}}}`)
	}))
	t.Cleanup(uploads.Close)
	tb.max.answers[maxclient.OpPhotoUpload] = []any{map[string]any{"url": uploads.URL + "/photo?photos=p"}}
	tb.max.answers[maxclient.OpFileUpload] = []any{map[string]any{"info": []any{map[string]any{"url": uploads.URL + "/file", "fileId": 555}}}}
	tb.max.answers[maxclient.OpVideoUpload] = []any{map[string]any{"info": []any{map[string]any{"url": uploads.URL + "/voice", "videoId": 666, "token": "v"}}}}
}

func TestVoiceToMAX(t *testing.T) {
	tb := newTestBridge(t, 7)
	newUploads(t, tb, nil)
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	for i, tc := range []struct {
		name, mime, caption string
		duration            int
		answers             []any
		want                []string
	}{
		{name: "voice", mime: "audio/ogg; codecs=opus", duration: 1500, want: []string{"AUDIO"}},
		{name: "without a duration", mime: "audio/ogg", want: []string{"FILE"}},
		{name: "another type", mime: "audio/mp4", duration: 1500, want: []string{"FILE"}},
		{name: "with a caption", mime: "audio/ogg", caption: "listen", duration: 1500, want: []string{"FILE"}},
		{name: "refused", mime: "audio/ogg", duration: 1500, answers: []any{"attach.invalid", nil}, want: []string{"AUDIO", "FILE"}},
		{name: "too fast", mime: "audio/ogg", duration: 1500, answers: []any{"too.many.requests"}, want: []string{"AUDIO"}},
	} {
		before := len(tb.max.requestsFor(maxclient.OpMsgSend))
		tb.max.mu.Lock()
		if len(tc.answers) == 2 {
			tc.answers[1] = map[string]any{"chatId": 7, "message": tb.max.addLocked(7, 1)}
		}
		tb.max.answers[maxclient.OpMsgSend] = tc.answers
		tb.max.mu.Unlock()
		content := &event.MessageEventContent{MsgType: event.MsgAudio, Body: "voice.ogg", URL: "mxc://k/sound",
			Info: &event.FileInfo{MimeType: tc.mime, Size: 5}, MSC3245Voice: &event.MSC3245Voice{},
			MSC1767Audio: &event.MSC1767Audio{Duration: tc.duration, Waveform: []int{0, 512, 1024, 256}}}
		if tc.caption != "" {
			content.Body, content.FileName = tc.caption, "voice.ogg"
		}
		eventID := id.EventID(fmt.Sprintf("$v%d", i))
		tb.send(1, eventID, content)
		if tc.name == "too fast" {
			tb.refusal(eventID)
		}
		var sent []gotRequest
		tb.eventually(tc.name+" sent", func() bool {
			sent = tb.max.requestsFor(maxclient.OpMsgSend)[before:]
			return len(sent) >= len(tc.want)
		})
		var got []string
		for _, req := range sent {
			attach := req["message"].(map[string]any)["attaches"].([]any)[0].(map[string]any)
			got = append(got, attach["_type"].(string))
			if attach["_type"] == "AUDIO" {
				wave, err := base64.StdEncoding.DecodeString(attach["wave"].(string))
				if err != nil || !bytes.Equal(wave, slices.Concat(bytes.Repeat([]byte{0}, 20), bytes.Repeat([]byte{63}, 20), bytes.Repeat([]byte{127}, 20), bytes.Repeat([]byte{31}, 20))) {
					t.Errorf("%s: wave %v, %v", tc.name, wave, err)
				}
				if fmt.Sprint(attach["duration"]) != "1500" || attach["token"] != "v" {
					t.Errorf("%s: %v", tc.name, attach)
				}
			}
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: sent as %v instead of %v", tc.name, got, tc.want)
		}
	}
	if got := tb.max.requestsFor(maxclient.OpVideoUpload)[0]; fmt.Sprint(got) != "map[count:1 profile:false type:2 uploaderType:1]" {
		t.Errorf("upload request %v", got)
	}
}

func TestVoiceWave(t *testing.T) {
	long := make([]int, 1000)
	long[999] = 7
	for name, tc := range map[string]struct {
		audio       *event.MSC1767Audio
		first, last byte
	}{
		"none":     {nil, 0, 0},
		"empty":    {&event.MSC1767Audio{}, 0, 0},
		"silent":   {&event.MSC1767Audio{Waveform: []int{0, 0}}, 0, 0},
		"negative": {&event.MSC1767Audio{Waveform: []int{-5, 10}}, 0, 127},
		"one":      {&event.MSC1767Audio{Waveform: []int{3}}, 127, 127},
		"long":     {&event.MSC1767Audio{Waveform: long}, 0, 127},
	} {
		if wave := voiceWave(tc.audio); len(wave) != 80 || wave[0] != tc.first || wave[79] != tc.last {
			t.Errorf("%s: %v", name, wave)
		}
	}
}

func TestChangeGroup(t *testing.T) {
	tb := newTestBridge(t, 7)
	newUploads(t, tb, nil)
	tb.max.info[7] = group("seven")
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	portal := func() *database.Portal {
		p, err := tb.br.DB.Portal.GetByMXID(context.Background(), roomID(1))
		if err != nil || p == nil {
			t.Fatal(p, err)
		}
		return p
	}

	tb.sendState(1, "$name", event.StateRoomName, "", &event.RoomNameEventContent{Name: " New name "}, nil)
	if got := tb.requested(maxclient.OpChatUpdate, 1, 7); fmt.Sprint(got) != "map[theme:New name]" {
		t.Errorf("name: %v", got)
	}
	tb.sendState(1, "$topic", event.StateTopic, "", &event.TopicEventContent{Topic: "About"}, nil)
	if got := tb.requested(maxclient.OpChatUpdate, 2, 7); fmt.Sprint(got) != "map[description:About]" {
		t.Errorf("topic: %v", got)
	}
	tb.sendState(1, "$avatar", event.StateRoomAvatar, "", &event.RoomAvatarEventContent{URL: "mxc://k/\x89PNG\r\n\x1a\nx"}, nil)
	if got := tb.requested(maxclient.OpChatUpdate, 3, 7); fmt.Sprint(got) != "map[photoToken:photo token]" {
		t.Errorf("picture: %v", got)
	}
	tb.eventually("kept", func() bool {
		p := portal()
		return p.Name == " New name " && p.Topic == "About" && strings.HasPrefix(string(p.AvatarMXC), "mxc://k/\x89PNG") && p.AvatarHash != [32]byte{}
	})

	// What isn't possible
	tb.sendState(1, "$noavatar", event.StateRoomAvatar, "", &event.RoomAvatarEventContent{}, nil)
	if why := tb.refusal("$noavatar"); !strings.Contains(why, "can't remove a chat's picture") {
		t.Error(why)
	}
	tb.sendState(1, "$text", event.StateRoomAvatar, "", &event.RoomAvatarEventContent{URL: "mxc://k/text"}, nil)
	if why := tb.refusal("$text"); !strings.Contains(why, "unsupported media type") {
		t.Error(why)
	}
	tb.sendState(1, "$noname", event.StateRoomName, "", &event.RoomNameEventContent{}, nil)
	if why := tb.refusal("$noname"); !strings.Contains(why, "needs a name") {
		t.Error(why)
	}
	tb.max.mu.Lock()
	tb.max.answers[maxclient.OpChatUpdate] = []any{"chat.denied"}
	tb.max.mu.Unlock()
	tb.sendState(1, "$denied", event.StateRoomName, "", &event.RoomNameEventContent{Name: "Mine"}, nil)
	if why := tb.refusal("$denied"); !strings.Contains(why, "нет") && !strings.Contains(why, "chat.denied") {
		t.Error(why)
	}
	if p := portal(); p.Name != " New name " {
		t.Errorf("the name that MAX refused was kept: %q", p.Name)
	}
}

func TestChangeMembers(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.info[7] = group("seven")
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	member := func(m event.Membership) *event.MemberEventContent { return &event.MemberEventContent{Membership: m} }

	tb.sendState(1, "$add", event.StateMember, "@max_46:k", member(event.MembershipInvite), member(event.MembershipLeave))
	if got := tb.requested(maxclient.OpChatMembersUpdate, 1, 7); fmt.Sprint(got) != "map[operation:add showHistory:true userIds:[46]]" {
		t.Errorf("add: %v", got)
	}
	tb.sendState(1, "$kick", event.StateMember, "@max_46:k", member(event.MembershipLeave), member(event.MembershipJoin))
	if got := tb.requested(maxclient.OpChatMembersUpdate, 2, 7); fmt.Sprint(got) != "map[cleanMsgPeriod:0 operation:remove userIds:[46]]" {
		t.Errorf("kick: %v", got)
	}
	// Someone who is only in Matrix, a new profile, and leaving, which is off
	tb.sendState(1, "$matrix", event.StateMember, "@v:k", member(event.MembershipInvite), member(event.MembershipLeave))
	tb.sendState(1, "$profile", event.StateMember, "@u:k", member(event.MembershipJoin), member(event.MembershipJoin))
	tb.sendState(1, "$leave", event.StateMember, "@u:k", member(event.MembershipLeave), member(event.MembershipJoin))
	// The ghost of a channel
	tb.sendState(1, "$channel", event.StateMember, "@max_"+id.UserID(makeChatUserID(9)).String()+":k", member(event.MembershipInvite), member(event.MembershipLeave))
	if why := tb.refusal("$channel"); !strings.Contains(why, "isn't a person") {
		t.Error(why)
	}
	// MAX says yes, but the user isn't in the group then
	tb.max.mu.Lock()
	tb.max.answers[maxclient.OpChatMembersUpdate] = []any{map[string]any{"chat": map[string]any{"id": 7, "type": "CHAT", "title": "seven",
		"participants": map[string]int{"42": 0, "45": 0}, "participantsCount": 2}}}
	tb.max.mu.Unlock()
	tb.sendState(1, "$private", event.StateMember, "@max_47:k", member(event.MembershipInvite), member(event.MembershipLeave))
	if why := tb.refusal("$private"); !strings.Contains(why, "didn't add them") {
		t.Error(why)
	}
	if got := tb.max.requestsFor(maxclient.OpChatLeave); len(got) != 0 {
		t.Errorf("left: %v", got)
	}
	tb.br.Config.BridgeMatrixLeave = true
	tb.sendState(1, "$leave2", event.StateMember, "@u:k", member(event.MembershipLeave), member(event.MembershipJoin))
	tb.requested(maxclient.OpChatLeave, 1, 7)
}

// A chat with one person has nothing that could be changed.
func TestChangeDialog(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	tb.sendState(1, "$name", event.StateRoomName, "", &event.RoomNameEventContent{Name: "X"}, nil)
	tb.sendState(1, "$add", event.StateMember, "@max_46:k", &event.MemberEventContent{Membership: event.MembershipInvite}, nil)
	for _, eventID := range []id.EventID{"$name", "$add"} {
		if why := tb.refusal(eventID); !strings.Contains(why, "chat with one person") {
			t.Errorf("%s: %s", eventID, why)
		}
	}
	tb.br.Config.BridgeMatrixLeave = true
	tb.sendState(1, "$leave", event.StateMember, "@u:k", &event.MemberEventContent{Membership: event.MembershipLeave},
		&event.MemberEventContent{Membership: event.MembershipJoin})
	tb.send(1, "$after", &event.MessageEventContent{MsgType: event.MsgText, Body: "after"})
	tb.requested(maxclient.OpMsgSend, 1, 7)
	for _, opcode := range []maxclient.Opcode{maxclient.OpChatUpdate, maxclient.OpChatMembersUpdate, maxclient.OpChatLeave} {
		if got := tb.max.requestsFor(opcode); len(got) != 0 {
			t.Errorf("request %d: %v", opcode, got)
		}
	}
}

func TestCreateGroup(t *testing.T) {
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprintf("existing=%t", existing), func(t *testing.T) {
			tb := newTestBridge(t, 7)
			newUploads(t, tb, func() {
				if !existing {
					return
				}
				// MAX has told of the group first, and the bridge made a room for it
				ctx := context.Background()
				portal, err := tb.br.GetPortalByKey(ctx, networkid.PortalKey{ID: "-9"})
				if err != nil {
					t.Error(err)
					return
				}
				portal.MXID = "!made:k"
				if err = portal.Save(ctx); err != nil {
					t.Error(err)
				}
			})
			tb.max.add(7, 1)
			tb.connect()
			tb.expect("new room", 7, 0, 1, 1)
			made := group("Friends")
			maps.Copy(made, map[string]any{"id": -9, "owner": testSelf, "participants": map[string]int{"42": 0, "45": 0}, "participantsCount": 2})
			tb.max.mu.Lock()
			tb.max.info[-9] = made
			short := map[string]any{"id": -9, "type": "CHAT", "title": "Friends"} // members come only if the bridge asks
			tb.max.answers[maxclient.OpMsgSend] = []any{map[string]any{"chatId": -9, "chat": short}}
			tb.max.answers[maxclient.OpChatUpdate] = []any{map[string]any{"chat": short}}
			tb.max.mu.Unlock()
			params := &bridgev2.GroupCreateParams{Type: groupType, Name: &event.RoomNameEventContent{Name: "Friends"},
				Participants: []networkid.UserID{makeUserID(testOther), makeUserID(testSelf), "46"},
				Topic:        &event.TopicEventContent{Topic: "About us"},
				Avatar:       &event.RoomAvatarEventContent{URL: "mxc://k/\x89PNG\r\n\x1a\nx"}}
			if existing {
				params.RoomID = "!mine:k"
			}
			ctx := tb.login.Log.WithContext(context.Background())
			resp, err := provisionutil.CreateGroup(ctx, tb.login, params)
			if err != nil {
				t.Fatal(err)
			}
			attach := tb.max.requestsFor(maxclient.OpMsgSend)[0]["message"].(map[string]any)["attaches"]
			if want := "[map[_type:CONTROL chatType:CHAT event:new title:Friends userIds:[45 46]]]"; fmt.Sprint(attach) != want {
				t.Errorf("request %v instead of %s", attach, want)
			}
			if got := tb.requested(maxclient.OpChatUpdate, 1, -9); fmt.Sprint(got) != "map[description:About us photoToken:photo token]" {
				t.Errorf("topic and picture: %v", got)
			}
			if len(resp.FailedParticipants) != 1 || resp.FailedParticipants["46"] == nil {
				t.Errorf("not added: %v", resp.FailedParticipants)
			}
			if known := tb.client().chats.get(-9); known == nil || len(known.Participants) != 2 {
				t.Errorf("the bridge knows %+v", known)
			}
			want := roomID(2)
			if existing {
				want = "!mine:k"
				tb.eventually("the other room deleted", func() bool {
					tb.matrix.mu.Lock()
					defer tb.matrix.mu.Unlock()
					return slices.Equal(tb.matrix.deleted, []id.RoomID{"!made:k"})
				})
			}
			portal, err := tb.br.DB.Portal.GetByKey(ctx, networkid.PortalKey{ID: "-9"})
			if err != nil || portal == nil || portal.MXID != want || portal.Name != "Friends" {
				t.Errorf("portal %+v, %v", portal, err)
			}
		})
	}
}
