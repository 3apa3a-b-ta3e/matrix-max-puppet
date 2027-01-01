// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/event"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// What is changed about a group or channel in Matrix: its name, topic, picture and members. Whether the user
// may do that is up to MAX.

var (
	_ bridgev2.RoomNameHandlingNetworkAPI   = (*MaxClient)(nil)
	_ bridgev2.RoomTopicHandlingNetworkAPI  = (*MaxClient)(nil)
	_ bridgev2.RoomAvatarHandlingNetworkAPI = (*MaxClient)(nil)
	_ bridgev2.MembershipHandlingNetworkAPI = (*MaxClient)(nil)
	_ bridgev2.GroupCreatingNetworkAPI      = (*MaxClient)(nil)
)

// refused is an error that the user should read as it is.
func refused(format string, args ...any) error {
	return bridgev2.WrapErrorInStatus(fmt.Errorf(format, args...)).
		WithErrorAsMessage().WithIsCertain(true).WithSendNotice(true).WithErrorReason(event.MessageStatusUnsupported)
}

// groupOf returns the chat ID of a portal that is a group or channel.
func groupOf(portal *bridgev2.Portal) (int64, error) {
	if isDialog(portal) {
		return 0, refused("this is a chat with one person in MAX: it has no name, topic, picture or members of its own")
	}
	return parsePortalID(portal.ID)
}

func isDialog(portal *bridgev2.Portal) bool {
	return portal.RoomType == database.RoomTypeDM || portal.Metadata.(*PortalMetadata).ChatType == maxclient.ChatTypeDialog
}

// noteChanged keeps a chat that MAX has sent as the answer to a change. One without members is left out, as
// the room's members would be removed: MAX sends the whole chat later.
func (mc *MaxClient) noteChanged(chat *maxclient.Chat) {
	if chat != nil && len(chat.Participants) > 0 {
		mc.cacheChat(chat)
	}
}

func (mc *MaxClient) updateChat(ctx context.Context, portal *bridgev2.Portal, update maxclient.ChatUpdate) (*maxclient.Chat, error) {
	chatID, err := groupOf(portal)
	if err != nil {
		return nil, err
	}
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	chat, err := cli.UpdateChat(ctx, chatID, update)
	if err != nil {
		return nil, err
	}
	mc.noteChanged(chat)
	return chat, nil
}

func (mc *MaxClient) HandleMatrixRoomName(ctx context.Context, msg *bridgev2.MatrixRoomName) (bool, error) {
	name := strings.TrimSpace(msg.Content.Name)
	if name == "" {
		return false, refused("a chat in MAX needs a name")
	}
	if _, err := mc.updateChat(ctx, msg.Portal, maxclient.ChatUpdate{Title: &name}); err != nil {
		return false, err
	}
	msg.Portal.Name, msg.Portal.NameSet = msg.Content.Name, true
	return true, nil
}

func (mc *MaxClient) HandleMatrixRoomTopic(ctx context.Context, msg *bridgev2.MatrixRoomTopic) (bool, error) {
	if _, err := mc.updateChat(ctx, msg.Portal, maxclient.ChatUpdate{Description: &msg.Content.Topic}); err != nil {
		return false, err
	}
	msg.Portal.Topic, msg.Portal.TopicSet = msg.Content.Topic, true
	return true, nil
}

func (mc *MaxClient) HandleMatrixRoomAvatar(ctx context.Context, msg *bridgev2.MatrixRoomAvatar) (bool, error) {
	if msg.Content.URL == "" {
		return false, refused("the bridge can't remove a chat's picture in MAX, only replace it")
	}
	if _, err := groupOf(msg.Portal); err != nil {
		return false, err
	}
	token, hash, err := mc.uploadAvatar(ctx, msg.Content)
	if err != nil {
		return false, err
	}
	chat, err := mc.updateChat(ctx, msg.Portal, maxclient.ChatUpdate{PhotoToken: &token})
	if err != nil {
		return false, err
	}
	if chat != nil && chat.IconURL() != "" {
		msg.Portal.AvatarID = mc.makeAvatar(chat.IconURL(), "").ID
	}
	msg.Portal.AvatarMXC, msg.Portal.AvatarHash, msg.Portal.AvatarSet = msg.Content.URL, hash, true
	return true, nil
}

