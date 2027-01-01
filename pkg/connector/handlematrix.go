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
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rs/zerolog"
	"go.mau.fi/util/variationselector"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"
	"maunium.net/go/mautrix/id"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

func (mc *MaxClient) HandleMatrixMessage(ctx context.Context, msg *bridgev2.MatrixMessage) (*bridgev2.MatrixMessageResponse, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return nil, err
	}
	params := maxclient.SendMessageParams{ChatID: chatID, Notify: true}
	if msg.ReplyTo != nil {
		if replyID, err := parseMessageID(msg.ReplyTo.ID); err == nil {
			params.ReplyTo = replyID
		}
	}

	content := msg.Content
	content.RemoveReplyFallback()
	params.Text, params.Elements, err = matrixText(content, mc.maxUsers(ctx, msg.Portal))
	if err != nil {
		return nil, err
	}
	if content.MsgType.IsMedia() {
		attach, err := mc.uploadMatrixMedia(ctx, cli, content)
		if err != nil {
			return nil, err
		}
		params.Attaches = []maxclient.SendAttach{attach}
	}
	if params.Text == "" && len(params.Attaches) == 0 {
		return nil, fmt.Errorf("empty message")
	}

	mc.catchUpBeforeSending(ctx, msg.Portal, chatID)

	// The client message ID (cid) is echoed back in the NOTIF_MESSAGE for this message,
	// which may arrive before SendMessage returns. Register it so the echo is ignored.
	params.Cid = maxclient.NextCid()
	txnID := networkid.TransactionID(strconv.FormatInt(params.Cid, 10))
	msg.AddPendingToIgnore(txnID)
	sent, err := cli.SendMessage(ctx, params)
	if plain, ok := withoutMentions(ctx, err, params.Elements); ok {
		params.Elements = plain
		sent, err = cli.SendMessage(ctx, params)
	}
	if err != nil {
		return nil, err
	}
	mc.noteMissed(ctx, msg.Portal, chatID)
	timestamp := time.UnixMilli(int64(sent.Time))
	if sent.Time == 0 {
		timestamp = time.Now()
	}
	meta := &MessageMetadata{}
	if content.MsgType.IsMedia() && len(sent.Attaches) == 1 {
		// For edits made in MAX later
		meta.Attach = attachKey(&sent.Attaches[0])
		meta.Media = withoutCaption(content)
		meta.Caption = params.Text != ""
	}
	return &bridgev2.MatrixMessageResponse{
		DB: &database.Message{
			Metadata:  meta,
			ID:        makeMessageID(chatID, int64(sent.ID)),
			SenderID:  makeUserID(mc.selfID),
			Timestamp: timestamp,
		},
		RemovePending: txnID,
	}, nil
}

// maxUsers returns a function that returns the MAX ID of a Matrix user in a room, 0 if they have none:
// a ghost, or someone who uses the bridge and has the room through it.
func (mc *MaxClient) maxUsers(ctx context.Context, portal *bridgev2.Portal) func(userID id.UserID) int64 {
	return func(userID id.UserID) int64 {
		if ghostID, ok := mc.main.Bridge.Matrix.ParseGhostMXID(userID); ok {
			maxID, _ := parseUserID(ghostID) // not that of a chat's ghost
			return maxID
		}
		if userID == mc.userLogin.UserMXID {
			return mc.selfID
		}
		logins, err := mc.main.Bridge.DB.UserPortal.GetAllForUserInPortal(ctx, userID, portal.PortalKey)
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to find the MAX account of a mentioned user")
		}
		for _, login := range logins {
			if maxID, err := strconv.ParseInt(string(login.LoginID), 10, 64); err == nil {
				return maxID
			}
		}
		return 0
	}
}

