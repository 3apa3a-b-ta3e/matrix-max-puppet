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
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/zerolog"
	"go.mau.fi/util/dbutil"
	_ "go.mau.fi/util/dbutil/litestream"
	"maunium.net/go/mautrix"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/bridgeconfig"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/status"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// These tests run the connector in a real bridgev2 bridge, between a fake MAX and a fake Matrix.

const (
	testSelf  = 42
	testOther = 45
)

type maxMessage struct {
	ID     int64  `json:"id"`
	ChatID int64  `json:"chatId"`
	Sender int64  `json:"sender"`
	Text   string `json:"text"`
	Time   int64  `json:"time"`
	Type   string `json:"type"`
	Status string `json:"status,omitempty"`

	Attaches []map[string]any `json:"attaches,omitempty"`
	Elements []map[string]any `json:"elements,omitempty"`
}

type fakeMAX struct {
	t         *testing.T
	mu        sync.Mutex
	history   map[int64][]maxMessage
	listed    []int64 // the chats in the login response
	loginErr  string  // the error a login gets
	logins    int
	listFails bool
	failFirst int // this many history requests fail
	requests  int // history requests
	pageSize  int // the most messages in a page
	conn      *websocket.Conn
	age       time.Duration                     // how old added messages are
	held      map[int64]chan struct{}           // chats whose info comes only once this is closed
	got       map[maxclient.Opcode][]gotRequest // all requests
	info      map[int64]map[string]any          // what differs in a chat from a dialog with the other user
	// answers are used in turn for an opcode, the last one again and again: a map, or an error code
	answers map[maxclient.Opcode][]any
	// before is called before a request with this opcode is answered
	before map[maxclient.Opcode]func(req gotRequest)
}

type gotRequest map[string]any

func (f *fakeMAX) requestsFor(opcode maxclient.Opcode) []gotRequest {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.got[opcode])
}

func (f *fakeMAX) chat(chatID int64) map[string]any {
	chat := map[string]any{"id": chatID, "type": "DIALOG", "participants": map[string]int{"42": 0, "45": 0}}
	if msgs := f.history[chatID]; len(msgs) > 0 {
		last := msgs[len(msgs)-1]
		chat["lastMessage"], chat["lastEventTime"] = last, last.Time
	}
	maps.Copy(chat, f.info[chatID])
	return chat
}

func (f *fakeMAX) answer(req *maxclient.Frame) (payload any, isErr bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var got gotRequest
	_ = json.Unmarshal(req.Payload, &got)
	f.got[req.Opcode] = append(f.got[req.Opcode], got)
	if answers := f.answers[req.Opcode]; len(answers) > 0 {
		if len(answers) > 1 {
			f.answers[req.Opcode] = answers[1:]
		}
		if code, ok := answers[0].(string); ok {
			return map[string]any{"error": code, "message": "no", "localizedMessage": "нет"}, true
		}
		return answers[0], false
	}
	switch req.Opcode {
	case maxclient.OpLogin:
		f.logins++
		if f.loginErr != "" {
			return map[string]any{"error": f.loginErr, "message": "no"}, true
		}
		var chats []any
		for _, chatID := range f.listed {
			chats = append(chats, f.chat(chatID))
		}
		user := func(userID int, name string) map[string]any {
			return map[string]any{"id": userID, "names": []any{map[string]any{"firstName": name, "type": "ONEME"}}}
		}
		return map[string]any{"profile": map[string]any{"contact": user(testSelf, "Self")}, "chats": chats,
			"contacts": []any{user(testOther, "Other")}, "time": f.nowLocked()}, false
	case maxclient.OpChatsList:
		if f.listFails {
			return map[string]any{"error": "server.error", "message": "try later"}, true
		}
		var p struct {
			Marker int64 `json:"marker"`
		}
		_ = json.Unmarshal(req.Payload, &p)
		// The next older chat
		var next map[string]any
		for chatID := range f.history {
			chat := f.chat(chatID)
			if t := chat["lastEventTime"].(int64); t < p.Marker && (next == nil || t > next["lastEventTime"].(int64)) {
				next = chat
			}
		}
		if next == nil {
			return map[string]any{"chats": []any{}}, false
		}
		return map[string]any{"chats": []any{next}}, false
	case maxclient.OpChatInfo:
		var p struct {
			ChatIDs []int64 `json:"chatIds"`
		}
		_ = json.Unmarshal(req.Payload, &p)
		var chats []any
		for _, chatID := range p.ChatIDs {
			chats = append(chats, f.chat(chatID))
		}
		return map[string]any{"chats": chats}, false
	case maxclient.OpChatHistory:
		var p struct {
			ChatID   int64 `json:"chatId"`
			From     int64 `json:"from"`
			Forward  int   `json:"forward"`
			Backward int   `json:"backward"`
		}
		_ = json.Unmarshal(req.Payload, &p)
		f.requests++
		if f.failFirst > 0 {
			f.failFirst--
			return map[string]any{"error": "server.error", "message": "try later"}, true
		}
		return map[string]any{"messages": historyPage(f.history[p.ChatID], p.From, p.Backward, p.Forward, f.pageSize)}, false
	case maxclient.OpMsgSend:
		var p struct {
			ChatID  int64 `json:"chatId"`
			Message struct {
				Text string `json:"text"`
			} `json:"message"`
		}
		_ = json.Unmarshal(req.Payload, &p)
		msg := f.addLocked(p.ChatID, 1)
		f.history[p.ChatID][len(f.history[p.ChatID])-1].Sender = testSelf
		msg.Sender = testSelf
		return map[string]any{"chatId": p.ChatID, "message": msg}, false
	default:
		return map[string]any{}, false
	}
}

