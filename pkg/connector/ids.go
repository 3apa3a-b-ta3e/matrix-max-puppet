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
	"strconv"
	"strings"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
)

func makeUserID(userID int64) networkid.UserID {
	return networkid.UserID(strconv.FormatInt(userID, 10))
}

func makeUserLoginID(userID int64) networkid.UserLoginID {
	return networkid.UserLoginID(strconv.FormatInt(userID, 10))
}

func makePortalID(chatID int64) networkid.PortalID {
	return networkid.PortalID(strconv.FormatInt(chatID, 10))
}

// makeMessageID returns the ID under which the bridge knows a message. bridgev2 wants it to be unique
// across all rooms, and it isn't known whether MAX's own IDs are, so it contains the chat.
func makeMessageID(chatID, messageID int64) networkid.MessageID {
	return networkid.MessageID(fmt.Sprintf("%d:%d", chatID, messageID))
}

// parseMessageID returns MAX's ID of a message, also from the earlier form without the chat.
func parseMessageID(id networkid.MessageID) (int64, error) {
	_, messageID, found := strings.Cut(string(id), ":")
	if !found {
		messageID = string(id)
	}
	return parseInt64ID(networkid.MessageID(messageID))
}

// chatUserPrefix is what the ID of the ghost of a chat starts with. Channel posts that don't say who
// wrote them come from it.
const chatUserPrefix = "chat-"

func makeChatUserID(chatID int64) networkid.UserID {
	return networkid.UserID(chatUserPrefix + strconv.FormatInt(chatID, 10))
}

// parseChatUserID returns the chat whose ghost has the given ID, false if it's the ghost of a user.
func parseChatUserID(id networkid.UserID) (int64, bool) {
	chatID, ok := strings.CutPrefix(string(id), chatUserPrefix)
	if !ok {
		return 0, false
	}
	parsed, err := strconv.ParseInt(chatID, 10, 64)
	return parsed, err == nil
}

func parseInt64ID[T ~string](id T) (int64, error) {
	val, err := strconv.ParseInt(string(id), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid MAX ID %q: %w", id, err)
	}
	return val, nil
}

func parseUserID(id networkid.UserID) (int64, error)     { return parseInt64ID(id) }
func parsePortalID(id networkid.PortalID) (int64, error) { return parseInt64ID(id) }

// keyMessageIDsHaveChat is set in the database once all message IDs in it contain the chat.
const keyMessageIDsHaveChat database.Key = "max_message_ids_have_chat"

// addChatsToMessageIDs changes the message IDs that an earlier version of the bridge has stored.
func addChatsToMessageIDs(ctx context.Context, db *database.Database) error {
	if db.KV.Get(ctx, keyMessageIDsHaveChat) != "" {
		return nil
	}
	zerolog.Ctx(ctx).Info().Msg("Adding the chats to the stored message IDs, which takes about a minute per million messages")
	return db.DoTxn(ctx, nil, func(ctx context.Context) error {
		// Reactions follow their message. The portal's ID is the chat's.
		for _, query := range []string{
			`UPDATE message SET id = room_id || ':' || id WHERE bridge_id = $1 AND id NOT LIKE '%:%'`,
			`UPDATE message SET reply_to_id = room_id || ':' || reply_to_id WHERE bridge_id = $1 AND reply_to_id <> '' AND reply_to_id NOT LIKE '%:%'`,
			`UPDATE backfill_task SET oldest_message_id = portal_id || ':' || oldest_message_id WHERE bridge_id = $1 AND oldest_message_id <> '' AND oldest_message_id NOT LIKE '%:%'`,
		} {
			if _, err := db.Exec(ctx, query, db.BridgeID); err != nil {
				return fmt.Errorf("failed to add the chats to the message IDs: %w", err)
			}
		}
		return db.KV.SetWithError(ctx, keyMessageIDsHaveChat, "1")
	})
}
