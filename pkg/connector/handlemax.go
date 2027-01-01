// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/database"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// eventLoop takes server events from the connection, outside of its read loop. The events of each
// chat are then handled in order.
func (mc *MaxClient) eventLoop(ctx context.Context, events <-chan *maxclient.Frame, queues *chatQueues) {
	for {
		select {
		case <-ctx.Done():
			return
		case frame := <-events:
			mc.handleFrame(ctx, frame, queues)
		}
	}
}

func (mc *MaxClient) handleFrame(ctx context.Context, frame *maxclient.Frame, queues *chatQueues) {
	logPanic := func() {
		if r := recover(); r != nil {
			mc.log.Error().Any("panic", r).Int("opcode", int(frame.Opcode)).Msg("Panic while handling MAX event")
		}
	}
	defer logPanic()
	log := mc.log.With().Int("opcode", int(frame.Opcode)).Logger()
	ctx = log.WithContext(ctx)
	inChat := func(chatID maxclient.Int, do func(ctx context.Context)) {
		queues.add(int64(chatID), func(ctx context.Context) {
			defer logPanic()
			do(log.WithContext(ctx))
		})
	}
	var err error
	switch frame.Opcode {
	case maxclient.OpNotifMessage, maxclient.OpMsgEdit:
		var msg *maxclient.Message
		msg, err = maxclient.ParseMessageEvent(frame.Payload)
		if err == nil && msg != nil {
			inChat(msg.ChatID, func(ctx context.Context) { mc.handleMessage(ctx, msg) })
		}
	case maxclient.OpNotifMsgDelete:
		var evt maxclient.MessageDeleteEvent
		if err = json.Unmarshal(frame.Payload, &evt); err == nil {
			inChat(evt.ChatID, func(ctx context.Context) { mc.handleDelete(ctx, &evt) })
		}
	case maxclient.OpNotifTyping:
		var evt maxclient.TypingEvent
		if err = json.Unmarshal(frame.Payload, &evt); err == nil {
			inChat(evt.ChatID, func(ctx context.Context) { mc.handleTyping(ctx, &evt) })
		}
	case maxclient.OpNotifMark:
		var evt maxclient.MarkEvent
		if err = json.Unmarshal(frame.Payload, &evt); err == nil {
			inChat(evt.ChatID, func(ctx context.Context) { mc.handleMark(ctx, &evt) })
		}
	case maxclient.OpNotifReactionsChanged, maxclient.OpNotifYouReacted:
		var evt maxclient.ReactionEvent
		if err = json.Unmarshal(frame.Payload, &evt); err == nil {
			mc.handleReaction(ctx, &evt, frame.Opcode == maxclient.OpNotifYouReacted, queues)
		}
	case maxclient.OpNotifChat:
		var evt maxclient.ChatEvent
		if err = json.Unmarshal(frame.Payload, &evt); err == nil && evt.Chat != nil {
			inChat(evt.Chat.ID, func(ctx context.Context) { mc.handleChatUpdate(ctx, evt.Chat, queues) })
		}
	case maxclient.OpNotifContact:
		var evt maxclient.ContactEvent
		if err = json.Unmarshal(frame.Payload, &evt); err == nil && evt.Contact != nil {
			inChat(0, func(ctx context.Context) { mc.handleContactUpdate(ctx, evt.Contact) })
		}
	case maxclient.OpNotifProfile:
		inChat(0, func(ctx context.Context) { mc.handleOwnProfile(ctx) })
	case maxclient.OpNotifAttach, maxclient.OpNotifPresence, maxclient.OpNotifConfig:
		// Upload notifications are handled inside maxclient, presence is not bridged.
	default:
		// What the bridge doesn't know can be added once someone has seen what it looks like
		shape := maxclient.Shape(frame.Payload)
		if _, known := unknownEvents.LoadOrStore(fmt.Sprint(frame.Opcode, shape), true); !known {
			log.Info().Str("shape", shape).Msg("Event that the bridge doesn't know")
		}
	}
	if err != nil {
		// Without the payload: it may contain messages and phone numbers
		log.Warn().Err(err).Int("payload_size", len(frame.Payload)).Msg("Failed to parse MAX event")
	}
}

