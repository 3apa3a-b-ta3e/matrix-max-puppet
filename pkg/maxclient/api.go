// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package maxclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DialogID returns the chat ID of the dialog (DM) between two users.
func DialogID(a, b int64) int64 {
	return a ^ b
}

var cidLock sync.Mutex
var lastCid int64

// NextCid returns a unique client message ID (millisecond timestamp, strictly increasing).
func NextCid() int64 {
	cidLock.Lock()
	defer cidLock.Unlock()
	now := time.Now().UnixMilli()
	if now <= lastCid {
		now = lastCid + 1
	}
	lastCid = now
	return now
}

// SendAttach is an attachment reference in an outgoing message.
type SendAttach map[string]any

func PhotoAttach(photoToken string) SendAttach {
	return SendAttach{"_type": AttachPhoto, "photoToken": photoToken}
}

func FileAttach(fileID Int) SendAttach {
	return SendAttach{"_type": AttachFile, "fileId": fileID}
}

func VideoAttach(videoID Int, token string) SendAttach {
	return SendAttach{"_type": AttachVideo, "videoId": videoID, "token": token}
}

// VoiceAttach is a voice message. wave is how loud it is over its length, in 80 bytes.
func VoiceAttach(voiceID Int, token string, duration time.Duration, wave []byte) SendAttach {
	attach := SendAttach{"_type": AttachAudio, "duration": duration.Milliseconds(), "wave": wave}
	if token != "" {
		attach["token"] = token
	} else {
		attach["audioId"] = voiceID
	}
	return attach
}

// SendMessageParams are the parameters for SendMessage.
type SendMessageParams struct {
	ChatID   int64
	Text     string
	Elements []Element
	Attaches []SendAttach
	ReplyTo  int64
	Cid      int64
	Notify   bool
}

