// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"maunium.net/go/mautrix/bridgev2/commands"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// maxPoll is a poll with the answers "a", "b", … with the IDs 0, 1, … and these numbers of votes.
func maxPoll(settings int, votes ...int) map[string]any {
	var answers, results []any
	total := 0
	for i, count := range votes {
		answers = append(answers, map[string]any{"answerId": i, "text": string(rune('a' + i))})
		results = append(results, map[string]any{"answerId": i, "voteCount": count, "votes": []any{}, "rate": 0, "options": 0})
		total += count
	}
	return map[string]any{"_type": "POLL", "title": "Lunch?", "answers": answers, "settings": settings, "pollId": 5, "version": 1,
		"state": map[string]any{"total": total, "result": results, "voterPreviewIds": []any{}}}
}

// inMAX has MAX return this when asked for a message.
func (tb *testBridge) inMAX(msg maxMessage, attaches ...map[string]any) {
	msg.Attaches = attaches
	tb.max.mu.Lock()
	defer tb.max.mu.Unlock()
	tb.max.answers[maxclient.OpMsgGet] = []any{map[string]any{"messages": []any{msg}}}
}

func (tb *testBridge) vote(eventID, poll id.EventID, answers ...string) {
	tb.br.QueueMatrixEvent(tb.login.Log.WithContext(context.Background()), &event.Event{
		Type: event.EventUnstablePollResponse, ID: eventID, RoomID: roomID(1), Sender: "@u:k",
		Content: event.Content{Parsed: &event.PollResponseEventContent{
			RelatesTo: event.RelatesTo{Type: event.RelReference, EventID: poll}, Response: event.PollResponse{Answers: answers}}},
	})
}

func TestPollsFromMAX(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)

	msg := tb.max.say(7, maxPoll(maxclient.PollMultiselect, 1, 2))
	events := tb.sentTo(1, n+2) // the text, and the poll
	raw, _ := json.Marshal(events[n+1].content)
	var got, want map[string]any
	_ = json.Unmarshal(raw, &got)
	delete(got, "com.beeper.disappearing_timer") // bridgev2's
	_ = json.Unmarshal([]byte(`{"msgtype":"m.text","body":"📊 Lunch?\n• a\n• b","m.mentions":{},"org.matrix.msc1767.text":"📊 Lunch?\n• a\n• b",
		"org.matrix.msc3381.poll.start":{"kind":"org.matrix.msc3381.poll.undisclosed","max_selections":2,"question":{"org.matrix.msc1767.text":"Lunch?"},
		"answers":[{"id":"0","org.matrix.msc1767.text":"a"},{"id":"1","org.matrix.msc1767.text":"b"}]}}`), &want)
	if g, w := fmt.Sprint(got), fmt.Sprint(want); g != w {
		t.Fatalf("got  %s\nwant %s", g, w)
	}
	poll := id.EventID(fmt.Sprintf("$!1:k-%d", n+2))
	n += 2

	// The results come after the vote: those that MAX answers with
	tb.inMAX(msg, maxPoll(maxclient.PollMultiselect, 1, 2))
	tb.max.answers[maxclient.OpSendVote] = []any{map[string]any{"state": maxPoll(0, 2, 3)["state"]}}
	tb.vote("$v1", poll, "0", "1", "1")
	tb.wants("results", 1, n, "bot: 📊 Lunch?\n• a: 2\n• b: 3\nVotes: 5")
	n++
	if got := tb.requested(maxclient.OpSendVote, 1, 7); fmt.Sprint(got) != fmt.Sprintf("map[answersIds:[0 1] messageId:%v pollId:5]", float64(msg.ID)) {
		t.Errorf("vote: %v", got)
	}
	// Taken back
	tb.vote("$v2", poll)
	if got := tb.requested(maxclient.OpSendVote, 2, 7); fmt.Sprint(got["answersIds"]) != "[]" {
		t.Errorf("no vote: %v", got)
	}
	tb.vote("$v3", poll, "7")
	if why := tb.refusal("$v3"); !strings.Contains(why, "no such answer") {
		t.Error(why)
	}
	tb.max.mu.Lock()
	tb.max.answers[maxclient.OpSendVote] = []any{"poll.closed"}
	tb.max.mu.Unlock()
	tb.vote("$v4", poll, "0")
	if why := tb.refusal("$v4"); !strings.Contains(why, "didn't take the vote") {
		t.Error(why)
	}
	// Not a poll
	tb.vote("$v5", "$!1:k-1", "0")
	if why := tb.refusal("$v5"); !strings.Contains(why, "Open MAX to vote") {
		t.Error(why)
	}
	tb.wants("nothing else", 1, n)

	// An edit leaves the poll alone. When it's closed, its results are added.
	edit := func(text string, attach map[string]any) {
		msg.Status, msg.Text, msg.Attaches = "EDITED", text, []map[string]any{attach}
		tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7, "message": msg})
	}
	textID := fmt.Sprintf("$!1:k-%d", n-2)
	edit("where?", maxPoll(maxclient.PollMultiselect, 2, 3))
	tb.wants("another text", 1, n, "edit "+textID+": where?")
	n++
	edit("where?", maxPoll(maxclient.PollMultiselect|maxclient.PollClosed, 2, 4))
	tb.wants("closed", 1, n, "edit "+textID+": where?\n📊 Lunch?\n• a: 2\n• b: 4\nVotes: 6, the poll is closed")
}

