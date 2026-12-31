// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"testing"

	"maunium.net/go/mautrix/event"

	"matrix-max-puppet/pkg/maxclient"
)

func TestFormatToMatrix(t *testing.T) {
	tests := []struct {
		name     string
		text     string
		elements []maxclient.Element
		want     string
	}{
		{"plain", "hello", nil, ""},
		{"bold", "hello world", []maxclient.Element{{Type: maxclient.ElementStrong, From: 6, Length: 5}}, "hello <strong>world</strong>"},
		{
			"cyrillic and emoji offsets are utf-16",
			"😀 привет мир",
			[]maxclient.Element{{Type: maxclient.ElementEmphasized, From: 3, Length: 6}},
			"😀 <em>привет</em> мир",
		},
		{
			"link",
			"see site",
			[]maxclient.Element{{Type: maxclient.ElementLink, From: 4, Length: 4, Attributes: &maxclient.ElementAttributes{URL: "https://max.ru"}}},
			`see <a href="https://max.ru">site</a>`,
		},
		{
			"overlapping ranges stay valid",
			"abcdef",
			[]maxclient.Element{
				{Type: maxclient.ElementStrong, From: 0, Length: 4},
				{Type: maxclient.ElementEmphasized, From: 2, Length: 4},
			},
			"<strong>ab</strong><strong><em>cd</em></strong><em>ef</em>",
		},
		{"escaping and newlines", "a<b>\nc", []maxclient.Element{{Type: maxclient.ElementStrong, From: 0, Length: 1}}, "<strong>a</strong>&lt;b&gt;<br>c"},
		{"out of range element is ignored", "abc", []maxclient.Element{{Type: maxclient.ElementStrong, From: 10, Length: 2}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := formatToMatrix(tt.text, tt.elements, nil)
			if content.Body != tt.text {
				t.Errorf("body = %q, want %q", content.Body, tt.text)
			}
			if content.FormattedBody != tt.want {
				t.Errorf("formatted = %q, want %q", content.FormattedBody, tt.want)
			}
		})
	}
}

func TestMatrixToMax(t *testing.T) {
	tests := []struct {
		name     string
		html     string
		wantText string
		wantEls  []maxclient.Element
	}{
		{"bold", "hello <b>world</b>", "hello world", []maxclient.Element{{Type: maxclient.ElementStrong, From: 6, Length: 5}}},
		{"utf16", "😀 <i>привет</i>", "😀 привет", []maxclient.Element{{Type: maxclient.ElementEmphasized, From: 3, Length: 6}}},
		{"br and paragraphs", "<p>one</p>\n<p>two<br>three</p>", "one\ntwo\nthree", nil},
		{"link", `<a href="https://max.ru">site</a>`, "site", []maxclient.Element{{Type: maxclient.ElementLink, From: 0, Length: 4, Attributes: &maxclient.ElementAttributes{URL: "https://max.ru"}}}},
		{"mention is plain", `hi <a href="https://matrix.to/#/@a:b.c">Alice</a>`, "hi Alice", nil},
		{"reply fallback stripped", `<mx-reply><blockquote>old</blockquote></mx-reply>new`, "new", nil},
		{"list", "<ul><li>a</li><li>b</li></ul>", "• a\n• b", nil},
		{"code block", "<pre><code>x\ny</code></pre>", "x\ny", []maxclient.Element{{Type: maxclient.ElementCode, From: 0, Length: 3}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, els := matrixToMax(&event.MessageEventContent{
				MsgType:       event.MsgText,
				Body:          "fallback",
				Format:        event.FormatHTML,
				FormattedBody: tt.html,
			})
			if text != tt.wantText {
				t.Errorf("text = %q, want %q", text, tt.wantText)
			}
			if len(els) != len(tt.wantEls) {
				t.Fatalf("elements = %+v, want %+v", els, tt.wantEls)
			}
			for i := range els {
				got, want := els[i], tt.wantEls[i]
				if got.Type != want.Type || got.From != want.From || got.Length != want.Length {
					t.Errorf("element %d = %+v, want %+v", i, got, want)
				}
				if (got.Attributes == nil) != (want.Attributes == nil) ||
					(got.Attributes != nil && got.Attributes.URL != want.Attributes.URL) {
					t.Errorf("element %d attributes = %+v, want %+v", i, got.Attributes, want.Attributes)
				}
			}
		})
	}
}

func TestMatrixToMaxPlain(t *testing.T) {
	text, els := matrixToMax(&event.MessageEventContent{MsgType: event.MsgText, Body: "just text"})
	if text != "just text" || els != nil {
		t.Errorf("got %q %v", text, els)
	}
}

func TestNormalizePhone(t *testing.T) {
	for in, want := range map[string]string{
		"+7 (999) 123-45-67": "+79991234567",
		"89991234567":        "+79991234567",
		"+44 20 7946 0958":   "+442079460958",
	} {
		if got := normalizePhone(in); got != want {
			t.Errorf("normalizePhone(%q) = %q, want %q", in, got, want)
		}
	}
}
