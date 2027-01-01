// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"strconv"
	"strings"
	"unicode/utf16"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// matrixToMax converts a Matrix message body to MAX text with formatting elements. maxUser returns the
// MAX ID of a mentioned Matrix user, 0 if they have none in the chat.
func matrixToMax(content *event.MessageEventContent, maxUser func(userID id.UserID) int64) (string, []maxclient.Element) {
	if content.Format != event.FormatHTML || content.FormattedBody == "" {
		return content.Body, nil
	}
	nodes, err := html.ParseFragment(strings.NewReader(content.FormattedBody), &html.Node{
		Type:     html.ElementNode,
		Data:     "body",
		DataAtom: atom.Body,
	})
	if err != nil {
		return content.Body, nil
	}
	b := &maxFormatBuilder{maxUser: maxUser}
	for _, node := range nodes {
		b.walk(node, false)
	}
	return b.finish()
}

type maxFormatBuilder struct {
	text     strings.Builder
	length   int // in UTF-16 code units
	elements []maxclient.Element
	maxUser  func(userID id.UserID) int64
}

func (b *maxFormatBuilder) write(s string) {
	if s == "" {
		return
	}
	b.text.WriteString(s)
	b.length += len(utf16.Encode([]rune(s)))
}

func (b *maxFormatBuilder) lastChar() byte {
	s := b.text.String()
	if len(s) == 0 {
		return 0
	}
	return s[len(s)-1]
}

func (b *maxFormatBuilder) ensureNewline() {
	if b.length > 0 && b.lastChar() != '\n' {
		b.write("\n")
	}
}

func (b *maxFormatBuilder) wrap(elementType, url string, fn func()) {
	el := maxclient.Element{Type: elementType}
	if url != "" {
		el.Attributes = &maxclient.ElementAttributes{URL: url}
	}
	b.wrapElement(el, fn)
}

// wrapElement adds an element for the text that fn writes.
func (b *maxFormatBuilder) wrapElement(el maxclient.Element, fn func()) {
	el.From = b.length
	fn()
	if el.Length = b.length - el.From; el.Length > 0 {
		b.elements = append(b.elements, el)
	}
}

func (b *maxFormatBuilder) walkChildren(node *html.Node, pre bool) {
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		b.walk(child, pre)
	}
}

func attr(node *html.Node, key string) string {
	for _, a := range node.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func (b *maxFormatBuilder) walk(node *html.Node, pre bool) {
	switch node.Type {
	case html.TextNode:
		text := node.Data
		if !pre {
			if strings.TrimSpace(text) == "" && strings.Contains(text, "\n") {
				// Whitespace between block elements.
				return
			}
			text = strings.ReplaceAll(text, "\n", " ")
		}
		b.write(text)
		return
	case html.ElementNode:
	default:
		b.walkChildren(node, pre)
		return
	}

	switch node.DataAtom {
	case atom.Br:
		b.write("\n")
	case atom.B, atom.Strong:
		b.wrap(maxclient.ElementStrong, "", func() { b.walkChildren(node, pre) })
	case atom.I, atom.Em:
		b.wrap(maxclient.ElementEmphasized, "", func() { b.walkChildren(node, pre) })
	case atom.U, atom.Ins:
		b.wrap(maxclient.ElementUnderline, "", func() { b.walkChildren(node, pre) })
	case atom.S, atom.Del, atom.Strike:
		b.wrap(maxclient.ElementStrikethrough, "", func() { b.walkChildren(node, pre) })
	case atom.Code:
		if pre {
			b.walkChildren(node, pre)
		} else {
			b.wrap(maxclient.ElementMonospaced, "", func() { b.walkChildren(node, pre) })
		}
	case atom.Pre:
		b.ensureNewline()
		b.wrap(maxclient.ElementCode, "", func() { b.walkChildren(node, true) })
		b.ensureNewline()
	case atom.Blockquote:
		b.ensureNewline()
		b.wrap(maxclient.ElementQuote, "", func() { b.walkChildren(node, pre) })
		b.ensureNewline()
	case atom.A:
		href := attr(node, "href")
		if strings.HasPrefix(href, "https://matrix.to/#/") || strings.HasPrefix(href, "matrix:") || href == "" {
			link, _ := id.ParseMatrixURIOrMatrixToURL(href)
			if userID := link.UserID(); userID != "" && b.maxUser != nil {
				if mentioned := b.maxUser(userID); mentioned != 0 {
					b.wrapElement(maxclient.Element{Type: maxclient.ElementUserMention, EntityID: maxclient.Int(mentioned)},
						func() { b.walkChildren(node, pre) })
					return
				}
			}
			// Other Matrix links mean nothing in MAX
			b.walkChildren(node, pre)
		} else {
			b.wrap(maxclient.ElementLink, href, func() { b.walkChildren(node, pre) })
		}
	case atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		b.ensureNewline()
		b.wrap(maxclient.ElementStrong, "", func() { b.walkChildren(node, pre) })
		b.write("\n")
	case atom.P, atom.Div:
		b.ensureNewline()
		b.walkChildren(node, pre)
		b.ensureNewline()
	case atom.Ul, atom.Ol:
		b.ensureNewline()
		index := 1
		ordered := node.DataAtom == atom.Ol
		for child := node.FirstChild; child != nil; child = child.NextSibling {
			if child.Type != html.ElementNode || child.DataAtom != atom.Li {
				continue
			}
			if ordered {
				b.write(strconv.Itoa(index) + ". ")
				index++
			} else {
				b.write("• ")
			}
			b.walkChildren(child, pre)
			b.ensureNewline()
		}
	case atom.Img:
		if alt := attr(node, "alt"); alt != "" {
			b.write(alt)
		}
	default:
		if node.Data == "mx-reply" {
			// Reply fallbacks are not bridged; replies are sent as MAX reply links.
			return
		}
		b.walkChildren(node, pre)
	}
}

func (b *maxFormatBuilder) finish() (string, []maxclient.Element) {
	text := b.text.String()
	trimmed := strings.TrimRight(text, "\n ")
	newLen := len(utf16.Encode([]rune(trimmed)))
	elements := b.elements[:0]
	for _, el := range b.elements {
		if el.From >= newLen {
			continue
		}
		if el.From+el.Length > newLen {
			el.Length = newLen - el.From
		}
		elements = append(elements, el)
	}
	if len(elements) == 0 {
		elements = nil
	}
	return trimmed, elements
}
