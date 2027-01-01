// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// ownEdits are the edits made from Matrix in the last minute, to recognise their echoes from MAX. Edits
// made on the phone in the same minute have another text. The zero value is ready.
type ownEdits struct {
	lock  sync.Mutex
	edits []ownEdit
}

type ownEdit struct {
	messageID networkid.MessageID
	text      string
	time      time.Time
}

const editEchoWindow = time.Minute

func newOwnEdit(messageID networkid.MessageID, text string) ownEdit {
	// MAX may change white space
	return ownEdit{messageID, strings.Join(strings.Fields(text), " "), time.Now()}
}

// take removes an edit, and returns false if there's none like it. Old ones are dropped.
func (o *ownEdits) take(edit ownEdit) bool {
	o.edits = slices.DeleteFunc(o.edits, func(e ownEdit) bool { return edit.time.Sub(e.time) > editEchoWindow })
	i := slices.IndexFunc(o.edits, func(e ownEdit) bool { return e.messageID == edit.messageID && e.text == edit.text })
	if i >= 0 {
		o.edits = slices.Delete(o.edits, i, i+1)
	}
	return i >= 0
}

// expect is called before an edit is sent to MAX. If that fails, the caller calls failed.
func (o *ownEdits) expect(messageID networkid.MessageID, text string) (failed func()) {
	edit := newOwnEdit(messageID, text)
	o.lock.Lock()
	defer o.lock.Unlock()
	_ = o.take(ownEdit{time: edit.time})
	o.edits = append(o.edits, edit)
	return func() { o.isEcho(messageID, text) }
}

// isEcho returns whether an edit from MAX is the echo of one from Matrix, each of which has one.
func (o *ownEdits) isEcho(messageID networkid.MessageID, text string) bool {
	o.lock.Lock()
	defer o.lock.Unlock()
	return o.take(newOwnEdit(messageID, text))
}

// An edit in MAX comes with the whole message. Its media is usually in the room already, so the
// message parts in the database have the media's MAX ID and what was sent to Matrix for it. That
// way an edited caption doesn't download and upload the media again, and can't lose it either.

// attachKey identifies the media of an attachment, "" if it has none.
func attachKey(att *maxclient.Attach) string {
	var id maxclient.Int
	link := ""
	switch att.Type {
	case maxclient.AttachPhoto:
		id, link = att.PhotoID, att.BaseURL
	case maxclient.AttachVideo:
		id = att.VideoID
	case maxclient.AttachFile:
		id = att.FileID
	case maxclient.AttachAudio:
		id, link = att.AudioID, att.URL
	case maxclient.AttachSticker:
		id, link = att.StickerID, att.URL
	case maxclient.AttachPoll:
		if att.Poll == nil {
			return ""
		}
		return pollKey(att.Poll)
	default:
		return ""
	}
	if id != 0 {
		return fmt.Sprintf("%s:%d", att.Type, int64(id))
	}
	// Without the query: it gives access to the media, and changes
	link, _, _ = strings.Cut(link, "?")
	return att.Type + ":" + link
}

// withoutCaption returns a copy of a media message that only contains the media.
func withoutCaption(content *event.MessageEventContent) *event.MessageEventContent {
	media := &event.MessageEventContent{
		MsgType:      content.MsgType,
		Body:         content.GetFileName(),
		FileName:     content.FileName,
		URL:          content.URL,
		File:         content.File,
		MSC3245Voice: content.MSC3245Voice,
		MSC1767Audio: content.MSC1767Audio,
	}
	if content.Info != nil {
		info := *content.Info
		media.Info = &info
	}
	return media
}

// noteMedia sets the metadata of a part that was just made from an attachment.
func noteMedia(part *bridgev2.ConvertedMessagePart, att *maxclient.Attach) {
	key := attachKey(att)
	if part == nil || key == "" {
		return
	}
	meta := &MessageMetadata{Attach: key}
	if old, ok := part.DBMetadata.(*MessageMetadata); ok {
		meta.Poll = old.Poll
	}
	if part.Content.URL != "" || part.Content.File != nil {
		meta.Media = withoutCaption(part.Content)
	}
	part.DBMetadata = meta
}

// knownMediaPart returns the part for an attachment whose media is in the room already, or nil.
func knownMediaPart(att *maxclient.Attach, known map[string]*MessageMetadata) *bridgev2.ConvertedMessagePart {
	old := known[attachKey(att)]
	if old == nil || old.Media == nil {
		return nil
	}
	part := &bridgev2.ConvertedMessagePart{
		Type:       event.EventMessage,
		Content:    withoutCaption(old.Media),
		DBMetadata: &MessageMetadata{Attach: old.Attach, Media: old.Media},
	}
	if att.Type == maxclient.AttachSticker {
		part.Type = event.EventSticker
	}
	return part
}

// setCaption puts the text of a message into the caption of a media part.
func setCaption(part *bridgev2.ConvertedMessagePart, text *event.MessageEventContent) {
	content := part.Content
	if content.FileName == "" {
		content.FileName = content.Body
	}
	content.Body = text.Body
	content.Format = text.Format
	content.FormattedBody = text.FormattedBody
	content.Mentions = text.Mentions
	if meta, ok := part.DBMetadata.(*MessageMetadata); ok {
		meta.Caption = true
	}
}