// unknownEvents are the kinds of events that are in the log already.
var unknownEvents sync.Map

// handleOwnProfile is called when the user has changed their own profile.
func (mc *MaxClient) handleOwnProfile(ctx context.Context) {
	cli, err := mc.requireClient()
	if err != nil {
		return
	}
	self, err := cli.GetContact(ctx, mc.selfID)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to get the changed profile")
		return
	}
	mc.handleContactUpdate(ctx, self)
}

// portalKeyFor returns the portal key of the given chat and the chat, which is fetched if it's not cached.
func (mc *MaxClient) portalKeyFor(ctx context.Context, chatID int64) (networkid.PortalKey, *maxclient.Chat, bool) {
	chat, err := mc.getChat(ctx, chatID)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Int64("chat_id", chatID).Msg("Failed to get chat info")
		return networkid.PortalKey{}, nil, false
	}
	return mc.makePortalKey(chatID, chat.Type), chat, true
}

func (mc *MaxClient) handleMessage(ctx context.Context, msg *maxclient.Message) {
	if msg == nil || msg.ChatID == 0 || msg.ID == 0 {
		return
	}
	chatID := int64(msg.ChatID)
	portalKey, chat, ok := mc.portalKeyFor(ctx, chatID)
	if !ok {
		return
	}
	if chat.Type == maxclient.ChatTypeChannel && !mc.main.Config.BridgeChannels {
		return
	}
	sender := mc.messageSender(msg, chat)
	// A channel post without a sender may be the user's own too
	maybeOwn := sender.IsFromMe || msg.Sender == 0
	meta := simplevent.EventMeta{
		PortalKey:    portalKey,
		Sender:       sender,
		CreatePortal: true,
		Timestamp:    time.UnixMilli(int64(msg.Time)),
		LogContext: func(c zerolog.Context) zerolog.Context {
			return c.Int64("chat_id", chatID).Int64("message_id", int64(msg.ID)).Str("sender_id", string(sender.Sender))
		},
	}
	msgID := makeMessageID(chatID, int64(msg.ID))
	switch msg.Status {
	case maxclient.MessageStatusRemoved:
		meta.Type = bridgev2.RemoteEventMessageRemove
		meta.CreatePortal = false
		mc.userLogin.QueueRemoteEvent(&simplevent.MessageRemove{
			EventMeta:     meta,
			TargetMessage: msgID,
		})
	case maxclient.MessageStatusEdited:
		if maybeOwn && mc.ownEdits.isEcho(msgID, msg.Text) {
			return
		}
		meta.Type = bridgev2.RemoteEventEdit
		meta.CreatePortal = false
		mc.userLogin.QueueRemoteEvent(&simplevent.Message[*maxclient.Message]{
			EventMeta:       meta,
			Data:            msg,
			ID:              msgID,
			TargetMessage:   msgID,
			ConvertEditFunc: mc.convertEdit,
		})
	default:
		meta.Type = bridgev2.RemoteEventMessage
		evt := &simplevent.Message[*maxclient.Message]{
			EventMeta: meta,
			Data:      msg,
			ID:        msgID,
			ConvertMessageFunc: func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, data *maxclient.Message) (*bridgev2.ConvertedMessage, error) {
				mc.noteMissed(ctx, portal, chatID)
				return mc.convertMessage(ctx, portal, intent, data)
			},
			HandleExistingFunc: func(ctx context.Context, portal *bridgev2.Portal, intent bridgev2.MatrixAPI, existing []*database.Message, data *maxclient.Message) (bridgev2.UpsertResult, error) {
				// The message was already bridged (e.g. the echo of a message sent from Matrix).
				return bridgev2.UpsertResult{}, nil
			},
		}
		if maybeOwn && msg.Cid != 0 {
			evt.TransactionID = networkid.TransactionID(strconv.FormatInt(int64(msg.Cid), 10))
		}
		mc.queueCatchUp(ctx, portalKey, chatID, meta.Timestamp)
		mc.userLogin.QueueRemoteEvent(evt)
		mc.ensureSubscribed(ctx, chatID)
		if hasControlAttach(msg) {
			// Membership, title or avatar changed: resync the chat info.
			go mc.resyncChat(ctx, chatID)
		}
	}
}

