// matrix-max-puppet - A Matrix-MAX puppeting bridge.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.

package connector

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/rs/zerolog"
	"maunium.net/go/mautrix/bridgev2"
	"maunium.net/go/mautrix/bridgev2/networkid"
	"maunium.net/go/mautrix/bridgev2/simplevent"
	"maunium.net/go/mautrix/event"

	"github.com/3apa3a-b-ta3e/matrix-max-puppet/pkg/maxclient"
)

// Catching up on the messages missed while the bridge was disconnected starts at the last bridged
// message. So once a newer one is bridged, those missed before it are never asked for. That's why
// each chat is caught up on before its first new message on a connection, whether that comes from MAX
// (queueCatchUp) or from Matrix (catchUpBeforeSending), and not only when the chats are synced: that
// takes a while, and doesn't include all chats.

type catchUpState int

const (
	catchUpNone catchUpState = iota
	catchUpQueued
	catchUpDone
)

// catchUps contains how far catching up on each chat is, for one connection.
type catchUps struct {
	lock  sync.Mutex
	chats map[int64]catchUpState
}

func newCatchUps() *catchUps {
	return &catchUps{chats: make(map[int64]catchUpState)}
}

func (c *catchUps) get(chatID int64) catchUpState {
	c.lock.Lock()
	defer c.lock.Unlock()
	return c.chats[chatID]
}

func (c *catchUps) set(chatID int64, state catchUpState) {
	c.lock.Lock()
	defer c.lock.Unlock()
	c.chats[chatID] = state
}

// newestMessageTime is given to FetchMessages with a resync: the time (unix ms) of the newest
// message the chat is known to have.
type newestMessageTime int64

// queueCatchUp is called before a new message is queued, and queues a resync if the chat hasn't been
// caught up on yet.
func (mc *MaxClient) queueCatchUp(ctx context.Context, portalKey networkid.PortalKey, chatID int64, msgTime time.Time) {
	catchUps := mc.catchUps.Load()
	if catchUps.get(chatID) != catchUpNone {
		return
	}
	// A new room gets the latest messages when it's created. This reads the database because the
	// portal's own fields must not be read while the room is being created.
	portal, err := mc.main.Bridge.DB.Portal.GetByKey(ctx, portalKey)
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Int64("chat_id", chatID).Msg("Failed to check whether the chat has a room")
	} else if portal == nil || portal.MXID == "" {
		return
	}
	catchUps.set(chatID, catchUpQueued)
	mc.userLogin.QueueRemoteEvent(&simplevent.ChatResync{
		EventMeta: simplevent.EventMeta{
			Type:         bridgev2.RemoteEventChatResync,
			PortalKey:    portalKey,
			CreatePortal: true,
			Timestamp:    msgTime,
			LogContext: func(c zerolog.Context) zerolog.Context {
				return c.Int64("chat_id", chatID).Str("reason", "catching up before a new message")
			},
		},
		LatestMessageTS:     msgTime,
		BundledBackfillData: newestMessageTime(msgTime.UnixMilli()),
	})
}

// catchUpBeforeSending is called before a message from Matrix is sent, and catches up on the chat
// right away if that hasn't been done yet: a resync that is only queued would come too late.
func (mc *MaxClient) catchUpBeforeSending(ctx context.Context, portal *bridgev2.Portal, chatID int64) {
	if !mc.main.Bridge.Config.Backfill.Enabled || mc.catchUps.Load().get(chatID) == catchUpDone {
		return
	}
	last, err := mc.main.Bridge.DB.Message.GetLastPartAtOrBeforeTime(ctx, portal.PortalKey, time.Now().Add(10*time.Second))
	if err != nil {
		zerolog.Ctx(ctx).Err(err).Msg("Failed to get the last bridged message to catch up before sending")
		return
	} else if last == nil {
		return
	}
	// This runs in the portal's event loop, like the resyncs. bridgev2 has no public function for it.
	//lint:ignore SA1019 see above
	portal.Internal().DoForwardBackfill(ctx, mc.userLogin, last, newestMessageTime(time.Now().UnixMilli()))
}

// noteMissed is called when a new message is bridged. If catching up on the chat has failed before,
// it's too late for that now, so the room is told.
func (mc *MaxClient) noteMissed(ctx context.Context, portal *bridgev2.Portal, chatID int64) {
	if _, missed := mc.missed.LoadAndDelete(chatID); !missed {
		return
	}
	zerolog.Ctx(ctx).Warn().Int64("chat_id", chatID).Msg("Messages missed while disconnected could not be fetched and are skipped")
	mc.sendNotice(ctx, portal, "The messages that arrived here while the bridge was disconnected could not be fetched. "+
		"Open MAX to see whether there are any.")
}

// sendNotice sends a message by the bridge bot to a room.
func (mc *MaxClient) sendNotice(ctx context.Context, portal *bridgev2.Portal, text string) {
	_, err := mc.main.Bridge.Bot.SendMessage(ctx, portal.MXID, event.EventMessage, &event.Content{
		Parsed: &event.MessageEventContent{MsgType: event.MsgNotice, Body: text},
	}, nil)
	if err != nil {
		zerolog.Ctx(ctx).Warn().Err(err).Msg("Failed to send a notice to the room")
	}
}

