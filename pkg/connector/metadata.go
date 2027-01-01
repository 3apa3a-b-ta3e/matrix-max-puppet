// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/event"
)

func (mc *MaxConnector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		Portal:    func() any { return &PortalMetadata{} },
		Ghost:     nil,
		Message:   func() any { return &MessageMetadata{} },
		Reaction:  nil,
		UserLogin: func() any { return &UserLoginMetadata{} },
	}
}

// UserLoginMetadata is stored in the user_login table.
type UserLoginMetadata struct {
	// Token is the MAX login token (equivalent to a web session).
	Token string `json:"token"`
	// DeviceID must stay the same for the lifetime of the token.
	DeviceID string `json:"device_id"`
	// InstanceID is the mobile mt_instanceid, kept across reconnects.
	InstanceID string `json:"instance_id,omitempty"`
	// Mobile is true when this login uses the mobile (TLS) transport, which is
	// required for phone/SMS logins.
	Mobile bool   `json:"mobile,omitempty"`
	Phone  string `json:"phone,omitempty"`
	// ChatsSync is the server time (unix ms) up to which the bridge has received what happened in
	// all chats. What is newer is caught up on after the next login.
	ChatsSync int64 `json:"chats_sync,omitempty"`
}

// MessageMetadata is stored with each part of a message in the message table.
type MessageMetadata struct {
	// Attach identifies the MAX attachment the part was made from (see attachKey), "" if there's none.
	Attach string `json:"attach,omitempty"`
	// Media is what was sent to Matrix for the attachment, without the caption. An edit in MAX uses it
	// again. It's nil if the media couldn't be bridged.
	Media *event.MessageEventContent `json:"media,omitempty"`
	// Caption is true if the text of the message is in the caption of this part.
	Caption bool `json:"caption,omitempty"`
	// Poll is set if the part is a poll that can be voted in from Matrix.
	Poll *PollMetadata `json:"poll,omitempty"`
}

func messageMeta(msg *database.Message) *MessageMetadata {
	if meta, ok := msg.Metadata.(*MessageMetadata); ok && meta != nil {
		return meta
	}
	return &MessageMetadata{}
}

// PortalMetadata is stored in the portal table.
type PortalMetadata struct {
	ChatType string `json:"chat_type,omitempty"`
}