// nowLocked is the time at the fake MAX: that of the newest message.
func (f *fakeMAX) nowLocked() (now int64) {
	for _, msgs := range f.history {
		if len(msgs) > 0 {
			now = max(now, msgs[len(msgs)-1].Time)
		}
	}
	return now + 1
}

func historyPage(msgs []maxMessage, from int64, backward, forward, pageSize int) []maxMessage {
	split, _ := slices.BinarySearchFunc(msgs, from, func(m maxMessage, t int64) int { return int(m.Time - t) })
	older, newer := msgs[:split], msgs[split:]
	backward, forward = min(backward, pageSize, len(older)), min(forward, pageSize, len(newer))
	return slices.Concat(older[len(older)-backward:], newer[:forward])
}

func (f *fakeMAX) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
	if err != nil {
		return
	}
	defer conn.CloseNow()
	f.mu.Lock()
	f.conn = conn
	f.mu.Unlock()
	for {
		_, data, err := conn.Read(context.Background())
		if err != nil {
			return
		}
		req, err := maxclient.DecodeFrame(data)
		if err != nil {
			f.t.Errorf("fake MAX: %v", err)
			return
		}
		answer := func() {
			f.mu.Lock()
			before := f.before[req.Opcode]
			f.mu.Unlock()
			if before != nil {
				var got gotRequest
				_ = json.Unmarshal(req.Payload, &got)
				before(got)
			}
			payload, isErr := f.answer(req)
			cmd := maxclient.CmdResponse
			if isErr {
				cmd = maxclient.CmdError
			}
			f.send(conn, cmd, req.Seq, req.Opcode, payload)
		}
		if held := f.heldBy(req); held != nil {
			go func() {
				<-held
				answer()
			}()
			continue
		}
		answer()
	}
}

func (f *fakeMAX) heldBy(req *maxclient.Frame) chan struct{} {
	var p struct {
		ChatIDs []int64 `json:"chatIds"`
	}
	if req.Opcode != maxclient.OpChatInfo || json.Unmarshal(req.Payload, &p) != nil || len(p.ChatIDs) == 0 {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.held[p.ChatIDs[0]]
}

func (f *fakeMAX) send(conn *websocket.Conn, cmd maxclient.Command, seq int64, opcode maxclient.Opcode, payload any) {
	raw, _ := json.Marshal(payload)
	data, _ := json.Marshal(maxclient.Frame{Ver: maxclient.ProtocolVersion, Cmd: cmd, Seq: seq, Opcode: opcode, Payload: raw})
	_ = conn.Write(context.Background(), websocket.MessageText, data)
}

// add adds messages to a chat's history: the texts are "<chat>-<number>".
func (f *fakeMAX) add(chatID int64, count int) (last maxMessage) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.addLocked(chatID, count)
}

func (f *fakeMAX) addLocked(chatID int64, count int) (last maxMessage) {
	msgs := f.history[chatID]
	for range count {
		n := int64(len(msgs) + 1)
		last = maxMessage{ID: chatID*1_000_000 + n, ChatID: chatID, Sender: testOther, Text: fmt.Sprintf("%d-%d", chatID, n),
			Time: max(time.Now().Add(-f.age).UnixMilli(), f.nowLocked()), Type: "USER"}
		msgs = append(msgs, last)
		f.history[chatID] = msgs
	}
	return last
}

