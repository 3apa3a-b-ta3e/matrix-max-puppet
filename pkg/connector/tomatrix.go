// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net/http"
	"path"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

func (mc *MaxClient) convertMessage(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *maxclient.Message) (*bridgev2.ConvertedMessage, error) {
	return mc.convertMessageWith(ctx, portal, intent, msg, nil)
}

// convertMessageWith is convertMessage with the media that is in the room already, by attachKey.
func (mc *MaxClient) convertMessageWith(
	ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, msg *maxclient.Message, known map[string]*MessageMetadata,
) (*bridgev2.ConvertedMessage, error) {
	cm := &bridgev2.ConvertedMessage{}
	text, elements, attaches := msg.Text, msg.Elements, msg.Attaches
	var forwardHeader string
	if msg.Link != nil && msg.Link.Message != nil {
		switch msg.Link.Type {
		case maxclient.LinkTypeReply:
			if msg.Link.Message.ID != 0 {
				cm.ReplyTo = &networkid.MessageOptionalPartID{MessageID: makeMessageID(int64(msg.ChatID), int64(msg.Link.Message.ID))}
			}
		case maxclient.LinkTypeForward:
			fwd := msg.Link.Message
			if text == "" {
				text, elements = fwd.Text, fwd.Elements
			}
			if len(attaches) == 0 {
				attaches = fwd.Attaches
			}
			from := msg.Link.ChatName
			if from == "" && fwd.Sender != 0 {
				from = mc.userDisplayName(ctx, int64(fwd.Sender))
			}
			if from == "" {
				from = "unknown"
			}
			forwardHeader = "Forwarded from " + from
		}
	}

	textContent := formatToMatrix(text, elements, func(userID int64) id.UserID { return mc.matrixUser(portal, userID) })
	if forwardHeader != "" {
		textContent = addForwardHeader(textContent, forwardHeader)
		textContent.Mentions = &event.Mentions{} // nobody is called by a forwarded message
	}

	var mediaParts []*bridgev2.ConvertedMessagePart
	var extraText []string
	for i := range attaches {
		part, extra := knownMediaPart(&attaches[i], known), ""
		if part == nil {
			part, extra = mc.convertAttach(ctx, portal, intent, msg, &attaches[i], text)
			noteMedia(part, &attaches[i])
		}
		if part != nil {
			mediaParts = append(mediaParts, part)
		}
		if extra != "" {
			extraText = append(extraText, extra)
		}
	}
	if len(extraText) > 0 {
		textContent = appendText(textContent, strings.Join(extraText, "\n"))
	}

	hasText := textContent.Body != ""
	switch {
	case len(mediaParts) == 1 && hasText && isCaptionable(mediaParts[0]):
		// Single attachment with text: send as a captioned media message.
		setCaption(mediaParts[0], textContent)
		cm.Parts = mediaParts
	default:
		if hasText {
			cm.Parts = append(cm.Parts, &bridgev2.ConvertedMessagePart{
				Type:    event.EventMessage,
				Content: textContent,
			})
		}
		cm.Parts = append(cm.Parts, mediaParts...)
	}
	if len(cm.Parts) == 0 {
		cm.Parts = []*bridgev2.ConvertedMessagePart{{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgNotice,
				Body:    "Empty or unsupported message",
			},
		}}
	}
	for i, part := range cm.Parts {
		if i > 0 {
			part.ID = networkid.PartID(strconv.Itoa(i))
		}
	}
	return cm, nil
}

func isCaptionable(part *bridgev2.ConvertedMessagePart) bool {
	if part.Type != event.EventMessage || part.Content == nil {
		return false
	}
	switch part.Content.MsgType {
	case event.MsgImage, event.MsgVideo, event.MsgFile, event.MsgAudio:
		return part.Content.URL != "" || part.Content.File != nil
	}
	return false
}