// SendMessage sends a message and returns the message as stored by the server.
func (c *Client) SendMessage(ctx context.Context, params SendMessageParams) (*Message, error) {
	if params.Cid == 0 {
		params.Cid = NextCid()
	}
	elements := params.Elements
	if elements == nil {
		elements = []Element{}
	}
	attaches := make([]any, len(params.Attaches))
	for i, attach := range params.Attaches {
		attaches[i] = map[string]any(attach)
	}
	msg := map[string]any{
		"text":     params.Text,
		"cid":      params.Cid,
		"elements": elements,
		"attaches": attaches,
	}
	if params.ReplyTo != 0 {
		msg["link"] = map[string]any{"type": LinkTypeReply, "messageId": params.ReplyTo}
	}
	payload := map[string]any{
		"chatId":  params.ChatID,
		"message": msg,
		"notify":  params.Notify,
	}
	var resp *Frame
	var err error
	// Uploaded files may need a moment to be processed before they can be sent.
	for attempt := 0; attempt < 10; attempt++ {
		resp, err = c.RequestRaw(ctx, OpMsgSend, payload) // a voice message has bytes
		var apiErr *Error
		if errors.As(err, &apiErr) && apiErr.Code == "attachment.not.ready" {
			select {
			case <-time.After(time.Duration(attempt+1) * time.Second):
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		break
	}
	if err != nil {
		return nil, err
	}
	sent, err := ParseMessageEvent(resp.Payload)
	if err != nil {
		return nil, fmt.Errorf("failed to parse send response: %w", err)
	}
	if sent.ChatID == 0 {
		sent.ChatID = Int(params.ChatID)
	}
	return sent, nil
}

// EditMessage edits the text of a message. hasMedia has to be true if the message has media, which then
// isn't mentioned in the request: it isn't known whether MAX takes an empty list for "no change" or for
// "remove all".
func (c *Client) EditMessage(ctx context.Context, chatID, messageID int64, text string, elements []Element, hasMedia bool) (*Message, error) {
	if elements == nil {
		elements = []Element{}
	}
	payload := map[string]any{
		"chatId":    chatID,
		"messageId": messageID,
		"text":      text,
		"elements":  elements,
	}
	if !hasMedia {
		payload["attachments"] = []any{}
	}
	resp, err := c.Request(ctx, OpMsgEdit, payload)
	if err != nil {
		return nil, err
	}
	msg, _ := ParseMessageEvent(resp.Payload)
	return msg, nil
}

// DeleteMessages deletes messages. If forMe is false, they're deleted for everyone.
func (c *Client) DeleteMessages(ctx context.Context, chatID int64, messageIDs []int64, forMe bool) error {
	_, err := c.Request(ctx, OpMsgDelete, map[string]any{
		"chatId":     chatID,
		"messageIds": messageIDs,
		"forMe":      forMe,
	})
	return err
}

// AddReaction sets the user's reaction on a message. MAX allows one reaction per user.
func (c *Client) AddReaction(ctx context.Context, chatID, messageID int64, emoji string) error {
	_, err := c.Request(ctx, OpMsgReaction, map[string]any{
		"chatId":    chatID,
		"messageId": messageID,
		"reaction": map[string]any{
			"reactionType": "EMOJI",
			"id":           emoji,
		},
	})
	return err
}

// RemoveReaction removes the user's reaction from a message.
func (c *Client) RemoveReaction(ctx context.Context, chatID, messageID int64) error {
	_, err := c.Request(ctx, OpMsgCancelReaction, map[string]any{
		"chatId":    chatID,
		"messageId": messageID,
	})
	return err
}

// GetReactions returns the individual reactions on a message (up to limit).
func (c *Client) GetReactions(ctx context.Context, chatID, messageID int64, limit int) ([]UserReaction, *ReactionInfo, error) {
	if limit <= 0 {
		limit = 100
	}
	var resp struct {
		Reactions    []UserReaction `json:"reactions"`
		ReactionInfo *ReactionInfo  `json:"reactionInfo"`
	}
	err := c.RequestInto(ctx, OpMsgGetDetailedReactions, map[string]any{
		"chatId":    chatID,
		"messageId": messageID,
		"count":     limit,
	}, &resp)
	if err != nil {
		return nil, nil, err
	}
	return resp.Reactions, resp.ReactionInfo, nil
}

// GetReactionCounters returns the reaction counters of a message (MSG_GET_REACTIONS).
// The response is {messagesReactions: {"<messageId>": {counters, totalCount, yourReaction}}}.
// Note that the server wants messageIds as a list; a bare messageId may drop the connection.
func (c *Client) GetReactionCounters(ctx context.Context, chatID, messageID int64) (*ReactionInfo, error) {
	var resp struct {
		MessagesReactions map[string]*ReactionInfo `json:"messagesReactions"`
	}
	err := c.RequestInto(ctx, OpMsgGetReactions, map[string]any{
		"chatId":     chatID,
		"messageIds": []int64{messageID},
	}, &resp)
	if err != nil {
		return nil, err
	}
	if info := resp.MessagesReactions[strconv.FormatInt(messageID, 10)]; info != nil {
		return info, nil
	}
	for _, info := range resp.MessagesReactions {
		if info != nil {
			return info, nil
		}
	}
	return &ReactionInfo{}, nil
}

// SubscribeChat subscribes to (or unsubscribes from) live updates of a chat, as
// clients do when a chat is opened. Without a subscription MAX doesn't push
// reaction changes (NOTIF_MSG_REACTIONS_CHANGED) for the chat.
func (c *Client) SubscribeChat(ctx context.Context, chatID int64, subscribe bool) error {
	_, err := c.Request(ctx, OpChatSubscribe, map[string]any{
		"chatId":    chatID,
		"subscribe": subscribe,
	})
	return err
}

// MarkRead marks the chat as read up to the given message and time.
func (c *Client) MarkRead(ctx context.Context, chatID, messageID int64, mark time.Time) error {
	_, err := c.Request(ctx, OpChatMark, map[string]any{
		"type":      "READ_MESSAGE",
		"chatId":    chatID,
		"messageId": messageID,
		"mark":      mark.UnixMilli(),
	})
	return err
}

// SendTyping sends a typing notification.
func (c *Client) SendTyping(ctx context.Context, chatID int64) error {
	_, err := c.Request(ctx, OpMsgTyping, map[string]any{
		"chatId": chatID,
		"type":   "TEXT",
	})
	return err
}

// GetChats fetches chat info for the given chat IDs.
func (c *Client) GetChats(ctx context.Context, chatIDs ...int64) ([]*Chat, error) {
	var resp struct {
		Chats []*Chat `json:"chats"`
	}
	if err := c.RequestInto(ctx, OpChatInfo, map[string]any{"chatIds": chatIDs}, &resp); err != nil {
		return nil, err
	}
	return resp.Chats, nil
}

// GetChat fetches a single chat.
func (c *Client) GetChat(ctx context.Context, chatID int64) (*Chat, error) {
	chats, err := c.GetChats(ctx, chatID)
	if err != nil {
		return nil, err
	}
	for _, chat := range chats {
		if chat != nil && int64(chat.ID) == chatID {
			return chat, nil
		}
	}
	return nil, fmt.Errorf("chat %d not found", chatID)
}

// ListChats returns chats older than the given marker (unix ms; 0 means now).
func (c *Client) ListChats(ctx context.Context, marker int64) ([]*Chat, error) {
	if marker <= 0 {
		marker = time.Now().UnixMilli()
	}
	var resp struct {
		Chats []*Chat `json:"chats"`
	}
	if err := c.RequestInto(ctx, OpChatsList, map[string]any{"marker": marker}, &resp); err != nil {
		return nil, err
	}
	return resp.Chats, nil
}

// ChatUpdate is what to change about a group or channel: nil leaves it as it is.
type ChatUpdate struct {
	Title       *string `json:"theme,omitempty"`
	Description *string `json:"description,omitempty"`
	PhotoToken  *string `json:"photoToken,omitempty"`
}

// UpdateChat changes a group or channel, and returns it as it is then (nil if MAX doesn't send it).
func (c *Client) UpdateChat(ctx context.Context, chatID int64, update ChatUpdate) (*Chat, error) {
	return c.requestChat(ctx, OpChatUpdate, struct {
		ChatID int64 `json:"chatId"`
		ChatUpdate
	}{chatID, update})
}

// AddMembers adds users to a group or channel. They see what was written before.
func (c *Client) AddMembers(ctx context.Context, chatID int64, userIDs ...int64) (*Chat, error) {
	return c.requestChat(ctx, OpChatMembersUpdate, map[string]any{
		"chatId": chatID, "userIds": userIDs, "operation": "add", "showHistory": true})
}

// RemoveMembers removes users from a group or channel. What they wrote stays.
func (c *Client) RemoveMembers(ctx context.Context, chatID int64, userIDs ...int64) (*Chat, error) {
	return c.requestChat(ctx, OpChatMembersUpdate, map[string]any{
		"chatId": chatID, "userIds": userIDs, "operation": "remove", "cleanMsgPeriod": 0})
}

// LeaveChat leaves a group or channel.
func (c *Client) LeaveChat(ctx context.Context, chatID int64) error {
	_, err := c.Request(ctx, OpChatLeave, map[string]any{"chatId": chatID})
	return err
}

// CreateGroup makes a group with these users and yourself.
func (c *Client) CreateGroup(ctx context.Context, title string, userIDs []int64) (*Chat, error) {
	if userIDs == nil {
		userIDs = []int64{}
	}
	chat, err := c.requestChat(ctx, OpMsgSend, map[string]any{
		"message": map[string]any{
			"cid": NextCid(),
			"attaches": []SendAttach{{
				"_type": AttachControl, "event": "new", "chatType": ChatTypeChat, "title": title, "userIds": userIDs,
			}},
		},
		"notify": true,
	})
	if err == nil && chat == nil {
		err = errors.New("MAX's answer doesn't have the new group")
	}
	return chat, err
}

// requestChat makes a request that is answered with a chat.
func (c *Client) requestChat(ctx context.Context, opcode Opcode, payload any) (*Chat, error) {
	var resp struct {
		Chat *Chat `json:"chat"`
	}
	if err := c.RequestInto(ctx, opcode, payload, &resp); err != nil {
		return nil, err
	}
	if resp.Chat == nil || resp.Chat.ID == 0 {
		return nil, nil
	}
	return resp.Chat, nil
}

// GetContacts fetches user info for the given user IDs.
func (c *Client) GetContacts(ctx context.Context, userIDs ...int64) ([]*User, error) {
	var resp struct {
		Contacts []*User `json:"contacts"`
	}
	if err := c.RequestInto(ctx, OpContactInfo, map[string]any{"contactIds": userIDs}, &resp); err != nil {
		return nil, err
	}
	return resp.Contacts, nil
}

// GetContact fetches a single user.
func (c *Client) GetContact(ctx context.Context, userID int64) (*User, error) {
	users, err := c.GetContacts(ctx, userID)
	if err != nil {
		return nil, err
	}
	for _, user := range users {
		if user != nil && int64(user.ID) == userID {
			return user, nil
		}
	}
	return nil, fmt.Errorf("user %d not found", userID)
}

// GetChatMembers returns members of a chat, and the marker with which the next ones can be requested, 0 if
// there are no more. The first request has marker 0.
func (c *Client) GetChatMembers(ctx context.Context, chatID, marker int64, count int) (members []*User, next int64, err error) {
	var resp struct {
		Members []struct {
			Contact *User `json:"contact"`
		} `json:"members"`
		Marker Int `json:"marker"`
	}
	err = c.RequestInto(ctx, OpChatMembers, map[string]any{"type": "MEMBER", "chatId": chatID, "marker": marker, "count": count}, &resp)
	for _, member := range resp.Members {
		if member.Contact != nil && member.Contact.ID != 0 {
			members = append(members, member.Contact)
		}
	}
	return members, int64(resp.Marker), err
}

// GetContactByPhone looks up a user by phone number (E.164, e.g. +79990000000).
func (c *Client) GetContactByPhone(ctx context.Context, phone string) (*User, error) {
	var resp struct {
		Contact *User `json:"contact"`
	}
	if err := c.RequestInto(ctx, OpContactInfoByPhone, map[string]any{"phone": phone}, &resp); err != nil {
		return nil, err
	}
	if resp.Contact == nil {
		return nil, fmt.Errorf("no user found for phone number")
	}
	return resp.Contact, nil
}

// GetHistory fetches messages around the given timestamp (unix ms).
// backward is the number of messages before `from`, forward the number after.
func (c *Client) GetHistory(ctx context.Context, chatID, from int64, backward, forward int) ([]*Message, error) {
	var resp struct {
		Messages []*Message `json:"messages"`
	}
	err := c.RequestInto(ctx, OpChatHistory, map[string]any{
		"chatId":      chatID,
		"from":        from,
		"forward":     forward,
		"backward":    backward,
		"getMessages": true,
	}, &resp)
	if err != nil {
		return nil, err
	}
	for _, msg := range resp.Messages {
		if msg != nil && msg.ChatID == 0 {
			msg.ChatID = Int(chatID)
		}
	}
	msgs := slices.DeleteFunc(resp.Messages, func(m *Message) bool { return m == nil })
	slices.SortFunc(msgs, func(a, b *Message) int {
		if a.Time != b.Time {
			return int(a.Time - b.Time)
		}
		return int(a.ID - b.ID)
	})
	return msgs, nil
}

// GetMessages fetches specific messages by ID.
func (c *Client) GetMessages(ctx context.Context, chatID int64, messageIDs ...int64) ([]*Message, error) {
	var resp struct {
		Messages []*Message `json:"messages"`
	}
	err := c.RequestInto(ctx, OpMsgGet, map[string]any{
		"chatId":     chatID,
		"messageIds": messageIDs,
	}, &resp)
	if err != nil {
		return nil, err
	}
	return resp.Messages, nil
}

// SendVote answers a poll. Without answers, the vote is taken back.
func (c *Client) SendVote(ctx context.Context, chatID, messageID, pollID int64, answerIDs []int64) (*PollState, error) {
	if answerIDs == nil {
		answerIDs = []int64{}
	}
	var resp struct {
		State *PollState `json:"state"`
	}
	err := c.RequestInto(ctx, OpSendVote, map[string]any{
		"chatId":     chatID,
		"messageId":  messageID,
		"pollId":     pollID,
		"answersIds": answerIDs,
	}, &resp)
	return resp.State, err
}

// GetFileURL returns the download URL of a file attachment.
func (c *Client) GetFileURL(ctx context.Context, chatID, messageID, fileID int64) (string, error) {
	var resp struct {
		URL    string `json:"url"`
		Unsafe bool   `json:"unsafe"`
	}
	err := c.RequestInto(ctx, OpFileDownload, map[string]any{
		"chatId":    chatID,
		"messageId": messageID,
		"fileId":    fileID,
	}, &resp)
	if err != nil {
		return "", err
	}
	if resp.URL == "" {
		return "", fmt.Errorf("server didn't return a file URL")
	}
	return resp.URL, nil
}

// GetVideoURL returns the best available download URL of a video attachment.
func (c *Client) GetVideoURL(ctx context.Context, chatID, messageID, videoID int64) (string, error) {
	resp, err := c.Request(ctx, OpVideoPlay, map[string]any{
		"chatId":    chatID,
		"messageId": messageID,
		"videoId":   videoID,
	})
	if err != nil {
		return "", err
	}
	var urls map[string]json.RawMessage
	if err = json.Unmarshal(resp.Payload, &urls); err != nil {
		return "", err
	}
	// The response contains keys like MP4_1080, MP4_720, ... pointing to URLs.
	bestKey, bestURL := "", ""
	for key, raw := range urls {
		var u string
		if json.Unmarshal(raw, &u) != nil || !strings.HasPrefix(u, "http") {
			continue
		}
		if key == "EXTERNAL" {
			continue
		}
		if bestURL == "" || videoQuality(key) > videoQuality(bestKey) {
			bestKey, bestURL = key, u
		}
	}
	if bestURL == "" {
		return "", fmt.Errorf("server didn't return a video URL")
	}
	return bestURL, nil
}

func videoQuality(key string) int {
	var q int
	_, _ = fmt.Sscanf(strings.TrimPrefix(strings.ToUpper(key), "MP4_"), "%d", &q)
	if key == "url" {
		return 1
	}
	return q
}