// withoutMentions returns the elements without the mentions, and true if there are any and MAX has refused
// them: a message that calls nobody is better than none.
func withoutMentions(ctx context.Context, err error, elements []maxclient.Element) ([]maxclient.Element, bool) {
	var apiErr *maxclient.Error
	isMention := func(el maxclient.Element) bool { return el.Type == maxclient.ElementUserMention }
	if !errors.As(err, &apiErr) || apiErr.IsRateLimit() || !slices.ContainsFunc(elements, isMention) {
		return nil, false
	}
	zerolog.Ctx(ctx).Warn().Err(err).Msg("MAX refused a message with mentions, sending it again without them")
	return slices.DeleteFunc(slices.Clone(elements), isMention), true
}

// matrixText returns the text of a Matrix message in MAX, which for media is the caption.
func matrixText(content *event.MessageEventContent, maxUser func(userID id.UserID) int64) (string, []maxclient.Element, error) {
	switch {
	case content.MsgType == event.MsgText, content.MsgType == event.MsgNotice:
		text, elements := matrixToMax(content, maxUser)
		return text, elements, nil
	case content.MsgType == event.MsgEmote:
		const prefix = "* "
		text, elements := matrixToMax(content, maxUser)
		for i := range elements {
			elements[i].From += len(prefix)
		}
		return prefix + text, elements, nil
	case content.MsgType.IsMedia():
		if content.GetCaption() == "" {
			return "", nil, nil // the body is the file name
		}
		text, elements := matrixToMax(content, maxUser)
		return text, elements, nil
	case content.MsgType == event.MsgLocation:
		return locationText(content), nil, nil
	default:
		return "", nil, fmt.Errorf("%w: %s", bridgev2.ErrUnsupportedMessageType, content.MsgType)
	}
}

func locationText(content *event.MessageEventContent) string {
	geo := strings.TrimPrefix(content.GeoURI, "geo:")
	if idx := strings.IndexAny(geo, ";?"); idx >= 0 {
		geo = geo[:idx]
	}
	if geo == "" {
		return "📍 " + content.Body
	}
	return "📍 https://maps.google.com/?q=" + geo
}

func (mc *MaxClient) uploadMatrixMedia(ctx context.Context, cli *maxclient.Client, content *event.MessageEventContent) (maxclient.SendAttach, error) {
	if content.Info != nil && content.Info.Size > 0 && int64(content.Info.Size) > mc.main.mediaSizeLimit() {
		return nil, fmt.Errorf("file is too large (%d bytes)", content.Info.Size)
	}
	uri := content.URL
	if content.File != nil {
		uri = content.File.URL
	}
	data, err := mc.main.Bridge.Bot.DownloadMedia(ctx, uri, content.File)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", bridgev2.ErrMediaDownloadFailed, err)
	}
	fileName := content.GetFileName()
	if fileName == "" {
		fileName = "file"
	}
	mimeType := ""
	if content.Info != nil {
		mimeType = content.Info.MimeType
	}
	if mimeType == "" {
		mimeType = http.DetectContentType(data)
	}

	switch {
	case content.MsgType == event.MsgImage && mimeType != "image/gif":
		token, err := cli.UploadPhoto(ctx, data, fileName, mimeType)
		if err != nil {
			return nil, err
		}
		return maxclient.PhotoAttach(token), nil
	case content.MsgType == event.MsgVideo:
		videoID, token, err := cli.UploadVideo(ctx, data, fileName)
		if err != nil {
			return nil, err
		}
		return maxclient.VideoAttach(videoID, token), nil
	default:
		// GIFs, audio and other files are sent as documents to preserve them as-is.
		fileID, err := cli.UploadFile(ctx, data, fileName)
		if err != nil {
			return nil, err
		}
		return maxclient.FileAttach(fileID), nil
	}
}

