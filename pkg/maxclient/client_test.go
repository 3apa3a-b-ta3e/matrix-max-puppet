// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/rs/zerolog"
)

// fakeServer is a minimal in-process imitation of the MAX WebSocket API.
func fakeServer(t *testing.T) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Origin") != DefaultOrigin {
			http.Error(w, "bad origin", http.StatusForbidden)
			return
		}
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{InsecureSkipVerify: true})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		ctx := context.Background()
		var writeLock sync.Mutex
		send := func(f Frame) {
			data, err := encodeFrame(f.Cmd, f.Seq, f.Opcode, f.Payload)
			if err != nil {
				t.Errorf("fake server encode: %v", err)
				return
			}
			writeLock.Lock()
			_ = conn.Write(ctx, websocket.MessageBinary, data)
			writeLock.Unlock()
		}
		for {
			_, data, err := conn.Read(ctx)
			if err != nil {
				return
			}
			decoded, err := decodeFrame(data)
			if err != nil {
				t.Errorf("fake server decode: %v", err)
				continue
			}
			req := *decoded
			resp := Frame{Ver: ProtocolVersion, Cmd: CmdResponse, Seq: req.Seq, Opcode: req.Opcode}
			switch req.Opcode {
			case OpSessionInit:
				var p struct {
					DeviceID  string    `json:"deviceId"`
					UserAgent UserAgent `json:"userAgent"`
				}
				_ = json.Unmarshal(req.Payload, &p)
				if p.DeviceID == "" || p.UserAgent.DeviceType != "WEB" {
					resp.Cmd = CmdError
					resp.Payload = json.RawMessage(`{"error":"proto.payload","message":"bad handshake"}`)
				} else {
					resp.Payload = json.RawMessage(`{}`)
				}
			case OpLogin:
				var p struct {
					Token string `json:"token"`
				}
				_ = json.Unmarshal(req.Payload, &p)
				if p.Token == "login2" {
					// The mobile LOGIN: profile and contacts come in a LOGIN2
					resp.Payload = json.RawMessage(`{"login2Flags":{"profileEnabled":true,"contactEnabled":true},"chats":[],"time":1000}`)
				} else if p.Token != "good" {
					resp.Cmd = CmdError
					resp.Payload = json.RawMessage(`{"error":"login.token","message":"invalid token"}`)
				} else {
					resp.Payload = json.RawMessage(`{"profile":{"contact":{"id":42,"names":[{"firstName":"Test","type":"ONEME"}]}},"chats":[{"id":7,"type":"DIALOG","participants":{"42":0,"45":0}}],"time":1000}`)
				}
				// Send an unrelated event with the same seq number before the response,
				// to make sure events aren't mistaken for responses.
				send(Frame{Ver: ProtocolVersion, Cmd: CmdRequest, Seq: req.Seq, Opcode: OpNotifTyping, Payload: json.RawMessage(`{"chatId":7,"userId":45}`)})
			case OpLogin2:
				var p struct {
					NeedProfile  bool   `json:"needProfile"`
					ContactsSync *int64 `json:"contactsSync"`
					ConfigHash   string `json:"configHash"`
				}
				_ = json.Unmarshal(req.Payload, &p)
				if !p.NeedProfile || p.ContactsSync == nil || p.ConfigHash == "" {
					resp.Cmd = CmdError
					resp.Payload = json.RawMessage(`{"error":"proto.payload","message":"bad login2"}`)
				} else {
					resp.Payload = json.RawMessage(`{"profile":{"contact":{"id":43,"names":[{"firstName":"Mobile","type":"ONEME"}]}},"contactInfos":[{"id":45}]}`)
				}
			case OpMsgSend:
				resp.Payload = json.RawMessage(`{"chatId":7,"message":{"id":"900","sender":42,"text":"hi","time":2000,"type":"USER"}}`)
			case OpFileUpload:
				resp.Payload = json.RawMessage(`{"info":[{"url":"` + "http://" + r.Host + `/upload","fileId":555,"token":"tok"}]}`)
			default:
				resp.Payload = json.RawMessage(`{}`)
			}
			send(resp)
		}
	}))
}