func addForwardHeader(content *event.MessageEventContent, header string) *event.MessageEventContent {
	if content.Body == "" {
		content.Body = header
		return content
	}
	formatted := content.FormattedBody
	if formatted == "" {
		formatted = textToHTML(content.Body)
	}
	content.Body = header + ":\n" + content.Body
	content.Format = event.FormatHTML
	content.FormattedBody = fmt.Sprintf("<p><em>%s:</em></p><blockquote>%s</blockquote>", html.EscapeString(header), formatted)
	return content
}

func appendText(content *event.MessageEventContent, text string) *event.MessageEventContent {
	if content.Body == "" {
		content.Body = text
		return content
	}
	if content.FormattedBody != "" {
		content.FormattedBody += "<br>" + textToHTML(text)
	}
	content.Body += "\n" + text
	return content
}

func textToHTML(text string) string {
	return strings.ReplaceAll(html.EscapeString(text), "\n", "<br>")
}

// matrixUser returns who a MAX user is in a room: the Matrix user if it's the account of one who uses the
// bridge, so that a mention reaches them, and the ghost otherwise.
func (mc *MaxClient) matrixUser(portal *bridgev2.Portal, userID int64) id.UserID {
	if userID == mc.selfID {
		return mc.userLogin.UserMXID
	}
	if portal.Receiver == "" { // others who use the bridge may be in the room
		if login := mc.main.Bridge.GetCachedUserLoginByID(makeUserLoginID(userID)); login != nil {
			return login.UserMXID
		}
	}
	return mc.main.Bridge.Matrix.FormatGhostMXID(makeUserID(userID))
}

// formatToMatrix converts MAX text with formatting elements to a Matrix message.
// Element offsets are in UTF-16 code units. matrixUser returns the Matrix ID for a mentioned MAX user.
func formatToMatrix(text string, elements []maxclient.Element, matrixUser func(userID int64) id.UserID) *event.MessageEventContent {
	content := &event.MessageEventContent{MsgType: event.MsgText, Body: text, Mentions: &event.Mentions{}}
	if len(elements) == 0 || text == "" {
		return content
	}
	units := utf16.Encode([]rune(text))
	n := len(units)
	var valid []maxclient.Element
	for _, el := range elements {
		start, end := el.From, el.From+el.Length
		if start < 0 || el.Length <= 0 || start >= n {
			continue
		}
		end = min(end, n)
		el.Length = end - start
		if el.Type == maxclient.ElementUserMention && el.EntityID != 0 {
			content.Mentions.Add(matrixUser(int64(el.EntityID)))
		}
		valid = append(valid, el)
	}
	if len(valid) == 0 {
		return content
	}
	var buf strings.Builder
	writeElements(&buf, units, 0, n, splitAtBlocks(valid), false, matrixUser)
	content.Format = event.FormatHTML
	content.FormattedBody = buf.String()
	return content
}

func isBlock(el maxclient.Element) bool {
	return el.Type == maxclient.ElementCode || el.Type == maxclient.ElementQuote
}

// cut divides an element at a position inside it.
func cut(el maxclient.Element, at int) (before, after maxclient.Element) {
	before, after = el, el
	before.Length = at - el.From
	after.From, after.Length = at, el.From+el.Length-at
	return before, after
}

// splitAtBlocks divides inline elements where a code block or quote begins or ends, so that blocks are never
// inside them, and sorts all elements in the order in which they're opened.
func splitAtBlocks(elements []maxclient.Element) (split []maxclient.Element) {
	var borders []int
	for _, el := range elements {
		if isBlock(el) {
			borders = append(borders, el.From, el.From+el.Length)
		}
	}
	slices.Sort(borders)
	for _, el := range elements {
		for _, at := range borders {
			if !isBlock(el) && el.From < at && at < el.From+el.Length {
				var before maxclient.Element
				before, el = cut(el, at)
				split = append(split, before)
			}
		}
		split = append(split, el)
	}
	slices.SortStableFunc(split, compareElements)
	return split
}

// compareElements puts what begins earlier first, then blocks, then what's longer.
func compareElements(a, b maxclient.Element) int {
	block := func(el maxclient.Element) int {
		if isBlock(el) {
			return 0
		}
		return 1
	}
	return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(block(a), block(b)), cmp.Compare(b.Length, a.Length))
}