func TestPollsAsText(t *testing.T) {
	many := make([]int, 21)
	noResults := maxPoll(maxclient.PollClosed, 1, 1)
	noResults["state"] = map[string]any{"total": 3, "result": nil}
	odd := maxPoll(0, 1, 1)
	odd["answers"] = "?"
	for name, tc := range map[string]struct {
		attach map[string]any
		want   string
	}{
		"closed":           {maxPoll(maxclient.PollClosed, 0, 2), "📊 Lunch?\n• a: 0\n• b: 2\nVotes: 2, the poll is closed"},
		"closed, no votes": {maxPoll(maxclient.PollClosed, 0, 0), "📊 Lunch?\n• a: 0\n• b: 0\nVotes: 0, the poll is closed"},
		"hidden results":   {noResults, "📊 Lunch?\n• a\n• b\nVotes: 3, the poll is closed"},
		"too many answers": {maxPoll(0, many...), "📊 Lunch?\n• a: 0\n"},
		"unreadable":       {odd, "📊 Lunch?\n(a poll, open MAX to see it)"},
	} {
		t.Run(name, func(t *testing.T) {
			raw, _ := json.Marshal(tc.attach)
			var att maxclient.Attach
			if err := json.Unmarshal(raw, &att); err != nil {
				t.Fatal(err)
			}
			part, text := (&MaxClient{}).convertAttach(context.Background(), nil, nil, &maxclient.Message{}, &att, "")
			if part != nil || !strings.HasPrefix(text, tc.want) {
				t.Errorf("part %v, text %q", part, text)
			}
		})
	}
}

