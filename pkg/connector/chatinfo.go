// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"net/url"
	"strconv"

	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

func ptr[T any](v T) *T {
	return &v
}

func (mc *MaxClient) GetChatInfo(ctx context.Context, portal *bridgev2.Portal) (*bridgev2.ChatInfo, error) {
	chatID, err := parsePortalID(portal.ID)
	if err != nil {
		return nil, err
	}
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	chat, err := cli.GetChat(ctx, chatID)
	if err != nil {
		return nil, err
	}
	mc.cacheChat(chat)
	return mc.chatToInfo(ctx, chat), nil
}

func (mc *MaxClient) GetUserInfo(ctx context.Context, ghost *bridgev2.Ghost) (*bridgev2.UserInfo, error) {
	if chatID, ok := parseChatUserID(ghost.ID); ok {
		chat, err := mc.getChat(ctx, chatID)
		if err != nil {
			return nil, err
		}
		return mc.chatToUserInfo(chat), nil
	}
	userID, err := parseUserID(ghost.ID)
	if err != nil {
		return nil, err
	}
	user, err := mc.getUser(ctx, userID)
	if err != nil {
		return nil, err
	}
	return mc.userToInfo(user), nil
}

// dialogPeer returns the other participant of a dialog.
func (mc *MaxClient) dialogPeer(chat *maxclient.Chat) int64 {
	for _, id := range chat.ParticipantIDs() {
		if id != mc.selfID {
			return id
		}
	}
	if len(chat.Participants) == 1 {
		// Dialog with yourself ("Saved messages").
		return mc.selfID
	}
	return maxclient.DialogID(int64(chat.ID), mc.selfID)
}

func (mc *MaxClient) dmChatInfo(peerID int64) *bridgev2.ChatInfo {
	members := &bridgev2.ChatMemberList{
		IsFull:      true,
		OtherUserID: makeUserID(peerID),
		MemberMap: bridgev2.ChatMemberMap{}.
			Set(bridgev2.ChatMember{EventSender: mc.makeSender(mc.selfID), Membership: event.MembershipJoin}).
			Set(bridgev2.ChatMember{EventSender: mc.makeSender(peerID), Membership: event.MembershipJoin}),
	}
	info := &bridgev2.ChatInfo{
		Members:     members,
		Type:        ptr(database.RoomTypeDM),
		CanBackfill: true,
	}
	if peerID == mc.selfID {
		info.Name = ptr("Saved messages")
	}
	return info
}

func (mc *MaxClient) chatToInfo(ctx context.Context, chat *maxclient.Chat) *bridgev2.ChatInfo {
	var info *bridgev2.ChatInfo
	if chat.Type == maxclient.ChatTypeDialog {
		info = mc.dmChatInfo(mc.dialogPeer(chat))
	} else {
		info = &bridgev2.ChatInfo{
			Name:        ptr(chat.Title),
			Topic:       ptr(chat.Description),
			Avatar:      mc.makeAvatar(chat.IconURL(), ""),
			CanBackfill: true,
		}
		ids := chat.ParticipantIDs()
		limit := mc.main.Config.MaxMemberSync
		isFull := true
		if limit > 0 && len(ids) > limit {
			ids = ids[:limit]
			isFull = false
		}
		if chat.ParticipantsCount > len(ids) {
			isFull = false
		}
		members := &bridgev2.ChatMemberList{
			IsFull:           isFull,
			TotalMemberCount: chat.ParticipantsCount,
			MemberMap:        make(bridgev2.ChatMemberMap, len(ids)+1),
		}
		if !isFull {
			// Those who may write in a channel, which MAX may have left out of the members
			ids = append(ids, chat.AdminIDs()...)
		}
		ids = append(ids, mc.selfID)
		for _, id := range ids {
			member := bridgev2.ChatMember{
				EventSender: mc.makeSender(id),
				Membership:  event.MembershipJoin,
			}
			if int64(chat.Owner) == id {
				member.PowerLevel = ptr(95)
			} else if chat.IsAdmin(id) {
				member.PowerLevel = ptr(50)
			}
			members.MemberMap.Set(member)
		}
		if chat.Type == maxclient.ChatTypeChannel {
			// Only admins can post in channels, and the channel itself (see messageSender).
			members.PowerLevels = &bridgev2.PowerLevelOverrides{EventsDefault: ptr(50)}
			members.MemberMap.Set(bridgev2.ChatMember{
				EventSender: bridgev2.EventSender{Sender: makeChatUserID(int64(chat.ID))},
				Membership:  event.MembershipJoin,
				PowerLevel:  ptr(50),
				UserInfo:    mc.chatToUserInfo(chat),
			})
		}
		info.Members = members
	}
	chatType := chat.Type
	info.ExtraUpdates = func(ctx context.Context, portal *bridgev2.Portal) bool {
		meta := portal.Metadata.(*PortalMetadata)
		if meta.ChatType == chatType {
			return false
		}
		meta.ChatType = chatType
		return true
	}
	return info
}

// chatToUserInfo returns the profile of a chat's ghost.
func (mc *MaxClient) chatToUserInfo(chat *maxclient.Chat) *bridgev2.UserInfo {
	return &bridgev2.UserInfo{
		Name:   ptr(mc.main.Config.FormatDisplayname(&maxclient.User{ID: chat.ID, Names: []maxclient.Name{{Name: chat.Title, FirstName: chat.Title}}})),
		Avatar: mc.makeAvatar(chat.IconURL(), ""),
		IsBot:  ptr(false),
	}
}

func (mc *MaxClient) userToInfo(user *maxclient.User) *bridgev2.UserInfo {
	info := &bridgev2.UserInfo{
		Name:  ptr(mc.main.Config.FormatDisplayname(user)),
		IsBot: ptr(user.IsBot()),
	}
	if phone := user.PhoneString(); phone != "" {
		info.Identifiers = []string{"tel:" + phone}
	}
	avatarID := ""
	if user.PhotoID != 0 {
		avatarID = user.PhotoID.String()
	}
	info.Avatar = mc.makeAvatar(user.AvatarURL(), avatarID)
	return info
}

// makeAvatar creates an avatar that is downloaded lazily when it changes.
func (mc *MaxClient) makeAvatar(avatarURL, avatarID string) *bridgev2.Avatar {
	if avatarURL == "" {
		return &bridgev2.Avatar{Remove: true}
	}
	if avatarID == "" {
		// Signed URLs change their query string, so use the path as the ID.
		avatarID = avatarURL
		if parsed, err := url.Parse(avatarURL); err == nil {
			avatarID = parsed.Host + parsed.Path
			if id := parsed.Query().Get("id"); id != "" {
				avatarID += "?id=" + id
			}
		}
	}
	return &bridgev2.Avatar{
		ID: networkid.AvatarID(avatarID),
		Get: func(ctx context.Context) ([]byte, error) {
			cli, err := mc.requireClient()
			if err != nil {
				return nil, err
			}
			data, _, err := cli.Download(ctx, avatarURL, 10*1024*1024)
			return data, err
		},
	}
}

func (mc *MaxClient) userDisplayName(ctx context.Context, userID int64) string {
	if user, err := mc.getUser(ctx, userID); err == nil {
		if name := user.FullName(); name != "" {
			return name
		}
	}
	return strconv.FormatInt(userID, 10)
}