// say adds a message and sends it to the connected client.
func (f *fakeMAX) say(chatID int64, attaches ...map[string]any) maxMessage {
	msg := f.add(chatID, 1)
	msg.Attaches = attaches
	f.push(maxclient.OpNotifMessage, map[string]any{"chatId": chatID, "message": msg})
	return msg
}

// push sends an event to the connected client.
func (f *fakeMAX) push(opcode maxclient.Opcode, payload any) {
	f.mu.Lock()
	conn := f.conn
	f.mu.Unlock()
	f.send(conn, maxclient.CmdRequest, 1, opcode, payload)
}

type fakeMatrix struct {
	bridgev2.MatrixConnector
	mu    sync.Mutex
	rooms int

	puppets bool // double puppeting is on
	unread  []string
	uploads int
	sent    map[id.RoomID][]string
	events  []sentEvent // the same with more details
	created []*mautrix.ReqCreateRoom
	deleted []id.RoomID
	states  []status.BridgeState
	refused map[id.EventID]string
}

func (m *fakeMatrix) Init(*bridgev2.Bridge)       {}
func (m *fakeMatrix) Start(context.Context) error { return nil }
func (m *fakeMatrix) PreStop()                    {}
func (m *fakeMatrix) Stop()                       {}
func (m *fakeMatrix) GetCapabilities() *bridgev2.MatrixCapabilities {
	return &bridgev2.MatrixCapabilities{}
}
func (m *fakeMatrix) ServerName() string            { return "k" }
func (m *fakeMatrix) BotIntent() bridgev2.MatrixAPI { return &fakeIntent{m: m, mxid: "@maxbot:k"} }
func (m *fakeMatrix) ParseGhostMXID(userID id.UserID) (networkid.UserID, bool) {
	ghostID, isGhost := strings.CutPrefix(strings.TrimSuffix(string(userID), ":k"), "@max_")
	return networkid.UserID(ghostID), isGhost
}
func (m *fakeMatrix) FormatGhostMXID(userID networkid.UserID) id.UserID {
	return id.UserID("@max_" + string(userID) + ":k")
}
func (m *fakeMatrix) GhostIntent(userID networkid.UserID) bridgev2.MatrixAPI {
	return &fakeIntent{m: m, mxid: m.FormatGhostMXID(userID)}
}
func (m *fakeMatrix) NewUserIntent(_ context.Context, userID id.UserID, _ string) (bridgev2.MatrixAPI, string, error) {
	if m.puppets {
		return &fakeIntent{m: m, mxid: userID}, "", nil
	}
	return nil, "", nil
}
func (m *fakeMatrix) SendBridgeStatus(_ context.Context, state *status.BridgeState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.states = append(m.states, *state)
	return nil
}
func (m *fakeMatrix) SendMessageStatus(_ context.Context, status *bridgev2.MessageStatus, info *bridgev2.MessageStatusEventInfo) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if status.InternalError != nil {
		m.refused[info.SourceEventID] = status.InternalError.Error()
	}
}
func (m *fakeMatrix) GetPowerLevels(context.Context, id.RoomID) (*event.PowerLevelsEventContent, error) {
	return &event.PowerLevelsEventContent{}, nil
}
func (m *fakeMatrix) GetMembers(context.Context, id.RoomID) (map[id.UserID]*event.MemberEventContent, error) {
	return map[id.UserID]*event.MemberEventContent{}, nil
}
func (m *fakeMatrix) GetMemberInfo(context.Context, id.RoomID, id.UserID) (*event.MemberEventContent, error) {
	return &event.MemberEventContent{Membership: event.MembershipJoin}, nil
}
func (m *fakeMatrix) GenerateDeterministicRoomID(networkid.PortalKey) id.RoomID { return "" }

type sentEvent struct {
	sender  id.UserID
	room    id.RoomID
	content *event.Content
}

type fakeIntent struct {
	bridgev2.MatrixAPI
	m    *fakeMatrix
	mxid id.UserID
}

func (i *fakeIntent) GetMXID() id.UserID   { return i.mxid }
func (i *fakeIntent) IsDoublePuppet() bool { return false }
func (i *fakeIntent) UploadMediaStream(_ context.Context, _ id.RoomID, _ int64, _ bool, cb bridgev2.FileStreamCallback) (id.ContentURIString, *event.EncryptedFileInfo, error) {
	var data bytes.Buffer
	if _, err := cb(&data); err != nil {
		return "", nil, bridgev2.CallbackError{Type: "write", Wrapped: err}
	}
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	i.m.uploads++
	return id.ContentURIString(fmt.Sprintf("mxc://k/%d-%s", i.m.uploads, data.Bytes())), nil, nil
}

