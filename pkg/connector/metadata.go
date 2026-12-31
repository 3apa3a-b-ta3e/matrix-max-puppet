// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"maunium.net/go/mautrix/bridgev2/database"
)

func (mc *MaxConnector) GetDBMetaTypes() database.MetaTypes {
	return database.MetaTypes{
		Portal:    func() any { return &PortalMetadata{} },
		Ghost:     nil,
		Message:   nil,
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
	// ChatsSync is the server time of the last successful login, used for incremental sync.
	ChatsSync int64 `json:"chats_sync,omitempty"`
}

// PortalMetadata is stored in the portal table.
type PortalMetadata struct {
	ChatType string `json:"chat_type,omitempty"`
}