// writeElements writes the text from start to end as HTML. The elements are inside of that, and sorted.
// Those that overlap without one being inside the other are divided, as HTML can only nest them.
func writeElements(buf *strings.Builder, units []uint16, start, end int, elements []maxclient.Element, inCode bool, matrixUser func(userID int64) id.UserID) {
	writeText := func(until int) {
		text := html.EscapeString(string(utf16.Decode(units[start:until])))
		if !inCode {
			text = strings.ReplaceAll(text, "\n", "<br>")
		}
		buf.WriteString(text)
	}
	for len(elements) > 0 {
		el := elements[0]
		elEnd := el.From + el.Length
		var inside, rest []maxclient.Element
		for _, other := range elements[1:] {
			switch {
			case other.From >= elEnd:
				rest = append(rest, other)
			case other.From+other.Length > elEnd:
				before, after := cut(other, elEnd)
				inside, rest = append(inside, before), append(rest, after)
			default:
				inside = append(inside, other)
			}
		}
		slices.SortStableFunc(rest, compareElements)
		writeText(el.From)
		opening, closing := elementTags(el, matrixUser)
		buf.WriteString(opening)
		writeElements(buf, units, el.From, elEnd, inside, inCode || el.Type == maxclient.ElementCode, matrixUser)
		buf.WriteString(closing)
		start, elements = elEnd, rest
	}
	writeText(end)
}

func elementTags(el maxclient.Element, matrixUser func(userID int64) id.UserID) (string, string) {
	switch el.Type {
	case maxclient.ElementStrong, maxclient.ElementHeading:
		return "<strong>", "</strong>"
	case maxclient.ElementEmphasized:
		return "<em>", "</em>"
	case maxclient.ElementUnderline:
		return "<u>", "</u>"
	case maxclient.ElementStrikethrough:
		return "<del>", "</del>"
	case maxclient.ElementMonospaced:
		return "<code>", "</code>"
	case maxclient.ElementCode:
		return "<pre><code>", "</code></pre>"
	case maxclient.ElementQuote:
		return "<blockquote>", "</blockquote>"
	case maxclient.ElementLink:
		if el.Attributes != nil && el.Attributes.URL != "" {
			return fmt.Sprintf(`<a href="%s">`, html.EscapeString(el.Attributes.URL)), "</a>"
		}
	case maxclient.ElementUserMention:
		if el.EntityID != 0 {
			return fmt.Sprintf(`<a href="%s">`, matrixUser(int64(el.EntityID)).URI().MatrixToURL()), "</a>"
		}
	}
	return "", ""
}