// DownloadMediaToFile has files whose contents are the last part of their addresses.
func (i *fakeIntent) DownloadMediaToFile(_ context.Context, uri id.ContentURIString, _ *event.EncryptedFileInfo, _ bool, callback func(*os.File) error) error {
	data := strings.TrimPrefix(string(uri), "mxc://k/")
	if data == "gone" {
		return errors.New("not found")
	}
	file, err := os.CreateTemp("", "max-test-*")
	if err != nil {
		return err
	}
	defer func() {
		_ = file.Close()
		_ = os.Remove(file.Name())
	}()
	if _, err = file.WriteString(data); err != nil {
		return err
	}
	if err = callback(file); err != nil {
		return bridgev2.CallbackError{Type: "read", Wrapped: err}
	}
	return nil
}
func (i *fakeIntent) SendMessage(_ context.Context, roomID id.RoomID, evtType event.Type, content *event.Content, _ *bridgev2.MatrixSendExtra) (*mautrix.RespSendEvent, error) {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	var body string
	switch parsed := content.Parsed.(type) {
	case *event.MessageEventContent:
		describe := func(msg *event.MessageEventContent) string {
			return strings.TrimSpace(msg.Body + " " + string(msg.URL))
		}
		if body = describe(parsed); parsed.NewContent != nil {
			body = fmt.Sprintf("edit %s: %s", parsed.RelatesTo.EventID, describe(parsed.NewContent))
		}
	case *event.RedactionEventContent:
		body = "redact " + string(parsed.Redacts)
	default:
		body = evtType.Type
	}
	if i.mxid == "@maxbot:k" {
		body = "bot: " + body
	}
	i.m.sent[roomID] = append(i.m.sent[roomID], body)
	i.m.events = append(i.m.events, sentEvent{i.mxid, roomID, content})
	return &mautrix.RespSendEvent{EventID: id.EventID(fmt.Sprintf("$%s-%d", roomID, len(i.m.sent[roomID])))}, nil
}
func (i *fakeIntent) SendState(context.Context, id.RoomID, event.Type, string, *event.Content, time.Time) (*mautrix.RespSendEvent, error) {
	return &mautrix.RespSendEvent{EventID: "$state"}, nil
}
func (i *fakeIntent) CreateRoom(_ context.Context, req *mautrix.ReqCreateRoom) (id.RoomID, error) {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	i.m.rooms++
	i.m.created = append(i.m.created, req)
	return id.RoomID(fmt.Sprintf("!%d:k", i.m.rooms)), nil
}
func (i *fakeIntent) DeleteRoom(_ context.Context, roomID id.RoomID, _ bool) error {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	i.m.deleted = append(i.m.deleted, roomID)
	return nil
}
func (i *fakeIntent) SetDisplayName(context.Context, string) error              { return nil }
func (i *fakeIntent) SetAvatarURL(context.Context, id.ContentURIString) error   { return nil }
func (i *fakeIntent) SetExtraProfileMeta(context.Context, any) error            { return nil }
func (i *fakeIntent) SetProfile(context.Context, any) error                     { return nil }
func (i *fakeIntent) EnsureInvited(context.Context, id.RoomID, id.UserID) error { return nil }
func (i *fakeIntent) EnsureJoined(context.Context, id.RoomID, ...bridgev2.EnsureJoinedParams) error {
	return nil
}
func (i *fakeIntent) MarkRead(context.Context, id.RoomID, id.EventID, time.Time) error { return nil }
func (i *fakeIntent) MarkUnread(_ context.Context, roomID id.RoomID, unread bool) error {
	i.m.mu.Lock()
	defer i.m.mu.Unlock()
	i.m.unread = append(i.m.unread, fmt.Sprint(i.mxid, roomID, unread))
	return nil
}

type testBridge struct {
	t      *testing.T
	max    *fakeMAX
	matrix *fakeMatrix
	br     *bridgev2.Bridge
	login  *bridgev2.UserLogin
}

// Set once for all tests: stopping a bridge doesn't wait for the events that its portals are
// handling, so one of them may still read this while the next test starts.
func init() { historyRetryDelay = 10 * time.Millisecond }

// testLog writes to the log of a test until it ends. An event that is still being handled then may
// log that it failed, and logging to a test that has ended panics.
type testLog struct {
	mu    sync.Mutex
	t     *testing.T
	ended bool
}

func (l *testLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.ended {
		l.t.Logf("%s", bytes.TrimSpace(p))
	}
	return len(p), nil
}

