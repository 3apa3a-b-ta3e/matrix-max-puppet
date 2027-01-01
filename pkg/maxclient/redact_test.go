// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

func TestPayloadForLog(t *testing.T) {
	for _, tc := range []struct {
		opcode        Opcode
		payload, want string
	}{
		{OpMsgSend, ``, `null`},
		{OpMsgSend, `{"id":116123456789012345,"text":"a < b"}`, `{"id":116123456789012345,"text":"a < b"}`},
		{OpLogin, `{"token":"S","chatsCount":40}`, `{"chatsCount":40,"token":"[redacted]"}`},
		{OpLogin, `{"token":null}`, `{"token":null}`},
		{OpMsgSend, `{"a":[{"authToken":"S"},{"Password":{"x":"S"}}],"tokenAttrs":["S"]}`,
			`{"a":[{"authToken":"[redacted]"},{"Password":"[redacted]"}],"tokenAttrs":"[redacted]"}`},
		{OpMsgSend, `{"url":"https://i.oneme.ru/i?r=S&x=1","text":"why? https://a.b/c?sig=S, and http://d.e/f"}`,
			`{"text":"why? https://a.b/c?[redacted] and http://d.e/f","url":"https://i.oneme.ru/i?[redacted]"}`},
		{OpAuthRequest, `{"phone":"+7S"}`, `"[left out, 15 bytes]"`},
		{OpAuth, `{"verifyCode":"S"}`, `"[left out, 18 bytes]"`},
		{OpMsgSend, `{"token":"S`, `"[invalid JSON, 11 bytes]"`},
	} {
		got := string(payloadForLog(tc.opcode, []byte(tc.payload)))
		if got != tc.want {
			t.Errorf("%d %s:\n got %s\nwant %s", tc.opcode, tc.payload, got, tc.want)
		}
		if !json.Valid([]byte(got)) {
			t.Errorf("%s: not valid JSON", got)
		}
	}
}

// Nothing secret of a login is in the trace log, and the rest still is.
func TestTraceLogHasNoSecrets(t *testing.T) {
	srv := fakeServer(t)
	defer srv.Close()
	var buf bytes.Buffer
	cli := New(Config{WebSocketURL: "ws" + strings.TrimPrefix(srv.URL, "http"), DeviceID: "d"},
		zerolog.New(zerolog.SyncWriter(&buf)).Level(zerolog.TraceLevel))
	ctx := context.Background()
	if err := cli.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	for _, opcode := range []Opcode{OpLogin, OpAuth, OpAuthRequest, OpAuthConfirm, OpAuthLoginCheckPassword, OpLoginByQR, OpMsgSend} {
		_, _ = cli.Request(ctx, opcode, map[string]any{"token": "SECRET1", "password": "SECRET2", "verifyCode": "SECRET3", "trackId": "SECRET4", "chatId": 5551234})
	}
	cli.Close()
	log := buf.String()
	if strings.Contains(log, "SECRET") {
		t.Errorf("secrets in the log:\n%s", log)
	}
	if !strings.Contains(log, "5551234") {
		t.Errorf("the other fields are missing:\n%s", log)
	}
}

func TestErrorsHaveNoSecrets(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	link := srv.URL + "/file?sig=SECRET"
	redirect := httptest.NewServer(http.RedirectHandler(link, http.StatusFound))
	defer redirect.Close()
	srv.Close()
	cli := New(Config{}, zerolog.Nop())
	ctx := context.Background()
	check := func(name string, err error) {
		t.Helper()
		if err == nil {
			t.Errorf("%s: no error", name)
		} else if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("%s: %v", name, err)
		}
	}
	_, _, err := cli.Download(ctx, link, 100)
	check("download", err)
	if urlErr := (*url.Error)(nil); !errors.As(err, &urlErr) {
		t.Errorf("the original error is gone: %v", err)
	}
	_, _, err = cli.Download(ctx, redirect.URL, 100)
	check("redirected download", err)
	_, _, err = cli.Download(ctx, "http://a b/?sig=SECRET", 100)
	check("invalid link", err)
	badRedirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://a b/?sig=SECRET")
		w.WriteHeader(http.StatusFound)
	}))
	defer badRedirect.Close()
	_, _, err = cli.Download(ctx, badRedirect.URL, 100)
	check("invalid redirect", err)
	check("upload", cli.uploadBinary(ctx, link, strings.NewReader("x"), 1, "a.txt", ""))
	var num Int
	check("number", json.Unmarshal([]byte(`"+7SECRET"`), &num))
}