// downloadAndUpload downloads a MAX media URL and uploads it to Matrix.
func (mc *MaxClient) downloadAndUpload(
	ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI,
	mediaURL, fileName, mimeType string, msgType event.MessageType,
) (*event.MessageEventContent, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	release, err := mc.main.fromMAX.acquire(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	media, err := cli.OpenMedia(ctx, mediaURL, mc.main.mediaSizeLimit())
	if err != nil {
		return nil, err
	}
	defer media.Body.Close()
	reader := bufio.NewReader(media.Body)
	if mimeType == "" || mimeType == "application/octet-stream" {
		mimeType = strings.Split(media.ContentType, ";")[0]
	}
	if mimeType == "" || mimeType == "application/octet-stream" {
		if byExt := mime.TypeByExtension(path.Ext(fileName)); byExt != "" {
			mimeType = byExt
		} else {
			start, _ := reader.Peek(512) // an error comes back with the next read
			mimeType = http.DetectContentType(start)
		}
	}
	if path.Ext(fileName) == "" {
		if exts, _ := mime.ExtensionsByType(mimeType); len(exts) > 0 {
			fileName += exts[0]
		}
	}
	// Goes through a temporary file, unless it's smaller than matrix.upload_file_threshold
	var size int64
	mxc, file, err := intent.UploadMediaStream(ctx, portal.MXID, media.Size, false, func(dest io.Writer) (*bridgev2.FileStreamResult, error) {
		var err error
		if size, err = io.Copy(dest, reader); err != nil {
			return nil, fmt.Errorf("failed to download media: %w", err)
		}
		return &bridgev2.FileStreamResult{FileName: fileName, MimeType: mimeType}, nil
	})
	if err != nil {
		return nil, fmt.Errorf("failed to copy media to Matrix: %w", err)
	}
	content := &event.MessageEventContent{
		MsgType:  msgType,
		Body:     fileName,
		FileName: fileName,
		Info: &event.FileInfo{
			MimeType: mimeType,
			Size:     int(size),
		},
	}
	if file != nil {
		if file.URL == "" {
			file.URL = mxc
		}
		content.File = file
	} else {
		content.URL = mxc
	}
	return content, nil
}

// convertAttach converts a single attachment. It returns either a message part,
// or a line of text that should be appended to the text part.
func (mc *MaxClient) convertAttach(
	ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI,
	msg *maxclient.Message, att *maxclient.Attach, text string,
) (*bridgev2.ConvertedMessagePart, string) {
	log := zerolog.Ctx(ctx).With().Str("attach_type", att.Type).Logger()
	chatID, msgID := int64(msg.ChatID), int64(msg.ID)
	mediaPart := func(content *event.MessageEventContent, err error) (*bridgev2.ConvertedMessagePart, string) {
		if err != nil {
			log.Err(err).Msg("Failed to bridge MAX media")
			// The error itself stays in the log: it may name servers and links
			reason := ""
			if errors.Is(err, maxclient.ErrMediaTooLarge) {
				reason = " (it's too large)"
			}
			return &bridgev2.ConvertedMessagePart{
				Type: event.EventMessage,
				Content: &event.MessageEventContent{
					MsgType: event.MsgNotice,
					Body:    fmt.Sprintf("Failed to bridge %s attachment%s, open MAX to view it", strings.ToLower(att.Type), reason),
				},
			}, ""
		}
		return &bridgev2.ConvertedMessagePart{Type: event.EventMessage, Content: content}, ""
	}

	switch att.Type {
	case maxclient.AttachPhoto:
		if att.BaseURL == "" {
			return mediaPart(nil, fmt.Errorf("photo has no URL"))
		}
		content, err := mc.downloadAndUpload(ctx, portal, intent, att.BaseURL, "photo", "", event.MsgImage)
		if content != nil {
			content.Info.Width, content.Info.Height = att.Width, att.Height
		}
		return mediaPart(content, err)

	case maxclient.AttachVideo:
		cli, err := mc.requireClient()
		if err != nil {
			return mediaPart(nil, err)
		}
		videoURL, err := cli.GetVideoURL(ctx, chatID, msgID, int64(att.VideoID))
		if err != nil {
			return mediaPart(nil, err)
		}
		content, err := mc.downloadAndUpload(ctx, portal, intent, videoURL, "video.mp4", "video/mp4", event.MsgVideo)
		if content != nil {
			content.Info.Width, content.Info.Height = att.Width, att.Height
		}
		return mediaPart(content, err)

	case maxclient.AttachFile:
		cli, err := mc.requireClient()
		if err != nil {
			return mediaPart(nil, err)
		}
		fileURL, err := cli.GetFileURL(ctx, chatID, msgID, int64(att.FileID))
		if err != nil {
			return mediaPart(nil, err)
		}
		name := att.Name
		if name == "" {
			name = "file"
		}
		return mediaPart(mc.downloadAndUpload(ctx, portal, intent, fileURL, name, mime.TypeByExtension(path.Ext(name)), event.MsgFile))

	case maxclient.AttachAudio:
		if att.URL == "" {
			return mediaPart(nil, fmt.Errorf("audio has no URL"))
		}
		content, err := mc.downloadAndUpload(ctx, portal, intent, att.URL, "voice", "", event.MsgAudio)
		if content != nil {
			// Audio attachments in MAX are voice messages.
			content.MSC3245Voice = &event.MSC3245Voice{}
			content.MSC1767Audio = &event.MSC1767Audio{Duration: int(att.Duration)}
			content.Info.Duration = int(att.Duration)
		}
		return mediaPart(content, err)

	case maxclient.AttachSticker:
		if att.URL == "" {
			return nil, "[sticker]"
		}
		content, err := mc.downloadAndUpload(ctx, portal, intent, att.URL, "sticker", "", "")
		if err != nil {
			return mediaPart(nil, err)
		}
		content.MsgType = ""
		content.Body = "sticker"
		content.Info.Width, content.Info.Height = att.Width, att.Height
		return &bridgev2.ConvertedMessagePart{Type: event.EventSticker, Content: content}, ""

	case maxclient.AttachContact:
		name := strings.TrimSpace(att.FirstName + " " + att.LastName)
		if name == "" {
			name = att.Name
		}
		return nil, fmt.Sprintf("👤 Contact: %s", name)

	case maxclient.AttachShare:
		if att.URL != "" && !strings.Contains(text, att.URL) {
			return nil, att.URL
		}
		return nil, ""

	case maxclient.AttachLocation:
		if att.Latitude == 0 && att.Longitude == 0 {
			return nil, "📍 Location"
		}
		geo := fmt.Sprintf("geo:%f,%f", att.Latitude, att.Longitude)
		return &bridgev2.ConvertedMessagePart{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgLocation,
				Body:    fmt.Sprintf("Location: https://maps.google.com/?q=%f,%f", att.Latitude, att.Longitude),
				GeoURI:  geo,
			},
		}, ""

	case maxclient.AttachControl:
		return &bridgev2.ConvertedMessagePart{
			Type: event.EventMessage,
			Content: &event.MessageEventContent{
				MsgType: event.MsgNotice,
				Body:    mc.describeControl(ctx, msg, att),
			},
		}, ""

	case maxclient.AttachCall:
		desc := "📞 Call"
		if att.CallType == "VIDEO" {
			desc = "📹 Video call"
		}
		switch att.HangupType {
		case "MISSED":
			desc += " (missed)"
		case "REJECTED":
			desc += " (rejected)"
		case "CANCELED":
			desc += " (cancelled)"
		}
		return &bridgev2.ConvertedMessagePart{
			Type:    event.EventMessage,
			Content: &event.MessageEventContent{MsgType: event.MsgNotice, Body: desc},
		}, ""

	case maxclient.AttachPoll:
		if att.Poll == nil {
			log.Warn().Msg("Poll that the bridge can't read")
			return nil, strings.TrimSpace("📊 "+att.Title) + "\n(a poll, open MAX to see it)"
		}
		return convertPoll(att.Poll)

	case maxclient.AttachKeyboard:
		// Bot keyboards can't be represented in Matrix.
		return nil, ""

	default:
		return nil, fmt.Sprintf("[Unsupported %s attachment, open MAX to view]", strings.ToLower(att.Type))
	}
}

