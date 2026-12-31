// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"fmt"
	"strconv"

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

func makeMessageID(messageID int64) networkid.MessageID {
	return networkid.MessageID(strconv.FormatInt(messageID, 10))
}

func parseInt64ID[T ~string](id T) (int64, error) {
	val, err := strconv.ParseInt(string(id), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid MAX ID %q: %w", id, err)
	}
	return val, nil
}

func parseUserID(id networkid.UserID) (int64, error)       { return parseInt64ID(id) }
func parsePortalID(id networkid.PortalID) (int64, error)   { return parseInt64ID(id) }
func parseMessageID(id networkid.MessageID) (int64, error) { return parseInt64ID(id) }
