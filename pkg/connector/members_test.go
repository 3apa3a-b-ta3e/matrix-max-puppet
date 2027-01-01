// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// memberPages are the answers with the members of a large group: the user, the other one, and then others.
func memberPages(number int) (pages []any) {
	var members []any
	for i := range number {
		userID := 1000 + i
		if i < 2 {
			userID = []int{testSelf, testOther}[i]
		}
		members = append(members, map[string]any{"contact": map[string]any{"id": userID, "names": []any{map[string]any{"firstName": "M", "type": "ONEME"}}}})
	}
	for page := range slices.Chunk(members, memberPage) {
		pages = append(pages, map[string]any{"members": page, "marker": memberPage * (len(pages) + 1)})
	}
	delete(pages[len(pages)-1].(map[string]any), "marker")
	return pages
}

func TestMembersOfLargeGroup(t *testing.T) {
	old := memberPagePause
	memberPagePause = time.Millisecond
	defer func() { memberPagePause = old }()
	for _, tc := range []struct {
		name                     string
		limit, requests, members int
		pages                    []any
		full                     bool
	}{
		{"all", 500, 3, 120, memberPages(120), true},
		{"no limit", 0, 3, 120, memberPages(120), true},
		{"up to the limit", 60, 2, 60, memberPages(120), false},
		{"refused", 500, 1, 2, []any{"chat.denied"}, false},
		{"an error later on", 500, 2, 50, []any{memberPages(120)[0], "server.error"}, false},
		{"the same page again and again", 500, 2, 50, []any{memberPages(120)[0]}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tb := newTestBridge(t, 7)
			tb.client().main.Config.MaxMemberSync = tc.limit
			tb.max.info[7] = group("Large")
			tb.max.info[7]["participantsCount"] = 120
			tb.max.answers[maxclient.OpChatMembers] = tc.pages
			tb.max.add(7, 1)
			tb.connect()
			tb.sentTo(1, 1)
			if got := len(tb.max.requestsFor(maxclient.OpChatMembers)); got != tc.requests {
				t.Errorf("%d requests", got)
			}
			chat := tb.client().chats.get(7)
			members, full := tb.client().chatMembers(context.Background(), chat)
			if len(members) != tc.members || full != tc.full {
				t.Errorf("%d members, all: %v", len(members), full)
			}
			// Someone has joined: that isn't a reason to get them all again at once
			more := *chat
			more.ParticipantsCount++
			if members, full = tb.client().chatMembers(context.Background(), &more); len(members) != tc.members || full {
				t.Errorf("with one more: %d members, all: %v", len(members), full)
			}
			if got := len(tb.max.requestsFor(maxclient.OpChatMembers)); got != tc.requests {
				t.Errorf("%d requests in the end", got)
			}
		})
	}
}

func TestMemberListAge(t *testing.T) {
	for _, tc := range []struct {
		age   time.Duration
		count int
		want  bool
	}{{0, 5, true}, {0, 6, true}, {2 * time.Hour, 5, true}, {2 * time.Hour, 6, false}, {25 * time.Hour, 5, false}} {
		list := memberList{count: 5, fetched: time.Now().Add(-tc.age)}
		if list.usable(tc.count) != tc.want {
			t.Errorf("%+v", tc)
		}
	}
}

func TestMarkedUnread(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.matrix.puppets = true
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	wants := func(want ...string) {
		t.Helper()
		tb.eventually("marked", func() bool {
			tb.matrix.mu.Lock()
			defer tb.matrix.mu.Unlock()
			return slices.Equal(tb.matrix.unread, want)
		})
	}
	tb.max.push(maxclient.OpNotifMark, map[string]any{"chatId": 7, "userId": testOther, "setAsUnread": true})
	tb.max.push(maxclient.OpNotifMark, map[string]any{"chatId": 7, "userId": testSelf, "setAsUnread": true, "mark": time.Now().UnixMilli()})
	wants("@u:k!1:ktrue")
	tb.max.push(maxclient.OpNotifMark, map[string]any{"chatId": 7, "userId": testSelf, "mark": time.Now().UnixMilli()})
	wants("@u:k!1:ktrue", "@u:k!1:kfalse")
}

func TestOwnProfile(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)
	tb.max.mu.Lock()
	tb.max.answers[maxclient.OpContactInfo] = []any{map[string]any{"contacts": []any{
		map[string]any{"id": testSelf, "names": []any{map[string]any{"firstName": "New", "lastName": "Name", "type": "ONEME"}}}}}}
	tb.max.mu.Unlock()
	tb.max.push(maxclient.OpNotifProfile, map[string]any{"whatever": true})
	tb.eventually("renamed", func() bool {
		stored, err := tb.br.DB.UserLogin.GetByID(context.Background(), tb.login.ID)
		return err == nil && stored.RemoteName == "New Name"
	})
}
