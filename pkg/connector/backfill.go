// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"strconv"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"matrix-max-puppet/pkg/maxclient"
)

const maxHistoryBatch = 100

func (mc *MaxClient) FetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	chatID, err := parsePortalID(params.Portal.ID)
	if err != nil {
		return nil, err
	}
	count := params.Count
	if count <= 0 || count > maxHistoryBatch {
		count = maxHistoryBatch
	}
	log := zerolog.Ctx(ctx).With().Int64("chat_id", chatID).Bool("forward", params.Forward).Logger()

	var anchorTS int64
	if params.AnchorMessage != nil {
		anchorTS = params.AnchorMessage.Timestamp.UnixMilli()
	}
	var msgs []*maxclient.Message
	if params.Forward {
		// Messages newer than the anchor (catching up after downtime).
		from := anchorTS
		if from == 0 {
			from = time.Now().Add(-24 * time.Hour).UnixMilli()
		}
		msgs, err = cli.GetHistory(ctx, chatID, from, 0, count)
		if err != nil {
			return nil, err
		}
		filtered := msgs[:0]
		for _, msg := range msgs {
			if int64(msg.Time) > anchorTS {
				filtered = append(filtered, msg)
			}
		}
		msgs = filtered
	} else {
		// Messages older than the cursor/anchor (history).
		from := time.Now().UnixMilli()
		if params.Cursor != "" {
			if cursorTS, err := strconv.ParseInt(string(params.Cursor), 10, 64); err == nil {
				from = cursorTS
			}
		} else if anchorTS != 0 {
			from = anchorTS
		}
		msgs, err = cli.GetHistory(ctx, chatID, from, count, 0)
		if err != nil {
			return nil, err
		}
		filtered := msgs[:0]
		for _, msg := range msgs {
			if params.Cursor == "" && anchorTS == 0 || int64(msg.Time) < from {
				filtered = append(filtered, msg)
			}
		}
		msgs = filtered
	}

	resp := &bridgev2.FetchMessagesResponse{
		Forward: params.Forward,
		HasMore: len(msgs) > 0 && len(msgs) >= count-1,
	}
	if !params.Forward && len(msgs) > 0 {
		resp.Cursor = networkid.PaginationCursor(strconv.FormatInt(int64(msgs[0].Time), 10))
	}
	for _, msg := range msgs {
		if msg.Status == maxclient.MessageStatusRemoved {
			continue
		}
		if msg.ChatID == 0 {
			msg.ChatID = maxclient.Int(chatID)
		}
		sender := mc.makeSender(int64(msg.Sender))
		intent, ok := params.Portal.GetIntentFor(ctx, sender, mc.userLogin, bridgev2.RemoteEventBackfill)
		if !ok {
			continue
		}
		converted, err := mc.convertMessage(ctx, params.Portal, intent, msg)
		if err != nil {
			log.Warn().Err(err).Int64("message_id", int64(msg.ID)).Msg("Failed to convert message for backfill")
			continue
		}
		bm := &bridgev2.BackfillMessage{
			ConvertedMessage: converted,
			Sender:           sender,
			ID:               makeMessageID(int64(msg.ID)),
			Timestamp:        time.UnixMilli(int64(msg.Time)),
		}
		if msg.ReactionInfo != nil && msg.ReactionInfo.YourReaction != "" {
			bm.Reactions = []*bridgev2.BackfillReaction{{
				Sender: mc.makeSender(mc.selfID),
				Emoji:  msg.ReactionInfo.YourReaction,
			}}
		}
		resp.Messages = append(resp.Messages, bm)
	}
	log.Debug().Int("count", len(resp.Messages)).Bool("has_more", resp.HasMore).Msg("Fetched MAX history")
	return resp, nil
}