func (mc *MaxClient) describeControl(ctx context.Context, msg *maxclient.Message, att *maxclient.Attach) string {
	actor := "Someone"
	if msg.Sender != 0 {
		actor = mc.userDisplayName(ctx, int64(msg.Sender))
	}
	var targets []string
	for _, id := range att.UserIDs {
		targets = append(targets, mc.userDisplayName(ctx, int64(id)))
	}
	if att.UserID != 0 && len(targets) == 0 {
		targets = append(targets, mc.userDisplayName(ctx, int64(att.UserID)))
	}
	who := strings.Join(targets, ", ")
	switch strings.ToLower(att.Event) {
	case "new":
		if att.Title != "" {
			return fmt.Sprintf("%s created the chat %q", actor, att.Title)
		}
		return actor + " created the chat"
	case "add":
		return fmt.Sprintf("%s added %s", actor, who)
	case "remove":
		return fmt.Sprintf("%s removed %s", actor, who)
	case "leave":
		return actor + " left the chat"
	case "joinbylink":
		return actor + " joined via invite link"
	case "title":
		return fmt.Sprintf("%s changed the chat title to %q", actor, att.Title)
	case "icon":
		return actor + " changed the chat photo"
	case "pin":
		return actor + " pinned a message"
	default:
		return fmt.Sprintf("%s: %s", actor, att.Event)
	}
}
