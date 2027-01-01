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
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// Files from Matrix reach MAX as they are, and what MAX can't take is refused with the reason.
func TestMediaToMAX(t *testing.T) {
	tb := newTestBridge(t, 7)
	var lock sync.Mutex
	var got []string
	uploads := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		desc := r.URL.Path + " " + r.Header.Get("Content-Range")
		if r.URL.Path == "/photo" {
			file, header, err := r.FormFile("file")
			if err != nil {
				t.Error(err)
				return
			}
			data, _ := io.ReadAll(file)
			desc += fmt.Sprintf("%s %s %s", header.Filename, header.Header.Get("Content-Type"), data)
		} else {
			data, _ := io.ReadAll(r.Body)
			desc += fmt.Sprintf(" %s %s", r.Header.Get("Content-Disposition"), data)
		}
		if r.ContentLength <= 0 {
			t.Errorf("%s has no length", desc)
		}
		lock.Lock()
		got = append(got, desc)
		lock.Unlock()
		_, _ = io.WriteString(w, `{"photos":{"p":{"token":"photo token"}}}`)
		switch r.URL.Path {
		case "/file":
			tb.max.push(maxclient.OpNotifAttach, map[string]any{"fileId": 555})
		case "/video":
			tb.max.push(maxclient.OpNotifAttach, map[string]any{"videoId": 666})
		}
	}))
	defer uploads.Close()
	tb.max.answers[maxclient.OpPhotoUpload] = []any{map[string]any{"url": uploads.URL + "/photo?photos=p"}}
	tb.max.answers[maxclient.OpFileUpload] = []any{map[string]any{"info": []any{map[string]any{"url": uploads.URL + "/file", "fileId": 555}}}}
	tb.max.answers[maxclient.OpVideoUpload] = []any{map[string]any{"info": []any{map[string]any{"url": uploads.URL + "/video", "videoId": 666, "token": "v"}}}}
	tb.client().main.Config.MaxMediaSize = 20
	tb.max.add(7, 1)
	tb.connect()
	tb.expect("new room", 7, 0, 1, 1)

	for i, tc := range []struct {
		msgType         event.MessageType
		name, mime, uri string
		size            int
		want, refused   string
	}{
		{event.MsgImage, "a.jpg", "image/jpeg", "picture", 7, "/photo a.jpg image/jpeg picture", ""},
		{event.MsgImage, "b.gif", "image/gif", "moving", 6, "/file 0-5/6 attachment; filename=b.gif moving", ""},
		{event.MsgImage, "c", "", "\x89PNG\r\n\x1a\nx", 0, "/photo c image/png \x89PNG\r\n\x1a\nx", ""},
		{event.MsgVideo, "d e.mp4", "video/mp4", "film", 4, "/video bytes 0-3/4 attachment; filename=d%20e.mp4 film", ""},
		{event.MsgFile, "f.txt", "text/plain", "text", 4, "/file 0-3/4 attachment; filename=f.txt text", ""},
		{event.MsgImage, "p.heic", "image/heic", "photo", 5, "/file 0-4/5 attachment; filename=p.heic photo", ""},
		{event.MsgVideo, "v.mkv", "video/x-matroska", "film", 4, "/file 0-3/4 attachment; filename=v.mkv film", ""},
		{event.MsgVideo, "w", "", "film", 4, "/video bytes 0-3/4 attachment; filename=w film", ""},
		{event.CapMsgSticker, "cat", "image/webp", "sticker", 7, "/photo cat image/webp sticker", ""},
		{event.CapMsgSticker, "dog", "image/gif", "sticker", 7, "/file 0-6/7 attachment; filename=dog sticker", ""},
		{event.MsgFile, "g.txt", "text/plain", "more than is said here", 4, "", "media too large"},
		{event.MsgFile, "h.txt", "text/plain", "x", 21, "", "media too large"},
		{event.MsgFile, "i.txt", "text/plain", "", 0, "", "the file is empty"},
		{event.MsgImage, "j.jpg", "image/jpeg", "", 0, "", "the file is empty"},
		{event.MsgFile, "k.txt", "text/plain", "gone", 4, "", "failed to download media"},
	} {
		lock.Lock()
		got = nil
		lock.Unlock()
		sent := len(tb.max.requestsFor(maxclient.OpMsgSend))
		eventID := id.EventID(fmt.Sprintf("$m%d", i))
		tb.send(1, eventID, &event.MessageEventContent{MsgType: tc.msgType, Body: tc.name, URL: id.ContentURIString("mxc://k/" + tc.uri),
			Info: &event.FileInfo{MimeType: tc.mime, Size: tc.size}})
		if tc.refused != "" {
			tb.eventually(tc.name+" refused", func() bool {
				tb.matrix.mu.Lock()
				defer tb.matrix.mu.Unlock()
				return strings.Contains(tb.matrix.refused[eventID], tc.refused)
			})
		} else {
			tb.eventually(tc.name+" sent", func() bool { return len(tb.max.requestsFor(maxclient.OpMsgSend)) == sent+1 })
		}
		lock.Lock()
		if all := strings.Join(got, "\n"); all != tc.want {
			t.Errorf("%s: MAX got %q instead of %q", tc.name, all, tc.want)
		}
		lock.Unlock()
	}
}