func (l *testLog) end() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.ended = true
}

func newTestBridge(t *testing.T, listed ...int64) *testBridge {
	t.Helper()
	tb := &testBridge{t: t,
		max: &fakeMAX{t: t, history: map[int64][]maxMessage{}, listed: listed, pageSize: 100, age: time.Hour,
			held: map[int64]chan struct{}{}, got: map[maxclient.Opcode][]gotRequest{},
			info: map[int64]map[string]any{}, answers: map[maxclient.Opcode][]any{},
			before: map[maxclient.Opcode]func(gotRequest){}},
		matrix: &fakeMatrix{sent: map[id.RoomID][]string{}, refused: map[id.EventID]string{}},
	}
	srv := httptest.NewServer(tb.max)
	logs := &testLog{t: t}
	log := zerolog.New(logs).Level(zerolog.WarnLevel)
	db, err := dbutil.NewFromConfig("test", dbutil.Config{PoolConfig: dbutil.PoolConfig{
		Type: "sqlite3-fk-wal", URI: "file:" + filepath.Join(t.TempDir(), "test.db") + "?_txlock=immediate", MaxOpenConns: 1, MaxIdleConns: 1,
	}}, dbutil.ZeroLogger(log))
	if err != nil {
		t.Fatal(err)
	}
	mc := &MaxConnector{Config: Config{ChatSyncLimit: 1, Connection: ConnectionConfig{WebSocketURL: "ws" + strings.TrimPrefix(srv.URL, "http")}}}
	tb.br = bridgev2.NewBridge("", db, log, &bridgeconfig.BridgeConfig{
		CommandPrefix:     "!max",
		PortalEventBuffer: 64,
		Permissions:       bridgeconfig.PermissionConfig{"*": &bridgeconfig.PermissionLevelAdmin},
		Backfill:          bridgeconfig.BackfillConfig{Enabled: true, MaxInitialMessages: 50, MaxCatchupMessages: 500},
	}, tb.matrix, mc, func(*bridgev2.Bridge) bridgev2.CommandProcessor { return nil })
	ctx := log.WithContext(context.Background())
	if err = tb.br.StartConnectors(ctx); err != nil {
		t.Fatal(err)
	}
	user, err := tb.br.GetUserByMXID(ctx, "@u:k")
	if err != nil {
		t.Fatal(err)
	}
	tb.login, err = user.NewLogin(ctx, &database.UserLogin{ID: makeUserLoginID(testSelf), RemoteName: "Self",
		Metadata: &UserLoginMetadata{Token: "good", DeviceID: "d"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		tb.br.Stop()
		srv.CloseClientConnections()
		srv.Close()
		logs.end()
	})
	return tb
}

func (tb *testBridge) client() *MaxClient { return tb.login.Client.(*MaxClient) }

func (tb *testBridge) connect() {
	tb.t.Helper()
	tb.client().Connect(tb.login.Log.WithContext(context.Background()))
	tb.eventually("connected", func() bool { return tb.client().loggedIn.Load() })
}

func (tb *testBridge) eventually(what string, ok func() bool) {
	tb.t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	tb.t.Fatalf("timed out: %s", what)
}

// expect waits for a chat's room to contain exactly the messages from the first number to the
// last, in order, after what was there before. It returns the notices of the bot in between.
func (tb *testBridge) expect(what string, chatID int64, before, first, last int) (now int, notices []string) {
	tb.t.Helper()
	var got []string
	read := func() bool {
		tb.matrix.mu.Lock()
		defer tb.matrix.mu.Unlock()
		for _, bodies := range tb.matrix.sent {
			// The room of the chat is the one with its messages
			if slices.ContainsFunc(bodies, func(body string) bool { return strings.HasPrefix(body, fmt.Sprintf("%d-", chatID)) }) {
				got = slices.Clone(bodies)
			}
		}
		return slices.Contains(got[min(before, len(got)):], fmt.Sprintf("%d-%d", chatID, last))
	}
	for deadline := time.Now().Add(10 * time.Second); !read() && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // anything else that shouldn't be there
	read()
	next := first
	for _, body := range got[min(before, len(got)):] {
		if notice, ok := strings.CutPrefix(body, "bot: "); ok {
			notices = append(notices, notice)
			continue
		}
		if want := fmt.Sprintf("%d-%d", chatID, next); body != want {
			tb.t.Fatalf("%s: got %q where %q should be (%d messages)", what, body, want, len(got)-before)
		}
		next++
	}
	if next != last+1 {
		tb.t.Fatalf("%s: the last message is %d, want %d", what, next-1, last)
	}
	return len(got), notices
}

func TestCatchUpAfterDowntime(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.max.add(7, 3)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 3)

	// More than one page, and less than the limit
	tb.client().Disconnect()
	tb.max.add(7, 250)
	tb.connect()
	n, notices := tb.expect("250 missed", 7, n, 4, 253)
	if len(notices) > 0 {
		t.Fatalf("notices: %q", notices)
	}
	tb.max.say(7)
	n, _ = tb.expect("live", 7, n, 254, 254)

	// More than the limit: the newest ones, and a notice
	tb.client().Disconnect()
	tb.max.add(7, 700)
	tb.connect()
	n, notices = tb.expect("700 missed", 7, n, 455, 954)
	if len(notices) != 1 || !strings.Contains(notices[0], "newest 500") {
		t.Fatalf("notices: %q", notices)
	}

	// One request is enough when little was missed
	tb.client().Disconnect()
	tb.max.add(7, 2)
	tb.max.mu.Lock()
	tb.max.requests = 0
	tb.max.mu.Unlock()
	tb.connect()
	tb.expect("2 missed", 7, n, 955, 956)
	tb.max.mu.Lock()
	defer tb.max.mu.Unlock()
	if tb.max.requests != 1 {
		t.Errorf("%d history requests for 2 messages", tb.max.requests)
	}
}