// historyFetcher is the part of maxclient.Client that reads the messages of a chat.
type historyFetcher interface {
	GetHistory(ctx context.Context, chatID, from int64, backward, forward int) ([]*maxclient.Message, error)
}

var historyRetryDelay = 2 * time.Second

// getHistory is GetHistory with a second and third attempt: what isn't caught up on now is not
// asked for again once newer messages are bridged.
func getHistory(ctx context.Context, cli historyFetcher, chatID, from int64, backward, forward int) ([]*maxclient.Message, error) {
	for attempt := 1; ; attempt++ {
		msgs, err := cli.GetHistory(ctx, chatID, from, backward, forward)
		if err == nil || attempt == 3 || ctx.Err() != nil ||
			errors.Is(err, maxclient.ErrClosed) || errors.Is(err, maxclient.ErrNotConnected) {
			return msgs, err
		}
		zerolog.Ctx(ctx).Warn().Err(err).Int("attempt", attempt).Msg("Failed to fetch MAX history, retrying")
		select {
		case <-time.After(historyRetryDelay):
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
}

// fetchNewer fetches the messages of a chat from the given time (unix ms) on, oldest first, without
// the last bridged one (0 for none). If there are more than limit, it returns the newest ones, and
// skipped is true. newest is the time of the newest message the chat is known to have, 0 if that
// isn't known.
func fetchNewer(ctx context.Context, cli historyFetcher, chatID, since, lastBridged, newest int64, limit int) (msgs []*maxclient.Message, skipped bool, err error) {
	h := &historyPart{since: since, seen: map[maxclient.Int]bool{maxclient.Int(lastBridged): true}}
	// Usually everything fits in the first page. It starts a millisecond earlier in case MAX leaves
	// out the start: others may have been sent in the same millisecond as the last bridged message.
	page, err := getHistory(ctx, cli, chatID, since-1, 0, maxHistoryBatch)
	if err != nil {
		return nil, false, err
	}
	h.add(page)
	reached := since // everything up to here has been fetched
	if len(page) > 0 {
		reached = max(reached, int64(page[len(page)-1].Time))
	}
	// The rest is fetched from the end backwards, so that it's the oldest messages that are missing
	// if there are too many. One less than asked for may already be a full page: MAX may count the
	// message at the start.
	complete := len(page) < maxHistoryBatch-1 && reached >= newest
	if !complete {
		if complete, err = h.fetchBackwards(ctx, cli, chatID, max(newest, reached), reached, limit); err != nil {
			return nil, false, err
		}
	}
	msgs, cut := h.newestOf(limit)
	return msgs, cut || !complete, nil
}

// fetchLatest fetches the latest messages of a chat, oldest first. more is true if there are older ones.
func fetchLatest(ctx context.Context, cli historyFetcher, chatID, newest int64, limit int) (msgs []*maxclient.Message, more bool, err error) {
	h := &historyPart{seen: map[maxclient.Int]bool{}}
	complete, err := h.fetchBackwards(ctx, cli, chatID, newest, 0, limit)
	if err != nil {
		return nil, false, err
	}
	msgs, cut := h.newestOf(limit)
	return msgs, cut || !complete, nil
}

// historyPart collects messages from several pages of a chat's history.
type historyPart struct {
	since int64 // older messages are left out
	seen  map[maxclient.Int]bool
	msgs  []*maxclient.Message
}

func (h *historyPart) add(page []*maxclient.Message) (added int) {
	for _, msg := range page {
		if int64(msg.Time) >= h.since && !h.seen[msg.ID] {
			h.seen[msg.ID] = true
			h.msgs = append(h.msgs, msg)
			added++
		}
	}
	return added
}

// fetchBackwards fetches from now (or newest, if that is later) back to the time reached, or until
// there are limit more messages. It returns whether nothing is missing in between.
func (h *historyPart) fetchBackwards(ctx context.Context, cli historyFetcher, chatID, newest, reached int64, limit int) (complete bool, err error) {
	from := max(time.Now().UnixMilli(), newest) + 1
	for fetched := 0; fetched < limit; {
		// A few more than needed: a page may start with messages that came with the last one
		page, err := getHistory(ctx, cli, chatID, from, min(maxHistoryBatch, limit-fetched+20), 0)
		if err != nil {
			return false, err
		}
		if len(page) == 0 {
			return true, nil // there is nothing older
		}
		fetched += h.add(page)
		oldest := int64(page[0].Time)
		if oldest <= reached {
			return true, nil
		}
		// One more than the oldest, for others sent in the same millisecond
		next := oldest + 1
		if next >= from {
			next = oldest
		}
		if next >= from {
			// Only the oldest one again: there is nothing older. Anything else is a server that
			// doesn't go back further.
			return int64(page[len(page)-1].Time) <= from, nil
		}
		from = next
	}
	return false, nil
}

// newestOf returns the messages in order, at most the limit's number of the newest ones. cut is true
// if there were more.
func (h *historyPart) newestOf(limit int) (msgs []*maxclient.Message, cut bool) {
	slices.SortFunc(h.msgs, func(a, b *maxclient.Message) int {
		return cmp.Or(cmp.Compare(a.Time, b.Time), cmp.Compare(a.ID, b.ID))
	})
	if len(h.msgs) > limit {
		return h.msgs[len(h.msgs)-limit:], true
	}
	return h.msgs, false
}