// The limit also holds for files whose size MAX doesn't say, and the type is found without it.
func TestMediaFromMAX(t *testing.T) {
	media := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		if r.URL.Path == "/chunked" {
			w.WriteHeader(http.StatusOK)
			w.(http.Flusher).Flush()
		}
		if r.URL.Path == "/broken" {
			w.Header().Set("Content-Length", "16")
		}
		_, _ = io.WriteString(w, strings.Repeat("\x89PNG\r\n\x1a\n", len(r.URL.Query()["x"])))
	}))
	defer media.Close()
	tb := newTestBridge(t, 7)
	tb.client().main.Config.MaxMediaSize = 16
	tb.max.add(7, 1)
	tb.connect()
	n, _ := tb.expect("new room", 7, 0, 1, 1)
	for _, tc := range []struct{ path, want string }{
		{"/?x&x", "mxc://k/1-\x89PNG\r\n\x1a\n\x89PNG\r\n\x1a"},
		{"/chunked?x&x", "mxc://k/2-\x89PNG\r\n\x1a\n\x89PNG\r\n\x1a"},
		{"/?x&x&x", "Failed to bridge photo attachment (it's too large), open MAX to view it"},
		{"/chunked?x&x&x", "Failed to bridge photo attachment (it's too large), open MAX to view it"},
		{"/broken?x", "Failed to bridge photo attachment, open MAX to view it"},
	} {
		tb.max.say(7, map[string]any{"_type": "PHOTO", "baseUrl": media.URL + tc.path})
		tb.eventually(tc.path, func() bool { return strings.Contains(strings.Join(tb.bodies(1)[n:], "\n"), tc.want) })
		n = len(tb.bodies(1))
	}
}

// Users and chats are fetched again after a while, and only so many are kept.
func TestCache(t *testing.T) {
	var c cache[int]
	ctx := context.Background()
	fetches, fail := 0, false
	get := func(id int64) int {
		value, err := c.getOrFetch(ctx, id, func(context.Context) (*int, error) {
			if fail {
				return nil, errors.New("no connection")
			}
			fetches++
			value := fetches
			return &value, nil
		})
		if err != nil {
			return -1
		}
		return *value
	}
	age := func(id int64, age time.Duration) {
		c.lock.Lock()
		defer c.lock.Unlock()
		c.entries[id] = cacheEntry[int]{c.entries[id].value, time.Now().Add(-age)}
	}
	if c.get(1) != nil || get(1) != 1 || get(1) != 1 || *c.get(1) != 1 {
		t.Error("an entry isn't kept")
	}
	age(1, cacheAge+time.Minute)
	fail = true
	if get(1) != 1 || get(2) != -1 {
		t.Error("without a connection, old entries should be used, and missing ones are an error")
	}
	fail = false
	if get(1) != 2 {
		t.Error("an old entry isn't fetched again")
	}
	value := 0
	age(1, time.Hour)
	for id := int64(10); id < 10+cacheSize; id++ {
		c.put(id, &value)
	}
	if n := len(c.all()); n > cacheSize || n < cacheSize/2 {
		t.Errorf("%d entries are kept", n)
	}
	if c.get(1) != nil || c.get(10+cacheSize-1) == nil {
		t.Error("not the oldest entries are dropped")
	}
}

func TestTransfers(t *testing.T) {
	var transfers transfers
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	var release func()
	for range maxTransfers {
		var err error
		if release, err = transfers.acquire(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := transfers.acquire(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("one too many: %v", err)
	}
	release()
	if _, err := transfers.acquire(context.Background()); err != nil {
		t.Error(err)
	}
}