// A new message in a chat that hasn't been synced yet doesn't hide the ones missed before it.
func TestCatchUpBeforeNewMessage(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.connect()
	tb.max.add(8, 1)
	tb.max.say(8) // creates the room
	n, _ := tb.expect("new room", 8, 0, 1, 2)

	tb.client().Disconnect()
	tb.max.add(8, 5)
	tb.connect() // chat 8 isn't among the listed ones
	tb.max.say(8)
	tb.max.say(8)
	n, _ = tb.expect("5 missed, 2 new", 8, n, 3, 9)

	// Errors on the way: tried again
	tb.client().Disconnect()
	tb.max.add(8, 3)
	tb.max.mu.Lock()
	tb.max.failFirst = 2
	tb.max.mu.Unlock()
	tb.connect()
	tb.max.say(8)
	n, notices := tb.expect("after errors", 8, n, 10, 13)
	if len(notices) > 0 {
		t.Fatalf("notices: %q", notices)
	}

	// More errors than that: the room is told, and the next message is bridged as usual
	tb.client().Disconnect()
	tb.max.add(8, 3)
	tb.max.mu.Lock()
	tb.max.failFirst = 1000
	tb.max.mu.Unlock()
	tb.connect()
	tb.max.say(8)
	n, notices = tb.expect("failed", 8, n, 17, 17)
	if len(notices) != 1 || !strings.Contains(notices[0], "could not be fetched") {
		t.Fatalf("notices: %q", notices)
	}
	tb.max.mu.Lock()
	tb.max.failFirst = 0
	tb.max.mu.Unlock()
	tb.max.say(8)
	if _, notices = tb.expect("after the failure", 8, n, 18, 18); len(notices) > 0 {
		t.Fatalf("notices: %q", notices)
	}
}

// A message sent from Matrix doesn't hide the ones missed before it either.
func TestCatchUpBeforeSending(t *testing.T) {
	tb := newTestBridge(t, 7)
	tb.connect()
	tb.max.say(8)
	n, _ := tb.expect("new room", 8, 0, 1, 1)
	portal, err := tb.br.GetExistingPortalByKey(context.Background(), tb.client().makePortalKey(8, maxclient.ChatTypeDialog))
	if err != nil {
		t.Fatal(err)
	}

	tb.client().Disconnect()
	tb.max.add(8, 120)
	tb.connect()
	tb.br.QueueMatrixEvent(tb.login.Log.WithContext(context.Background()), &event.Event{
		Type: event.EventMessage, ID: "$sent", RoomID: portal.MXID, Sender: "@u:k",
		Content: event.Content{Parsed: &event.MessageEventContent{MsgType: event.MsgText, Body: "hello"}},
	})
	n, _ = tb.expect("120 missed", 8, n, 2, 121)
	tb.eventually("the message is sent", func() bool {
		tb.max.mu.Lock()
		defer tb.max.mu.Unlock()
		return len(tb.max.history[8]) == 122
	})
	tb.max.say(8)
	tb.expect("live", 8, n, 123, 123)
}

// fakeHistory answers like MAX might: it isn't known whether the start time is included in the
// messages before it, nor how many messages a page has at most.
type fakeHistory struct {
	msgs      []maxMessage
	inclusive bool
	pageSize  int
	requests  int
}