func TestPollsToMAX(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)
	start := func(eventID id.EventID, question string, selections int, answers ...string) {
		content := &event.PollStartEventContent{PollStart: event.PollStart{Kind: "org.matrix.msc3381.poll.disclosed", MaxSelections: selections,
			Question: event.MSC1767Message{Text: question}}}
		for _, answer := range answers {
			content.PollStart.Answers = append(content.PollStart.Answers, event.PollOption{ID: "id-" + answer, MSC1767Message: event.MSC1767Message{Text: answer}})
		}
		tb.br.QueueMatrixEvent(tb.login.Log.WithContext(context.Background()), &event.Event{
			Type: event.EventUnstablePollStart, ID: eventID, RoomID: roomID(1), Sender: "@u:k", Content: event.Content{Parsed: content}})
	}
	sent := maxMessage{ID: 7_000_099, ChatID: 7, Sender: testSelf, Time: time.Now().UnixMilli(), Attaches: []map[string]any{maxPoll(maxclient.PollRevote, 0, 0)}}
	withoutPoll := sent
	withoutPoll.ID, withoutPoll.Attaches = 7_000_100, nil
	tb.max.answers[maxclient.OpMsgSend] = []any{map[string]any{"chatId": 7, "message": sent}, map[string]any{"chatId": 7, "message": withoutPoll}}
	tb.max.answers[maxclient.OpSendVote] = []any{map[string]any{}}

	start("$p1", " Lunch? ", 1, "a", "b")
	request := tb.requested(maxclient.OpMsgSend, 1, 7)["message"].(map[string]any)
	if got, want := fmt.Sprint(request["attaches"]), "[map[_type:POLL answers:[map[text:a] map[text:b]] settings:4 title:Lunch?]]"; got != want || request["text"] != "" {
		t.Errorf("sent %v", request)
	}
	// Its echo isn't bridged back
	echo := map[string]any{"id": sent.ID, "chatId": 7, "sender": testSelf, "time": sent.Time, "cid": request["cid"], "type": "USER", "attaches": sent.Attaches}
	tb.max.push(maxclient.OpNotifMessage, map[string]any{"chatId": 7, "message": echo})
	// A vote in it, with the Matrix client's own IDs
	tb.inMAX(sent, maxPoll(maxclient.PollRevote, 0, 1))
	tb.vote("$v1", "$p1", "id-b")
	tb.wants("results", 1, n, "bot: 📊 Lunch?\n• a: 0\n• b: 1\nVotes: 1")
	n++
	if got := tb.requested(maxclient.OpSendVote, 1, 7); fmt.Sprint(got["answersIds"], got["pollId"]) != "[1] 5" {
		t.Errorf("vote: %v", got)
	}

	// MAX's answer doesn't have the poll: it's asked for
	tb.inMAX(withoutPoll, maxPoll(maxclient.PollRevote|maxclient.PollMultiselect, 0, 0))
	start("$p2", "Lunch?", 2, "a", "b")
	request = tb.requested(maxclient.OpMsgSend, 2, 7)["message"].(map[string]any)
	if got := request["attaches"].([]any)[0].(map[string]any)["settings"]; got != 6.0 {
		t.Errorf("settings %v", got)
	}
	tb.vote("$v2", "$p2", "id-a", "id-b")
	tb.wants("more results", 1, n, "bot: 📊 Lunch?\n• a: 0\n• b: 0\nVotes: 0")

	start("$p3", "", 1, "a")
	if why := tb.refusal("$p3"); !strings.Contains(why, "needs a question") {
		t.Error(why)
	}
}

func TestPollResultsCommand(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 1)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)
	msg := tb.max.say(7, maxPoll(0, 1, 2))
	tb.sentTo(1, n+2)
	n += 2
	ctx := tb.login.Log.WithContext(context.Background())
	portal, err := tb.br.GetPortalByMXID(ctx, roomID(1))
	if err != nil {
		t.Fatal(err)
	}
	ask := func(replyTo id.EventID) {
		log := tb.login.Log
		pollResultsCommand.Run(&commands.Event{Bot: tb.br.Bot, Bridge: tb.br, Portal: portal, RoomID: portal.MXID, OrigRoomID: portal.MXID,
			User: tb.login.User, ReplyTo: replyTo, Ctx: ctx, Log: &log})
	}
	poll := id.EventID(fmt.Sprintf("$!1:k-%d", n))
	tb.inMAX(msg, maxPoll(0, 1, 2))
	ask(poll)
	hidden := maxPoll(0, 1, 2)
	delete(hidden, "state")
	tb.inMAX(msg, hidden)
	ask(poll)
	tb.inMAX(msg)
	ask("$!1:k-1")
	ask("$other")
	ask("")
	tb.wants("answers", 1, n,
		"bot: 📊 Lunch?\n• a: 1\n• b: 2\nVotes: 3",
		"bot: 📊 Lunch?\n• a\n• b\n(MAX doesn't show how the votes are divided yet. It may do so after you have voted.)",
		"bot: Failed to get the results: there's no poll in this message",
		"bot: Failed to get the results: there's no poll in this message",
		"bot: Send this command as a reply to a poll.")
}