func (mc *MaxClient) HandleMatrixEdit(ctx context.Context, msg *bridgev2.MatrixEdit) error {
	cli, err := mc.requireClient()
	if err != nil {
		return err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return err
	}
	msgID, err := parseMessageID(msg.EditTarget.ID)
	if err != nil {
		return err
	}
	content := msg.Content
	content.RemoveReplyFallback()
	text, elements, err := matrixText(content, mc.maxUsers(ctx, msg.Portal))
	if err != nil {
		return err
	}
	isMedia := content.MsgType.IsMedia()
	if text == "" && !isMedia {
		return fmt.Errorf("empty message")
	}
	mc.markEditedFromMatrix(makeMessageID(chatID, msgID))
	edited, err := cli.EditMessage(ctx, chatID, msgID, text, elements, isMedia)
	if plain, ok := withoutMentions(ctx, err, elements); ok {
		edited, err = cli.EditMessage(ctx, chatID, msgID, text, plain, isMedia)
	}
	if err != nil {
		return err
	}
	if isMedia && edited != nil && edited.ID != 0 && len(edited.Attaches) == 0 {
		zerolog.Ctx(ctx).Warn().Int64("message_id", msgID).Msg("MAX's answer to an edited caption has no media: it may have been removed")
	}
	if meta := messageMeta(msg.EditTarget); meta.Attach != "" {
		meta.Caption = text != ""
	}
	return nil
}

func (mc *MaxClient) HandleMatrixMessageRemove(ctx context.Context, msg *bridgev2.MatrixMessageRemove) error {
	cli, err := mc.requireClient()
	if err != nil {
		return err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return err
	}
	msgID, err := parseMessageID(msg.TargetMessage.ID)
	if err != nil {
		return err
	}
	return cli.DeleteMessages(ctx, chatID, []int64{msgID}, false)
}

func (mc *MaxClient) PreHandleMatrixReaction(ctx context.Context, msg *bridgev2.MatrixReaction) (bridgev2.MatrixReactionPreResponse, error) {
	// MAX allows a single reaction per user per message, so a new reaction replaces the old one.
	return bridgev2.MatrixReactionPreResponse{
		SenderID:     makeUserID(mc.selfID),
		EmojiID:      "",
		Emoji:        variationselector.FullyQualify(msg.Content.RelatesTo.Key),
		MaxReactions: 1,
	}, nil
}

func (mc *MaxClient) HandleMatrixReaction(ctx context.Context, msg *bridgev2.MatrixReaction) (*database.Reaction, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return nil, err
	}
	msgID, err := parseMessageID(msg.TargetMessage.ID)
	if err != nil {
		return nil, err
	}
	emoji := msg.PreHandleResp.Emoji
	if err = cli.AddReaction(ctx, chatID, msgID, emoji); err != nil {
		// Some clients send emoji without the variation selector, retry with the stripped form.
		stripped := variationselector.Remove(emoji)
		if stripped == emoji || cli.AddReaction(ctx, chatID, msgID, stripped) != nil {
			return nil, err
		}
	}
	return nil, nil
}

func (mc *MaxClient) HandleMatrixReactionRemove(ctx context.Context, msg *bridgev2.MatrixReactionRemove) error {
	cli, err := mc.requireClient()
	if err != nil {
		return err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return err
	}
	msgID, err := parseMessageID(msg.TargetReaction.MessageID)
	if err != nil {
		return err
	}
	return cli.RemoveReaction(ctx, chatID, msgID)
}

func (mc *MaxClient) HandleMatrixReadReceipt(ctx context.Context, msg *bridgev2.MatrixReadReceipt) error {
	cli, err := mc.requireClient()
	if err != nil {
		return err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return err
	}
	target := msg.ExactMessage
	if target == nil {
		target, err = mc.main.Bridge.DB.Message.GetLastPartAtOrBeforeTime(ctx, msg.Portal.PortalKey, msg.ReadUpTo)
		if err != nil {
			return err
		}
	}
	if target == nil {
		return nil
	}
	msgID, err := parseMessageID(target.ID)
	if err != nil {
		return err
	}
	return cli.MarkRead(ctx, chatID, msgID)
}

func (mc *MaxClient) HandleMatrixTyping(ctx context.Context, msg *bridgev2.MatrixTyping) error {
	if !msg.IsTyping {
		return nil
	}
	cli, err := mc.requireClient()
	if err != nil {
		return err
	}
	chatID, err := parsePortalID(msg.Portal.ID)
	if err != nil {
		return err
	}
	return cli.SendTyping(ctx, chatID)
}