func hasControlAttach(msg *maxclient.Message) bool {
	for _, att := range msg.Attaches {
		if att.Type == maxclient.AttachControl {
			return true
		}
	}
	return false
}

func (mc *MaxClient) resyncChat(ctx context.Context, chatID int64) {
	cli, err := mc.requireClient()
	if err != nil {
		return
	}
	chat, err := cli.GetChat(ctx, chatID)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Int64("chat_id", chatID).Msg("Failed to resync chat")
		return
	}
	mc.cacheChat(chat)
	mc.queueChatResync(chat, false)
}

func (mc *MaxClient) handleDelete(ctx context.Context, evt *maxclient.MessageDeleteEvent) {
	portalKey, _, ok := mc.portalKeyFor(ctx, int64(evt.ChatID))
	if !ok {
		return
	}
	for _, id := range evt.MessageIDs {
		mc.userLogin.QueueRemoteEvent(&simplevent.MessageRemove{
			EventMeta: simplevent.EventMeta{
				Type:      bridgev2.RemoteEventMessageRemove,
				PortalKey: portalKey,
				// The deleter isn't included in the event. With an empty sender, bridgev2
				// redacts the message as its original author.
			},
			TargetMessage: makeMessageID(int64(evt.ChatID), int64(id)),
		})
	}
}

func (mc *MaxClient) handleTyping(ctx context.Context, evt *maxclient.TypingEvent) {
	if int64(evt.UserID) == mc.selfID {
		return
	}
	portalKey, _, ok := mc.portalKeyFor(ctx, int64(evt.ChatID))
	if !ok {
		return
	}
	mc.userLogin.QueueRemoteEvent(&simplevent.Typing{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventTyping,
			PortalKey: portalKey,
			Sender:    mc.makeSender(int64(evt.UserID)),
		},
		Timeout: 6 * time.Second,
	})
}

func (mc *MaxClient) handleMark(ctx context.Context, evt *maxclient.MarkEvent) {
	userID := int64(evt.UserID)
	if userID == 0 {
		userID = mc.selfID
	}
	if evt.SetAsUnread && userID != mc.selfID || !evt.SetAsUnread && evt.Mark == 0 {
		return
	}
	portalKey, _, ok := mc.portalKeyFor(ctx, int64(evt.ChatID))
	if !ok {
		return
	}
	if userID == mc.selfID {
		mc.userLogin.QueueRemoteEvent(&simplevent.MarkUnread{
			EventMeta: simplevent.EventMeta{Type: bridgev2.RemoteEventMarkUnread, PortalKey: portalKey, Sender: mc.makeSender(userID)},
			Unread:    evt.SetAsUnread,
		})
	}
	if evt.SetAsUnread {
		return
	}
	mc.userLogin.QueueRemoteEvent(&simplevent.Receipt{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventReadReceipt,
			PortalKey: portalKey,
			Sender:    mc.makeSender(userID),
		},
		ReadUpTo: time.UnixMilli(int64(evt.Mark)),
	})
}

// reactionUpdate describes what is known about the reactions on a message.
type reactionUpdate struct {
	chatID, msgID int64
	// counters are the aggregate reaction counts, if countersKnown.
	counters      []maxclient.ReactionCounter
	countersKnown bool
	// ownReaction is our own reaction ("" for none), if ownKnown.
	ownReaction string
	ownKnown    bool
	source      string
}

// handleReaction handles NOTIF_MSG_REACTIONS_CHANGED and NOTIF_MSG_YOU_REACTED.
func (mc *MaxClient) handleReaction(ctx context.Context, evt *maxclient.ReactionEvent, isOwn bool, queues *chatQueues) {
	evt.Normalize()
	upd := &reactionUpdate{
		chatID:        int64(evt.ChatID),
		msgID:         int64(evt.MessageID),
		counters:      evt.Counters,
		countersKnown: true,
		source:        "reactions_changed",
	}
	if isOwn {
		upd.source = "you_reacted"
		if evt.ReactionInfo != nil {
			upd.ownReaction = evt.ReactionInfo.YourReaction
			upd.ownKnown = true
		}
	}
	mc.queueReactionSync(ctx, upd, queues)
}