func (mc *MaxClient) uploadAvatar(ctx context.Context, content *event.RoomAvatarEventContent) (token string, hash [32]byte, err error) {
	cli, err := mc.requireClient()
	if err != nil {
		return "", hash, err
	}
	release, err := mc.main.fromMatrix.acquire(ctx)
	if err != nil {
		return "", hash, err
	}
	defer release()
	err = mc.main.Bridge.Bot.DownloadMediaToFile(ctx, content.URL, nil, false, func(file *os.File) error {
		data, err := io.ReadAll(io.NewSectionReader(file, 0, maxAvatarSize+1))
		if err != nil {
			return err
		} else if len(data) > maxAvatarSize {
			return fmt.Errorf("%w: pictures of chats may have %d bytes", bridgev2.ErrMediaTooLarge, maxAvatarSize)
		}
		mimeType := http.DetectContentType(data)
		if !strings.HasPrefix(mimeType, "image/") {
			return bridgev2.ErrUnsupportedMediaType
		}
		hash = sha256.Sum256(data)
		token, err = cli.UploadPhoto(ctx, bytes.NewReader(data), int64(len(data)), "avatar", mimeType)
		return err
	})
	var uploadErr bridgev2.CallbackError
	if errors.As(err, &uploadErr) {
		err = uploadErr.Wrapped
	}
	return token, hash, err
}

// HandleMatrixMembership adds people to a group or removes them, and leaves it if bridge_matrix_leave is set.
func (mc *MaxClient) HandleMatrixMembership(ctx context.Context, msg *bridgev2.MatrixMembershipChange) (*bridgev2.MatrixMembershipResult, error) {
	add := msg.Type == bridgev2.Invite || msg.Type == bridgev2.AcceptKnock
	remove := slices.Contains([]bridgev2.MembershipChangeType{bridgev2.Kick, bridgev2.RevokeInvite, bridgev2.BanJoined, bridgev2.BanInvited}, msg.Type)
	leave := msg.Type == bridgev2.Leave
	if !add && !remove && !leave {
		return nil, nil
	}
	var userID int64
	var err error
	switch target := msg.Target.(type) {
	case *bridgev2.Ghost:
		if userID, err = parseUserID(target.ID); err != nil {
			return nil, refused("this isn't a person in MAX")
		}
	case *bridgev2.UserLogin:
		if userID, err = parseUserID(target.Client.(*MaxClient).GetUserID()); err != nil {
			return nil, err
		}
	default:
		return nil, nil // someone who is only in Matrix
	}
	if leave && (isDialog(msg.Portal) || userID != mc.selfID) {
		return nil, nil
	}
	chatID, err := groupOf(msg.Portal)
	if err != nil {
		return nil, err
	}
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	if leave {
		return nil, cli.LeaveChat(ctx, chatID)
	}
	// The members of a large group are kept for a while (chatMembers)
	defer mc.memberLists.remove(chatID)
	var chat *maxclient.Chat
	if add {
		chat, err = cli.AddMembers(ctx, chatID, userID)
	} else {
		chat, err = cli.RemoveMembers(ctx, chatID, userID)
	}
	if err != nil {
		return nil, err
	}
	mc.noteChanged(chat)
	if add && !isIn(chat, userID) {
		return nil, refused("MAX didn't add them: their settings may not allow it")
	}
	return nil, nil
}

// isIn returns false if the user is certainly not in the chat.
func isIn(chat *maxclient.Chat, userID int64) bool {
	if chat == nil {
		return true
	}
	ids := chat.ParticipantIDs()
	return len(ids) == 0 || len(ids) < chat.ParticipantsCount || slices.Contains(ids, userID)
}

// maxAvatarSize is how large the picture of a chat may be.
const maxAvatarSize = 10 * 1024 * 1024

// groupType is what bridgev2 calls the only kind of chat that can be made from Matrix.
const groupType = "group"

