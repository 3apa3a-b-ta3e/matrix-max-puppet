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

	"maunium.net/go/mautrix/bridgev2"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// ResolveIdentifier resolves a MAX user ID or phone number (+7...) and optionally creates a DM portal.
func (mc *MaxClient) ResolveIdentifier(ctx context.Context, identifier string, createChat bool) (*bridgev2.ResolveIdentifierResponse, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	identifier = strings.TrimSpace(identifier)
	var user *maxclient.User
	if strings.HasPrefix(identifier, "+") || strings.HasPrefix(identifier, "tel:") {
		phone := strings.TrimPrefix(identifier, "tel:")
		phone = "+" + strings.Map(func(r rune) rune {
			if r >= '0' && r <= '9' {
				return r
			}
			return -1
		}, phone)
		user, err = cli.GetContactByPhone(ctx, phone)
	} else {
		var userID int64
		userID, err = strconv.ParseInt(identifier, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("invalid identifier %q: expected a MAX user ID or a phone number starting with +", identifier)
		}
		user, err = cli.GetContact(ctx, userID)
	}
	if err != nil {
		return nil, fmt.Errorf("failed to look up user: %w", err)
	}
	mc.cacheUser(user)
	return mc.makeResolveResponse(ctx, user, createChat)
}

func (mc *MaxClient) makeResolveResponse(ctx context.Context, user *maxclient.User, createChat bool) (*bridgev2.ResolveIdentifierResponse, error) {
	userID := makeUserID(int64(user.ID))
	ghost, err := mc.main.Bridge.GetGhostByID(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to get ghost: %w", err)
	}
	info := mc.userToInfo(user)
	resp := &bridgev2.ResolveIdentifierResponse{
		Ghost:    ghost,
		UserID:   userID,
		UserInfo: info,
	}
	if createChat {
		chatID := maxclient.DialogID(mc.selfID, int64(user.ID))
		mc.cacheChat(&maxclient.Chat{
			ID:           maxclient.Int(chatID),
			Type:         maxclient.ChatTypeDialog,
			Participants: map[string]maxclient.Int{strconv.FormatInt(mc.selfID, 10): 0, user.ID.String(): 0},
		})
		resp.Chat = &bridgev2.CreateChatResponse{
			PortalKey:  mc.makePortalKey(chatID, maxclient.ChatTypeDialog),
			PortalInfo: mc.dmChatInfo(int64(user.ID)),
		}
	}
	return resp, nil
}

// CreateChatWithGhost creates a DM portal when a Matrix user starts a chat with a MAX ghost
// (e.g. by inviting @max_<id> to a new room in their client).
func (mc *MaxClient) CreateChatWithGhost(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.CreateChatResponse, error) {
	userID, err := parseUserID(ghost.ID)
	if err != nil {
		return nil, err
	}
	user, err := mc.getUser(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("failed to look up user: %w", err)
	}
	resp, err := mc.makeResolveResponse(ctx, user, true)
	if err != nil {
		return nil, err
	}
	return resp.Chat, nil
}

// GetContactList returns the user's MAX contacts (from the address book synced at login).
func (mc *MaxClient) GetContactList(ctx context.Context) ([]*bridgev2.ResolveIdentifierResponse, error) {
	mc.userCacheLock.RLock()
	users := make([]*maxclient.User, 0, len(mc.userCache))
	for _, user := range mc.userCache {
		if int64(user.ID) != mc.selfID {
			users = append(users, user)
		}
	}
	mc.userCacheLock.RUnlock()
	resp := make([]*bridgev2.ResolveIdentifierResponse, 0, len(users))
	for _, user := range users {
		item, err := mc.makeResolveResponse(ctx, user, false)
		if err != nil {
			return nil, err
		}
		resp = append(resp, item)
	}
	return resp, nil
}