func (mc *MaxClient) convertEdit(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, existing []*database.Message, msg *maxclient.Message) (*bridgev2.ConvertedEdit, error) {
	known := make(map[string]*MessageMetadata)
	for _, part := range existing {
		if meta := messageMeta(part); meta.Attach != "" {
			known[meta.Attach] = meta
		}
	}
	converted, err := mc.convertMessageWith(ctx, portal, intent, msg, known)
	if err != nil {
		return nil, err
	}
	edit := matchEdit(existing, converted.Parts, known)
	if edit == nil {
		zerolog.Ctx(ctx).Warn().Msg("Not bridging an edit in MAX: the message's media could not be fetched")
		return nil, bridgev2.ErrIgnoringRemoteEvent
	}
	return edit, nil
}

// matchEdit finds out which parts of a message in the room an edit changes, adds or removes. Media
// that couldn't be fetched stays as it is, and so do polls. It returns nil if nothing can be changed because
// of media that is missing.
func matchEdit(existing []*database.Message, parts []*bridgev2.ConvertedMessagePart, known map[string]*MessageMetadata) *bridgev2.ConvertedEdit {
	newMeta := func(part *bridgev2.ConvertedMessagePart) *MessageMetadata {
		if meta, ok := part.DBMetadata.(*MessageMetadata); ok {
			return meta
		}
		return &MessageMetadata{}
	}
	failed := func(part *bridgev2.ConvertedMessagePart) bool {
		return newMeta(part).Attach != "" && newMeta(part).Media == nil && newMeta(part).Poll == nil
	}
	hasMedia := false
	for _, part := range parts {
		hasMedia = hasMedia || newMeta(part).Attach != ""
	}

	// old contains the part in the room for each new one, nil if there's none.
	old := make([]*database.Message, len(parts))
	used := make(map[*database.Message]bool)
	match := func(ok func(i int, msg *database.Message) bool) {
		for i := range parts {
			for _, msg := range existing {
				if old[i] == nil && !used[msg] && ok(i, msg) {
					old[i] = msg
					used[msg] = true
				}
			}
		}
	}
	byID := func(i int, msg *database.Message) bool { return msg.PartID == parts[i].ID }
	legacy := hasMedia && len(known) == 0
	if legacy {
		// Bridged before the media was noted in the database: the parts are in the same order, if
		// there are as many.
		for _, part := range parts {
			if failed(part) && len(parts) != len(existing) {
				return nil
			}
		}
		match(byID)
	} else {
		isMedia := func(i int) bool { return newMeta(parts[i]).Attach != "" }
		match(func(i int, msg *database.Message) bool {
			return isMedia(i) && messageMeta(msg).Attach == newMeta(parts[i]).Attach
		})
		// Other media instead
		match(func(i int, msg *database.Message) bool { return isMedia(i) && messageMeta(msg).Attach != "" })
		match(func(i int, msg *database.Message) bool { return !isMedia(i) && messageMeta(msg).Attach == "" })
	}

	edit := &bridgev2.ConvertedEdit{}
	// Text that was added to several photos can't get a message of its own above them, so it becomes
	// the caption of the first one.
	if !legacy && len(parts) > 1 && old[0] == nil && newMeta(parts[0]).Attach == "" {
		if slices.ContainsFunc(parts, failed) {
			return nil // the text was or would be the caption of what is missing
		}
		for i, part := range parts {
			if old[i] != nil && isCaptionable(part) {
				setCaption(part, parts[0].Content)
				parts, old = parts[1:], old[1:]
				break
			}
		}
	}
	nextID := 0
	for _, msg := range existing {
		id, _ := strconv.Atoi(cmp.Or(string(msg.PartID), "0"))
		nextID = max(nextID, id+1)
	}
	for i, part := range parts {
		meta := newMeta(part)
		switch {
		case old[i] == nil:
			if edit.AddedParts == nil {
				edit.AddedParts = &bridgev2.ConvertedMessage{}
			}
			part.ID = networkid.PartID(strconv.Itoa(nextID))
			nextID++
			edit.AddedParts.Parts = append(edit.AddedParts.Parts, part)
		case failed(part):
			// What is in the room is better
		case meta.Poll != nil:
			// The question and answers of a poll don't change
		case known[meta.Attach] != nil && known[meta.Attach].Media == meta.Media && !meta.Caption && !messageMeta(old[i]).Caption:
			// The same media, without a caption before and now
		default:
			old[i].Metadata = meta
			edit.ModifiedParts = append(edit.ModifiedParts, &bridgev2.ConvertedEditPart{
				Part:    old[i],
				Type:    part.Type,
				Content: part.Content,
				Extra:   part.Extra,
			})
		}
	}
	if !legacy {
		for _, msg := range existing {
			// A poll that is closed now is a text. The poll stays too: others have voted there.
			if !used[msg] && messageMeta(msg).Poll == nil {
				edit.DeletedParts = append(edit.DeletedParts, msg)
			}
		}
	}
	return edit
}
