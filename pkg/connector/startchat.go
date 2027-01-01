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
	"regexp"
	"strconv"
	"strings"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// parseIdentifier tells phone numbers from MAX user IDs. Russian numbers are also recognised without a plus:
// taking one for an ID could find a stranger. "id:" in front makes it an ID in any case.
func parseIdentifier(identifier string) (phone string, userID int64, err error) {
	identifier = strings.TrimSpace(identifier)
	if number, ok := strings.CutPrefix(identifier, "tel:"); ok {
		return normalizePhone(number), 0, nil
	}
	number, isID := strings.CutPrefix(identifier, "id:")
	if !isID && phonePattern.MatchString(identifier) {
		return normalizePhone(identifier), 0, nil
	}
	if userID, err = strconv.ParseInt(strings.TrimSpace(number), 10, 64); err != nil || userID <= 0 {
		return "", 0, fmt.Errorf("invalid identifier %q: expected a phone number, like +7 900 123-45-67, or a MAX user ID", identifier)
	}
	return "", userID, nil
}

// phonePattern matches what starts with a plus, and Russian numbers: 7, 8 or nothing, and then ten digits of
// which the first is 9. There may be spaces, hyphens and brackets in between.
var phonePattern = regexp.MustCompile(`^(\+[\d\s()-]+|([78][\s(-]*)?9([\s()-]*\d){9})$`)

// ResolveIdentifier resolves a MAX user ID or phone number and optionally creates a DM portal.
func (mc *MaxClient) ResolveIdentifier(ctx context.Context, identifier string, createChat bool) (*bridgev2.ResolveIdentifierResponse, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	phone, userID, err := parseIdentifier(identifier)
	if err != nil {
		return nil, err
	}
	var user *maxclient.User
	if phone != "" {
		user, err = cli.GetContactByPhone(ctx, phone)
	} else {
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

// GetContactList returns the user's MAX contacts, from the address book that came with the login.
func (mc *MaxClient) GetContactList(ctx context.Context) ([]*bridgev2.ResolveIdentifierResponse, error) {
	contacts := mc.contacts.Load()
	if contacts == nil {
		return nil, bridgev2.ErrNotLoggedIn
	}
	resp := make([]*bridgev2.ResolveIdentifierResponse, 0, len(*contacts))
	for _, userID := range *contacts {
		user, err := mc.getUser(ctx, userID)
		if err != nil {
			zerolog.Ctx(ctx).Warn().Err(err).Int64("user_id", userID).Msg("Left a contact out of the list")
			continue
		}
		item, err := mc.makeResolveResponse(ctx, user, false)
		if err != nil {
			return nil, err
		}
		resp = append(resp, item)
	}
	return resp, nil
}