func (f *fakeHistory) GetHistory(_ context.Context, _, from int64, backward, forward int) ([]*maxclient.Message, error) {
	f.requests++
	var page []maxMessage
	if backward > 0 {
		before := from
		if f.inclusive {
			before++
		}
		page = historyPage(f.msgs, before, backward, 0, f.pageSize)
	} else {
		if !f.inclusive {
			from++
		}
		page = historyPage(f.msgs, from, 0, forward, f.pageSize)
	}
	var out []*maxclient.Message
	for _, msg := range page {
		out = append(out, &maxclient.Message{ID: maxclient.Int(msg.ID), Time: maxclient.Int(msg.Time)})
	}
	return out, nil
}

func TestFetchNewer(t *testing.T) {
	const start = 1_700_000_000_000
	history := func(count int, sameTime int) (msgs []maxMessage) {
		for i := range count {
			msgs = append(msgs, maxMessage{ID: int64(i + 1), Time: start + int64(i/sameTime)*1000})
		}
		return msgs
	}
	for _, inclusive := range []bool{false, true} {
		for _, pageSize := range []int{100, 30} {
			for _, sameTime := range []int{1, 3} {
				for _, tc := range []struct{ missed, limit, first, last, maxRequests int }{
					{missed: 0, limit: 500, maxRequests: 1},
					{missed: 3, limit: 500, first: 11, last: 13, maxRequests: 1},
					{missed: 98, limit: 500, first: 11, last: 108, maxRequests: 6},
					{missed: 250, limit: 500, first: 11, last: 260, maxRequests: 12},
					{missed: 500, limit: 500, first: 11, last: 510, maxRequests: 22},
					{missed: 700, limit: 500, first: 211, last: 710, maxRequests: 22},
					{missed: 700, limit: 20, first: 691, last: 710, maxRequests: 3},
				} {
					name := fmt.Sprintf("%d of %d, inclusive %v, page %d, %d at a time", tc.missed, tc.limit, inclusive, pageSize, sameTime)
					msgs := history(10+tc.missed, sameTime)
					f := &fakeHistory{msgs: msgs, inclusive: inclusive, pageSize: pageSize}
					anchor, newest := msgs[9], msgs[len(msgs)-1]
					got, skipped, err := fetchNewer(context.Background(), f, 1, anchor.Time, anchor.ID, newest.Time, tc.limit)
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					if skipped != (tc.missed > tc.limit) {
						t.Errorf("%s: skipped = %v", name, skipped)
					}
					// bridgev2 has bridged up to 10 already; same-time ones are dropped by ID there
					got = slices.DeleteFunc(got, func(m *maxclient.Message) bool { return m.ID <= 10 })
					want := tc.last - tc.first + 1
					if tc.missed == 0 {
						want = 0
					}
					if len(got) != want {
						t.Errorf("%s: got %d messages, want %d", name, len(got), want)
						continue
					}
					for i, msg := range got {
						if int(msg.ID) != tc.first+i {
							t.Errorf("%s: message %d is %d, want %d", name, i, msg.ID, tc.first+i)
							break
						}
					}
					if f.requests > tc.maxRequests {
						t.Errorf("%s: %d requests", name, f.requests)
					}
				}
			}
		}
	}
}

// The room is told that media is missing, but not the link to it.
func TestFailedMediaNotice(t *testing.T) {
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/big" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		_, _ = w.Write(make([]byte, 2000))
	}))
	defer media.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	tb := newTestBridge(t, 7)
	tb.client().main.Config.MaxMediaSize = 1000
	tb.max.add(7, 1)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)
	const failed = "Failed to bridge photo attachment"
	for link, want := range map[string]string{
		gone.URL + "/x?sig=SECRET":    failed + ", open MAX to view it",
		media.URL + "/x?sig=SECRET":   failed + ", open MAX to view it",
		media.URL + "/big?sig=SECRET": failed + " (it's too large), open MAX to view it",
	} {
		tb.max.say(7, map[string]any{"_type": "PHOTO", "baseUrl": link})
		tb.eventually(want, func() bool {
			tb.matrix.mu.Lock()
			defer tb.matrix.mu.Unlock()
			for _, bodies := range tb.matrix.sent {
				if len(bodies) >= n+2 {
					if !slices.Contains(bodies[n:], want) {
						t.Errorf("%s: got %q, want %q", link, bodies[n:], want)
					}
					n = len(bodies)
					return true
				}
			}
			return false
		})
	}
}

