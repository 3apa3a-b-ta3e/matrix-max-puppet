// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"fmt"
	"html"
	"math/rand/v2"
	"regexp"
	"strings"
	"testing"

	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// Whatever the elements are, the text stays as it is, and every tag is closed in the right order.
func TestFormatAnyElements(t *testing.T) {
	types := []string{maxclient.ElementStrong, maxclient.ElementEmphasized, maxclient.ElementUnderline, maxclient.ElementCode,
		maxclient.ElementQuote, maxclient.ElementLink, maxclient.ElementUserMention, "NEW"}
	const text = "a😀b\nc<d>&e fgh"
	tag := regexp.MustCompile(`<(/?)([a-z]+)[^>]*>`)
	random := rand.New(rand.NewPCG(1, 2))
	for range 20000 {
		elements := make([]maxclient.Element, random.IntN(7))
		for i := range elements {
			elements[i] = maxclient.Element{Type: types[random.IntN(len(types))], From: random.IntN(18) - 1, Length: random.IntN(18),
				EntityID: 45, Attributes: &maxclient.ElementAttributes{URL: "https://max.ru/?a&b"}}
		}
		formatted := formatToMatrix(text, elements, func(int64) id.UserID { return "@max_45:k" }).FormattedBody
		if formatted == "" {
			continue
		}
		var open []string
		for _, match := range tag.FindAllStringSubmatch(strings.ReplaceAll(formatted, "<br>", "\n"), -1) {
			name := match[2]
			switch {
			case match[1] == "":
				if name == "blockquote" || name == "pre" {
					for _, outer := range open {
						if outer != "blockquote" && outer != "pre" && outer != "code" {
							t.Fatalf("a block inside <%s>: %s", outer, formatted)
						}
					}
				}
				open = append(open, name)
			case len(open) == 0 || open[len(open)-1] != name:
				t.Fatalf("</%s> closes %v: %s", name, open, formatted)
			default:
				open = open[:len(open)-1]
			}
		}
		plain := html.UnescapeString(tag.ReplaceAllString(strings.ReplaceAll(formatted, "<br>", "\n"), ""))
		if len(open) > 0 || strings.ReplaceAll(plain, "\ufffd", "") != text && !strings.Contains(plain, "\ufffd") {
			t.Fatalf("%v: %s", elements, formatted)
		}
	}
}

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
			"<strong>ab<em>cd</em></strong><em>ef</em>",
		},
		{
			"bold in a quote",
			"ab cd\nef gh",
			[]maxclient.Element{
				{Type: maxclient.ElementStrong, From: 3, Length: 2},
				{Type: maxclient.ElementQuote, From: 0, Length: 8},
			},
			"<blockquote>ab <strong>cd</strong><br>ef</blockquote> gh",
		},
		{
			"a quote inside something bold",
			"ab cd ef",
			[]maxclient.Element{
				{Type: maxclient.ElementStrong, From: 0, Length: 8},
				{Type: maxclient.ElementQuote, From: 3, Length: 2},
			},
			"<strong>ab </strong><blockquote><strong>cd</strong></blockquote><strong> ef</strong>",
		},
		{
			"something that begins before a code block and ends in it",
			"a b\nc d",
			[]maxclient.Element{
				{Type: maxclient.ElementEmphasized, From: 0, Length: 4},
				{Type: maxclient.ElementCode, From: 2, Length: 5},
			},
			"<em>a </em><pre><code><em>b\n</em>c d</code></pre>",
		},
		{
			"a link with formatting stays one link",
			"see my site",
			[]maxclient.Element{
				{Type: maxclient.ElementUnderline, From: 7, Length: 4},
				{Type: maxclient.ElementStrong, From: 4, Length: 2},
				{Type: maxclient.ElementLink, From: 4, Length: 7, Attributes: &maxclient.ElementAttributes{URL: "https://max.ru"}},
			},
			`see <a href="https://max.ru"><strong>my</strong> <u>site</u></a>`,
		},
		{
			"three that overlap",
			"abcdef",
			[]maxclient.Element{
				{Type: maxclient.ElementStrong, From: 0, Length: 3},
				{Type: maxclient.ElementEmphasized, From: 1, Length: 4},
				{Type: maxclient.ElementUnderline, From: 2, Length: 4},
			},
			"<strong>a<em>b<u>c</u></em></strong><u><em>de</em>f</u>",
		},
		{
			"the same range, and a type that isn't known",
			"ab",
			[]maxclient.Element{
				{Type: maxclient.ElementStrong, From: 0, Length: 2},
				{Type: "NEW", From: 0, Length: 1},
				{Type: maxclient.ElementCode, From: 0, Length: 2},
			},
			"<pre><code><strong>ab</strong></code></pre>",
		},
		{
			"mention",
			"hi Алиса",
			[]maxclient.Element{{Type: maxclient.ElementUserMention, From: 3, Length: 5, EntityID: 45}},
			`hi <a href="https://matrix.to/#/@max_45:k">Алиса</a>`,
		},
		{"escaping and newlines", "a<b>\nc", []maxclient.Element{{Type: maxclient.ElementStrong, From: 0, Length: 1}}, "<strong>a</strong>&lt;b&gt;<br>c"},
		{"out of range element is ignored", "abc", []maxclient.Element{{Type: maxclient.ElementStrong, From: 10, Length: 2}}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			content := formatToMatrix(tt.text, tt.elements, func(userID int64) id.UserID { return id.UserID(fmt.Sprintf("@max_%d:k", userID)) })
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
		{"mention", `😀 <a href="https://matrix.to/#/@max_45:k">Али<b>са</b></a>!`, "😀 Алиса!",
			[]maxclient.Element{{Type: maxclient.ElementStrong, From: 6, Length: 2}, {Type: maxclient.ElementUserMention, From: 3, Length: 5, EntityID: 45}}},
		{"mention by matrix: link", `<a href="matrix:u/max_45:k?action=chat">Alice</a>`, "Alice", []maxclient.Element{{Type: maxclient.ElementUserMention, Length: 5, EntityID: 45}}},
		{"mention of someone without MAX", `hi <a href="https://matrix.to/#/@a:b.c">Alice</a>`, "hi Alice", nil},
		{"link to a room", `see <a href="https://matrix.to/#/!a:b.c?via=b.c">there</a>`, "see there", nil},
		{"broken link to Matrix", `see <a href="https://matrix.to/#/%zz">there</a>`, "see there", nil},
		{"reply fallback stripped", `<mx-reply><blockquote>old</blockquote></mx-reply>new`, "new", nil},
		{"list", "<ul><li>a</li><li>b</li></ul>", "• a\n• b", nil},
		{"code block", "<pre><code>x\ny</code></pre>", "x\ny", []maxclient.Element{{Type: maxclient.ElementCode, From: 0, Length: 3}}},
	}
	maxUser := func(userID id.UserID) int64 {
		if userID == "@max_45:k" {
			return 45
		}
		return 0
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			text, els := matrixToMax(&event.MessageEventContent{
				MsgType:       event.MsgText,
				Body:          "fallback",
				Format:        event.FormatHTML,
				FormattedBody: tt.html,
			}, maxUser)
			if text != tt.wantText {
				t.Errorf("text = %q, want %q", text, tt.wantText)
			}
			if len(els) != len(tt.wantEls) {
				t.Fatalf("elements = %+v, want %+v", els, tt.wantEls)
			}
			for i := range els {
				got, want := els[i], tt.wantEls[i]
				if got.Type != want.Type || got.From != want.From || got.Length != want.Length || got.EntityID != want.EntityID {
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
	text, els := matrixToMax(&event.MessageEventContent{MsgType: event.MsgText, Body: "just text"}, nil)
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