func newTestClient(t *testing.T, srv *httptest.Server) *Client {
	t.Helper()
	cli := New(Config{
		WebSocketURL: "ws" + strings.TrimPrefix(srv.URL, "http"),
		DeviceID:     "test-device",
	}, zerolog.Nop())
	if err := cli.Connect(context.Background()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(cli.Close)
	return cli
}

func TestClientLoginFlow(t *testing.T) {
	srv := fakeServer(t)
	defer srv.Close()
	cli := newTestClient(t, srv)

	events := make(chan *Frame, 10)
	cli.SetEventHandler(func(f *Frame) { events <- f })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cli.Handshake(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	resp, err := cli.Login(ctx, "good", SyncState{}, 40)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if resp.Profile.Contact.ID != 42 || len(resp.Chats) != 1 || resp.Chats[0].Type != ChatTypeDialog {
		t.Errorf("unexpected login response: %+v", resp)
	}
	select {
	case evt := <-events:
		if evt.Opcode != OpNotifTyping {
			t.Errorf("unexpected event opcode %d", evt.Opcode)
		}
	case <-time.After(2 * time.Second):
		t.Error("event wasn't dispatched")
	}

	sent, err := cli.SendMessage(ctx, SendMessageParams{ChatID: 7, Text: "hi"})
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	if sent.ID != 900 || sent.ChatID != 7 {
		t.Errorf("unexpected sent message: %+v", sent)
	}
}

func TestClientAPIError(t *testing.T) {
	srv := fakeServer(t)
	defer srv.Close()
	cli := newTestClient(t, srv)
	ctx := context.Background()
	_ = cli.Handshake(ctx)
	_, err := cli.Login(ctx, "bad", SyncState{}, 40)
	var apiErr *Error
	if !errors.As(err, &apiErr) {
		t.Fatalf("expected *Error, got %v", err)
	}
	if apiErr.Code != "login.token" || apiErr.Opcode != OpLogin || !apiErr.IsInvalidToken() {
		t.Errorf("unexpected error: %+v", apiErr)
	}
}

func TestClientConcurrentRequests(t *testing.T) {
	srv := fakeServer(t)
	defer srv.Close()
	cli := newTestClient(t, srv)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := cli.SendMessage(ctx, SendMessageParams{ChatID: 7, Text: "x"}); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestClientCloseUnblocksRequests(t *testing.T) {
	srv := fakeServer(t)
	defer srv.Close()
	cli := newTestClient(t, srv)
	cli.Close()
	if _, err := cli.Request(context.Background(), OpPing, nil); !errors.Is(err, ErrClosed) {
		t.Errorf("expected ErrClosed, got %v", err)
	}
	select {
	case <-cli.Done():
	case <-time.After(time.Second):
		t.Error("Done channel not closed")
	}
}

func TestUploadFileWaitsForAttachNotification(t *testing.T) {
	var cli *Client
	mux := http.NewServeMux()
	wsSrv := fakeServer(t)
	defer wsSrv.Close()
	uploaded := make(chan struct{})
	mux.HandleFunc("/upload", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Content-Range") != "0-4/5" {
			t.Errorf("unexpected Content-Range %q", r.Header.Get("Content-Range"))
		}
		close(uploaded)
		w.WriteHeader(http.StatusOK)
	})
	uploadSrv := httptest.NewServer(mux)
	defer uploadSrv.Close()

	cli = newTestClient(t, wsSrv)
	// The fake WS server builds the upload URL from its own host, so redirect uploads.
	cli.media.Transport = rewriteTransport{target: uploadSrv.URL}
	go func() {
		<-uploaded
		time.Sleep(50 * time.Millisecond)
		cli.resolveAttachWaiter(json.RawMessage(`{"fileId": 555}`))
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	fileID, err := cli.UploadFile(ctx, strings.NewReader("hello"), 5, "a.txt")
	if err != nil {
		t.Fatal(err)
	}
	if fileID != 555 {
		t.Errorf("unexpected file ID %d", fileID)
	}
	if time.Since(start) > 3*time.Second {
		t.Error("upload didn't return promptly after attach notification")
	}
}

type rewriteTransport struct{ target string }

func (rt rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	u := *req.URL
	target := strings.TrimPrefix(rt.target, "http://")
	u.Host = target
	newReq := req.Clone(req.Context())
	newReq.URL = &u
	newReq.Host = target
	return http.DefaultTransport.RoundTrip(newReq)
}

func TestClientLogin2(t *testing.T) {
	srv := fakeServer(t)
	defer srv.Close()
	cli := newTestClient(t, srv)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cli.Handshake(ctx); err != nil {
		t.Fatalf("handshake: %v", err)
	}
	resp, err := cli.Login(ctx, "login2", SyncState{}, 40)
	if err != nil {
		t.Fatalf("login: %v", err)
	}
	if resp.Profile == nil || resp.Profile.Contact.ID != 43 || len(resp.Contacts) != 1 || resp.Contacts[0].ID != 45 {
		t.Errorf("profile and contacts from LOGIN2 missing: %+v", resp)
	}
}