// CreateGroup makes a new group in MAX.
func (mc *MaxClient) CreateGroup(ctx context.Context, params *bridgev2.GroupCreateParams) (*bridgev2.CreateChatResponse, error) {
	cli, err := mc.requireClient()
	if err != nil {
		return nil, err
	}
	if params.Name == nil || strings.TrimSpace(params.Name.Name) == "" {
		return nil, errors.New("a group in MAX needs a name")
	}
	var userIDs []int64
	for _, participant := range params.Participants {
		userID, err := parseUserID(participant)
		if err != nil {
			return nil, fmt.Errorf("%s isn't a person in MAX", participant)
		}
		userIDs = append(userIDs, userID)
	}
	chat, err := cli.CreateGroup(ctx, strings.TrimSpace(params.Name.Name), userIDs)
	if err != nil {
		return nil, err
	}
	log := zerolog.Ctx(ctx).With().Int64("chat_id", int64(chat.ID)).Logger()
	mc.noteChanged(chat)
	portalKey := mc.makePortalKey(int64(chat.ID), chat.Type)
	resp := &bridgev2.CreateChatResponse{PortalKey: portalKey}
	// What can't be given when it's made. The group is there all the same if this fails
	details := maxclient.ChatUpdate{}
	if params.Topic != nil && params.Topic.Topic != "" {
		details.Description = &params.Topic.Topic
	}
	if params.Avatar != nil && params.Avatar.URL != "" {
		if token, _, err := mc.uploadAvatar(ctx, params.Avatar); err != nil {
			log.Warn().Err(err).Msg("Failed to copy the picture of a new group")
		} else {
			details.PhotoToken = &token
		}
	}
	if details != (maxclient.ChatUpdate{}) {
		if changed, err := cli.UpdateChat(ctx, int64(chat.ID), details); err != nil {
			log.Warn().Err(err).Msg("Failed to set the topic or picture of a new group")
		} else if changed != nil {
			chat = changed
			mc.noteChanged(chat)
		}
	}
	if len(chat.Participants) == 0 {
		if whole, err := cli.GetChat(ctx, int64(chat.ID)); err != nil {
			log.Warn().Err(err).Msg("Failed to get the members of a new group")
		} else {
			chat = whole
			mc.noteChanged(chat)
		}
	}
	resp.PortalInfo = mc.chatToInfo(ctx, chat)
	for _, participant := range params.Participants {
		if userID, _ := parseUserID(participant); !isIn(chat, userID) {
			if resp.FailedParticipants == nil {
				resp.FailedParticipants = make(map[networkid.UserID]*bridgev2.CreateChatFailedParticipant)
			}
			resp.FailedParticipants[participant] = &bridgev2.CreateChatFailedParticipant{Reason: "MAX didn't add them: their settings may not allow it"}
		}
	}
	if params.RoomID == "" {
		return resp, nil // bridgev2 makes the room
	}
	if resp.Portal, err = mc.main.Bridge.GetPortalByKey(ctx, portalKey); err != nil {
		return nil, err
	}
	update := bridgev2.UpdateMatrixRoomIDParams{
		SyncDBMetadata: func() {
			resp.Portal.Name, resp.Portal.NameSet = params.Name.Name, true
		},
		FailIfMXIDSet:  true,
		ChatInfo:       resp.PortalInfo,
		ChatInfoSource: mc.userLogin,
	}
	err = resp.Portal.UpdateMatrixRoomID(ctx, params.RoomID, update)
	if errors.Is(err, bridgev2.ErrRoomAlreadyExists) {
		// MAX has also told the bridge of the new group, and a room was made for it
		var made *database.Portal
		if made, err = mc.main.Bridge.DB.Portal.GetByKey(ctx, portalKey); err == nil {
			update.FailIfMXIDSet = false
			err = resp.Portal.UpdateMatrixRoomID(ctx, params.RoomID, update)
		}
		if err == nil && made != nil && made.MXID != "" && made.MXID != params.RoomID {
			if err := mc.main.Bridge.Bot.DeleteRoom(ctx, made.MXID, true); err != nil {
				log.Warn().Err(err).Stringer("room_id", made.MXID).Msg("Failed to delete the second room of a new group")
			}
		}
	}
	if err != nil {
		return nil, fmt.Errorf("the group was made in MAX, but this room can't be used for it: %w", err)
	}
	return resp, nil
}