// merge adds what a later update knows.
func (upd *reactionUpdate) merge(later *reactionUpdate) {
	upd.source = later.source
	if later.countersKnown {
		upd.counters, upd.countersKnown = later.counters, true
	}
	if later.ownKnown {
		upd.ownReaction, upd.ownKnown = later.ownReaction, true
	}
}

// queueReactionSync syncs the reactions on a message after a short while, once for all updates until
// then.
func (mc *MaxClient) queueReactionSync(ctx context.Context, upd *reactionUpdate, queues *chatQueues) {
	if upd.chatID == 0 || upd.msgID == 0 || !mc.reactions.add(upd) {
		return
	}
	log := zerolog.Ctx(ctx)
	time.AfterFunc(reactionDelay, func() {
		upd := mc.reactions.take(upd.chatID, upd.msgID)
		queues.add(upd.chatID, func(ctx context.Context) {
			defer func() {
				if r := recover(); r != nil {
					log.Error().Any("panic", r).Msg("Panic while syncing MAX reactions")
				}
			}()
			mc.syncReactions(log.WithContext(ctx), upd)
		})
	})
}

// syncReactions syncs the reactions on a message to Matrix. Pushes only carry
// counters (and our own reaction), so the per-user list is fetched.
func (mc *MaxClient) syncReactions(ctx context.Context, upd *reactionUpdate) {
	chatID, msgID := upd.chatID, upd.msgID
	chat, _ := mc.getChat(ctx, chatID)
	chatType := ""
	if chat != nil {
		chatType = chat.Type
	}
	if chatType == maxclient.ChatTypeChannel && !mc.main.Config.BridgeChannels {
		return
	}
	portalKey := mc.makePortalKey(chatID, chatType)
	log := zerolog.Ctx(ctx).With().
		Int64("chat_id", chatID).Int64("message_id", msgID).Str("source", upd.source).Logger()

	cli, err := mc.requireClient()
	if err != nil {
		log.Debug().Err(err).Msg("Not connected, can't sync MAX reactions")
		return
	}
	self := mc.makeSender(mc.selfID)
	data := &bridgev2.ReactionSyncData{
		Users:       make(map[networkid.UserID]*bridgev2.ReactionSyncUser),
		HasAllUsers: true,
	}
	addReaction := func(sender bridgev2.EventSender, emoji string) {
		data.Users[sender.Sender] = &bridgev2.ReactionSyncUser{
			Reactions:       []*bridgev2.BackfillReaction{{Sender: sender, Emoji: emoji}},
			HasAllReactions: true,
		}
	}

	// Preferred: the authoritative per-user list.
	reactions, _, listErr := cli.GetReactions(ctx, chatID, msgID, maxReactionFetch)
	if listErr == nil && len(reactions) == 0 && !upd.countersKnown {
		// Nothing listed and no counters: ask for the counters, to tell "no reactions"
		// from "the list isn't available here".
		info, cerr := cli.GetReactionCounters(ctx, chatID, msgID)
		if cerr != nil {
			log.Debug().Err(cerr).Msg("Failed to get MAX reaction counters")
			return
		}
		upd.counters, upd.countersKnown = info.Counters, true
		if info.YourReaction != "" && !upd.ownKnown {
			upd.ownReaction, upd.ownKnown = info.YourReaction, true
		}
	}
	isDialog := chat != nil && chatType == maxclient.ChatTypeDialog
	if len(reactions) == 0 && len(upd.counters) > 0 && isDialog && !upd.ownKnown {
		// Whose reactions these are can only be told if our own one is known
		info, cerr := cli.GetReactionCounters(ctx, chatID, msgID)
		if cerr != nil || len(info.Counters) == 0 {
			log.Debug().Err(cerr).Msg("Failed to get own MAX reaction, not syncing")
			return
		}
		upd.counters = info.Counters
		upd.ownReaction, upd.ownKnown = info.YourReaction, true
	}
	switch {
	case listErr == nil && len(reactions) > 0:
		for _, r := range reactions {
			addReaction(mc.makeSender(int64(r.UserID)), r.Reaction)
		}
		data.HasAllUsers = len(reactions) < maxReactionFetch
		log.Debug().Int("reactors", len(reactions)).Msg("Synced MAX reactions from detailed list")

	case upd.countersKnown && len(upd.counters) == 0:
		// Every reaction was removed: an empty authoritative sync clears them.
		log.Debug().Msg("All MAX reactions removed")

	case !upd.countersKnown:
		// The list request failed and nothing else is known.
		log.Debug().Err(listErr).Msg("Could not list MAX reactions")
		return

	case isDialog:
		// In a DM only two people can react, so counters can be attributed without
		// the per-user list.
		peer := mc.makeSender(mc.dialogPeer(chat))
		for _, c := range upd.counters {
			// A counter of 2 means both reacted with the same emoji.
			if c.Reaction != upd.ownReaction || c.Count > 1 {
				addReaction(peer, c.Reaction)
			}
		}
		log.Debug().Err(listErr).Msg("Inferred MAX reactions from DM counters")

	default:
		// Group chat without a usable per-user list: only our own reaction can be
		// attributed, leave the others untouched rather than wiping them.
		data.HasAllUsers = false
		log.Debug().Err(listErr).Msg("Could not list MAX reactors, syncing own reaction only")
	}

	// Our own reaction, when known, is authoritative regardless.
	if upd.ownKnown {
		own := &bridgev2.ReactionSyncUser{HasAllReactions: true}
		if upd.ownReaction != "" {
			own.Reactions = []*bridgev2.BackfillReaction{{Sender: self, Emoji: upd.ownReaction}}
		}
		data.Users[self.Sender] = own
	}

	mc.userLogin.QueueRemoteEvent(&simplevent.ReactionSync{
		EventMeta: simplevent.EventMeta{
			Type:      bridgev2.RemoteEventReactionSync,
			PortalKey: portalKey,
			LogContext: func(c zerolog.Context) zerolog.Context {
				return c.Int64("chat_id", chatID).Int64("message_id", msgID)
			},
		},
		TargetMessage: makeMessageID(chatID, msgID),
		Reactions:     data,
	})
}