func TestValidateConfigProxy(t *testing.T) {
	for proxy, valid := range map[string]bool{
		"":                             true,
		"socks5://user:pass@host:1080": true,
		"http://host:3128":             true,
		"host:3128":                    false,
		"http://u:hunter2@host:x":      false,
	} {
		mc := &MaxConnector{Config: Config{Connection: ConnectionConfig{Proxy: proxy}}}
		err := mc.ValidateConfig()
		if (err == nil) != valid || err != nil && (strings.Contains(err.Error(), "hunter2") || !strings.Contains(err.Error(), "connection.proxy")) {
			t.Errorf("%q: %v", proxy, err)
		}
	}
}

func TestAfterRefusal(t *testing.T) {
	for _, tc := range []struct {
		code, message string
		refusals      int
		pause         time.Duration
		giveUp        bool
	}{
		{code: "login.token", refusals: 1, giveUp: true},
		{code: "FAIL_LOGIN_TOKEN", refusals: 1, giveUp: true},
		{code: "error", message: "FAIL_LOGOUT_ALL", refusals: 1, giveUp: true},
		{code: "login.limit", refusals: 1, pause: time.Minute},
		{code: "auth.request.limit", refusals: 3, pause: 4 * time.Minute},
		{code: "session.limit", refusals: 1000, pause: time.Hour},
		{code: "login.token.flood", refusals: 20, pause: time.Hour},
		{code: "session.strange", refusals: 1, pause: time.Minute},
		{code: "session.strange", refusals: maxUnknownRefusals - 1, pause: 32 * time.Minute},
		{code: "session.strange", refusals: maxUnknownRefusals, giveUp: true},
		{code: "server.error", refusals: 1000},
		{code: "unknown", refusals: 1000},
		{code: "version.outdated", refusals: 1, pause: time.Minute},
		{code: "auth.version", refusals: 1000, pause: time.Hour},
	} {
		pause, giveUp := afterRefusal(&maxclient.Error{Opcode: maxclient.OpLogin, Code: tc.code, Message: tc.message}, tc.refusals)
		if pause != tc.pause || giveUp != tc.giveUp {
			t.Errorf("%s %s, refusal %d: %v %v, want %v %v", tc.code, tc.message, tc.refusals, pause, giveUp, tc.pause, tc.giveUp)
		}
	}
}

// A connection ends by resetting the client, so the next one only starts after that.
func TestQuickReconnect(t *testing.T) {
	tb := newTestBridge(t)
	for i := range 20 {
		tb.connect()
		tb.client().Disconnect()
		tb.connect()
		time.Sleep(5 * time.Millisecond)
		if _, err := tb.client().requireClient(); err != nil {
			t.Fatalf("connection %d: %v", i, err)
		}
		tb.client().Disconnect()
	}

	// One that takes long to end
	<-tb.client().runDone
	previous := make(chan struct{})
	tb.client().runDone = previous
	tb.client().Connect(tb.login.Log.WithContext(context.Background()))
	time.Sleep(50 * time.Millisecond)
	if tb.client().loggedIn.Load() {
		t.Error("connected before the previous connection had ended")
	}
	close(previous)
	tb.eventually("connected", func() bool { return tb.client().loggedIn.Load() })
}

func TestLoginRefused(t *testing.T) {
	last := func(tb *testBridge) (state status.BridgeState) {
		tb.matrix.mu.Lock()
		defer tb.matrix.mu.Unlock()
		if len(tb.matrix.states) > 0 {
			state = tb.matrix.states[len(tb.matrix.states)-1]
		}
		return state
	}
	for code, want := range map[string]status.BridgeState{
		"FAIL_LOGIN_TOKEN": {StateEvent: status.StateBadCredentials, Error: StateCodeLoggedOut},
		"login.limit":      {StateEvent: status.StateTransientDisconnect, Error: StateCodeLoginRefused},
		"auth.strange":     {StateEvent: status.StateTransientDisconnect, Error: StateCodeLoginRefused},
		"server.error":     {StateEvent: status.StateTransientDisconnect, Error: StateCodeConnectFailed},
	} {
		t.Run(code, func(t *testing.T) {
			tb := newTestBridge(t)
			tb.max.loginErr = code
			tb.client().Connect(tb.login.Log.WithContext(context.Background()))
			tb.eventually("state "+string(want.Error), func() bool {
				got := last(tb)
				return got.StateEvent == want.StateEvent && got.Error == want.Error
			})
			if !tb.client().IsLoggedIn() {
				t.Error("the token is gone")
			}
		})
	}
}
