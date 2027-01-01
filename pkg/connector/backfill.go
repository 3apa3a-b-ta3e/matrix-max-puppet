// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

const maxHistoryBatch = 100

func (mc *MaxClient) FetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
	if !params.Forward {
		return mc.fetchMessages(ctx, params)
	}
	catchUps := mc.catchUps.Load() // those of this connection, also if it's lost in the meantime
	resp, err := mc.fetchMessages(ctx, params)
	if chatID, idErr := parsePortalID(params.Portal.ID); idErr == nil {
		if err != nil {
			catchUps.set(chatID, catchUpNone)
			if params.AnchorMessage != nil {
				mc.missed.Store(chatID, true)
			}
		} else {
			catchUps.set(chatID, catchUpDone)
			mc.missed.Delete(chatID)
		}
	}
	return resp, err
}

func (mc *MaxClient) fetchMessages(ctx context.Context, params bridgev2.FetchMessagesParams) (*bridgev2.FetchMessagesResponse, error) {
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

	var anchorTS, anchorID int64
	if params.AnchorMessage != nil {
		anchorTS = params.AnchorMessage.Timestamp.UnixMilli()
		anchorID, _ = parseMessageID(params.AnchorMessage.ID)
	}
	var msgs []*maxclient.Message
	skipped := false
	if params.Forward {
		// bridgev2 asks only once and wants everything, up to its limit. It drops the messages it has
		// already bridged itself.
		limit := params.Count
		if limit <= 0 {
			limit = maxHistoryBatch
		}
		newest, _ := params.BundledData.(newestMessageTime)
		if params.AnchorMessage == nil {
			// The latest messages, for a new room
			msgs, skipped, err = fetchLatest(log.WithContext(ctx), cli, chatID, int64(newest), limit)
		} else {
			// Messages newer than the anchor, to catch up after downtime
			msgs, skipped, err = fetchNewer(log.WithContext(ctx), cli, chatID, anchorTS, anchorID, int64(newest), limit)
		}
		if err != nil {
			return nil, err
		}
		if skipped && params.AnchorMessage != nil {
			log.Warn().Int("limit", limit).
				Msg("More messages were missed than the bridge catches up on (backfill.max_catchup_messages), the older ones are skipped")
			mc.sendNotice(log.WithContext(ctx), params.Portal, fmt.Sprintf("More messages arrived here while the bridge was "+
				"disconnected than it catches up on. Only the newest %d follow, open MAX to read the ones before them.", len(msgs)))
		}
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

	var chat *maxclient.Chat
	if slices.ContainsFunc(msgs, func(msg *maxclient.Message) bool { return msg.Sender == 0 }) {
		if chat, err = mc.getChat(ctx, chatID); err != nil {
			return nil, err
		}
	}
	resp := &bridgev2.FetchMessagesResponse{
		Forward: params.Forward,
		HasMore: skipped || !params.Forward && len(msgs) > 0 && len(msgs) >= count-1,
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
		sender := mc.messageSender(msg, chat)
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
			ID:               makeMessageID(chatID, int64(msg.ID)),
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