const maxReactionFetch = 100

func (mc *MaxClient) handleChatUpdate(ctx context.Context, chat *maxclient.Chat, queues *chatQueues) {
	prev := mc.chats.get(int64(chat.ID))
	existed := prev != nil
	mc.cacheChat(chat)
	if chat.Type == maxclient.ChatTypeChannel && !mc.main.Config.BridgeChannels {
		return
	}
	// Create a portal if this is a chat we were just added to.
	mc.queueChatResync(chat, !existed)
	mc.ensureSubscribed(ctx, int64(chat.ID))

	// MAX updates the chat's last reaction (and pushes the chat) when someone
	// reacts, even when it sends no reaction notification. The fields are sticky,
	// so only a change means a new reaction.
	if chat.LastReactedMessageID != 0 && chat.LastReaction != "" &&
		(prev == nil || prev.LastReactedMessageID != chat.LastReactedMessageID || prev.LastReaction != chat.LastReaction) {
		mc.queueReactionSync(ctx, &reactionUpdate{
			chatID: int64(chat.ID),
			msgID:  int64(chat.LastReactedMessageID),
			source: "chat_update",
		}, queues)
	}
}

func (mc *MaxClient) handleContactUpdate(ctx context.Context, user *maxclient.User) {
	mc.cacheUser(user)
	if int64(user.ID) == mc.selfID {
		mc.updateRemoteProfile(ctx, user)
	}
	ghost, err := mc.main.Bridge.GetExistingGhostByID(ctx, makeUserID(int64(user.ID)))
	if err != nil || ghost == nil {
		return
	}
	ghost.UpdateInfo(ctx, mc.userToInfo(user))
}
